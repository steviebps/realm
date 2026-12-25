// Package webhooks tells websites that cache what they build from flags when
// to refresh it: realm calls a URL when the values at some paths may have
// changed. See docs/design/webhooks.md.
//
// A change leaves a note in storage for each webhook that hears it (Notes),
// in the storage.Update that makes the change. One server at a time, the
// sender (Run), calls each webhook for its notes, and deletes a note once a
// call for it has succeeded.
package webhooks

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Webhooks are a server's webhooks. A nil *Webhooks has none: its methods do
// nothing.
type Webhooks struct {
	chambers  *storage.Chambers
	hooks     []*hook
	timing    timing
	transport http.RoundTripper
	// lease elects the sender, on storage that several servers share; it is
	// nil on other storage.
	lease *lease
}

// timing is when the sender does things, apart so that tests can shorten it.
type timing struct {
	// settle is how long a note goes without being replaced before the
	// sender takes the values it is about as final, and may delete it;
	// maxDelay is how long a call waits for that.
	settle, maxDelay time.Duration
	// call bounds a call, its response included.
	call time.Duration
	// retry is the first wait after a failed call, doubling up to maxRetry.
	retry, maxRetry time.Duration
	// renew is how often the sender renews its lease, lapse how long it goes
	// on without renewing it, and takeover how long another server sees it
	// unrenewed before taking it over, which must be longer than lapse.
	renew, lapse, takeover time.Duration
}

var defaultTiming = timing{
	settle:   2 * time.Second,
	maxDelay: 10 * time.Second,
	call:     15 * time.Second,
	retry:    5 * time.Second,
	maxRetry: 5 * time.Minute,
	renew:    10 * time.Second,
	lapse:    20 * time.Second,
	takeover: 30 * time.Second,
}

// New returns the webhooks configs describe, over the server's chambers,
// having resolved the secrets they refer to. It returns nil when there are
// none.
func New(chambers *storage.Chambers, configs []Config) (*Webhooks, error) {
	hooks, err := parseConfigs(configs)
	if err != nil || len(hooks) == 0 {
		return nil, err
	}
	w := &Webhooks{chambers: chambers, hooks: hooks, timing: defaultTiming, transport: http.DefaultTransport}
	if _, shared := storage.ChangeFeed(chambers.Store()); shared {
		w.lease = newLease(chambers.Store(), &w.timing)
	}
	return w, nil
}

// Wake tells the sender that the entries at keys changed. Keys that are not
// the webhooks' own are ignored, except "/", after which any note may have
// changed (see storage.Change). It never blocks.
func (w *Webhooks) Wake(keys ...string) {
	if w == nil {
		return
	}
	for _, key := range keys {
		if w.lease != nil && (key == "/" || key == leaseKey) {
			w.lease.wake()
		}
		if key == "/" {
			for _, h := range w.hooks {
				h.wakeAll()
			}
		} else if name, path, ok := parseNoteKey(key); ok {
			for _, h := range w.hooks {
				if h.name == name {
					h.wake(path)
				}
			}
		}
	}
}

// Run sends the webhooks' calls until ctx is done, whenever this server is
// the sender. Every change of the storage must reach Wake from before Run is
// called. Run returns once the call in flight, if any, is abandoned (the next
// sender makes it again) and the lease is released, so the storage may be
// closed then.
func (w *Webhooks) Run(ctx context.Context) {
	if w == nil {
		return
	}
	// without a working meter, the webhooks simply go unmeasured
	if reg, err := otel.Meter("github.com/steviebps/realm").RegisterCallback(w.observe, pendingAge); err == nil {
		defer func() { _ = reg.Unregister() }()
	}
	if w.lease != nil {
		w.lease.run(ctx, w.send)
	} else {
		w.send(ctx)
	}
}

// send makes every webhook's calls until ctx is done.
func (w *Webhooks) send(ctx context.Context) {
	var wg sync.WaitGroup
	for _, h := range w.hooks {
		wg.Go(func() { newSender(w, h).run(ctx) })
	}
	wg.Wait()
}

var (
	calls, _ = otel.Meter("github.com/steviebps/realm").Int64Counter(
		"realm.webhook.calls",
		metric.WithDescription("Webhook calls made, by webhook and outcome (ok, refused, unreachable)."),
		metric.WithUnit("{call}"))
	pendingAge, _ = otel.Meter("github.com/steviebps/realm").Float64ObservableGauge(
		"realm.webhook.pending.age",
		metric.WithDescription("Seconds since the sender first saw the oldest note a webhook still has; it grows while the website cannot be reached. Only the sender reports it."),
		metric.WithUnit("s"))
)

func (w *Webhooks) observe(_ context.Context, o metric.Observer) error {
	for _, h := range w.hooks {
		if age, sending := h.pendingAge(time.Now()); sending {
			o.ObserveFloat64(pendingAge, age.Seconds(), metric.WithAttributes(attribute.String("webhook", h.name)))
		}
	}
	return nil
}

// maxDirty bounds the changed notes a webhook remembers one by one until the
// sender reads them; past it, the sender lists every note, in one scan. It
// also bounds what a server that is not the sender holds.
const maxDirty = 100

// hook is one webhook.
type hook struct {
	name string
	url  string
	// paths are sorted, none below another, and at most maxPaths.
	paths []string
	// keys sign the calls.
	keys [][]byte

	// signal wakes the sender. It holds one pending signal, and what changed
	// is in dirty and all.
	signal chan struct{}

	mu sync.Mutex
	// dirty holds the paths whose notes changed since the sender last took
	// them, and all is set when any may have.
	dirty map[string]struct{}
	all   bool
	// sending says that this server is the sender, and oldest is when it
	// first saw the oldest note it still has, zero when it has none.
	sending bool
	oldest  time.Time
}

func (h *hook) wake(path string) {
	h.mu.Lock()
	if h.dirty[path] = struct{}{}; len(h.dirty) > maxDirty {
		h.all = true
	}
	if h.all {
		clear(h.dirty)
	}
	h.mu.Unlock()
	h.notify()
}

func (h *hook) wakeAll() {
	h.mu.Lock()
	h.all = true
	clear(h.dirty)
	h.mu.Unlock()
	h.notify()
}

func (h *hook) notify() {
	select {
	case h.signal <- struct{}{}:
	default: // a signal is pending already
	}
}

// take returns the paths whose notes changed since it was last called, or
// all when any may have.
func (h *hook) take() (paths []string, all bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for p := range h.dirty {
		paths = append(paths, p)
	}
	all = h.all
	h.all = false
	clear(h.dirty)
	return paths, all
}

// report records what pendingAge reports.
func (h *hook) report(sending bool, oldest time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sending, h.oldest = sending, oldest
}

// pendingAge returns how long ago the sender first saw the oldest note it
// still has, 0 when it has none; sending is false when this server is not the
// sender.
func (h *hook) pendingAge(now time.Time) (age time.Duration, sending bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.oldest.IsZero() {
		age = now.Sub(h.oldest)
	}
	return age, h.sending
}
