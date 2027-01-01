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
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/panics"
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
	// relist is how often the sender reads every note afresh, to find those
	// that nothing told it of.
	relist time.Duration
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
	relist:   5 * time.Minute,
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
				if h.sends(name, path) {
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
	if reg, err := meter.RegisterCallback(w.observe, pendingAge); err == nil {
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
	wg.Go(func() { w.warnOfUnsent(ctx) })
	wg.Wait()
}

// warnOfUnsent logs, by webhook, how many stored notes no webhook of this
// server's config sends, as a change of the config can leave them. They are
// kept, for a replica that has a newer config may have saved them.
func (w *Webhooks) warnOfUnsent(ctx context.Context) {
	unsent, err := w.unsent(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logging.Ctx(ctx).WarnCtx(ctx).Err(err).Msg("could not look for changes that no webhook sends")
		}
		return
	}
	for _, name := range slices.Sorted(maps.Keys(unsent)) {
		logging.Ctx(ctx).WarnCtx(ctx).Str("webhook", name).Int("notes", unsent[name]).Msg("this server's config has no webhook that sends these changes; if a webhook was renamed or removed, or its paths changed, clear its website's cache")
	}
}

// unsent counts the notes that warnOfUnsent logs, by webhook.
func (w *Webhooks) unsent(ctx context.Context) (byWebhook map[string]int, err error) {
	defer panics.Catch(&err)
	byWebhook = map[string]int{}
	for entry, err := range scan(ctx, w.chambers.Store(), notesPrefix) {
		if err != nil {
			return nil, err
		}
		name, path, ok := parseNoteKey(entry.Key)
		if ok && !slices.ContainsFunc(w.hooks, func(h *hook) bool { return h.sends(name, path) }) {
			byWebhook[name]++
		}
	}
	return byWebhook, nil
}

var (
	// meter also registers the callback of pendingAge: one that otel.Meter
	// returns once a provider is set refuses the instruments of this one.
	meter = otel.Meter("github.com/steviebps/realm")

	calls, _ = meter.Int64Counter(
		"realm.webhook.calls",
		metric.WithDescription("Webhook calls made, by webhook and outcome (ok, refused, unreachable)."),
		metric.WithUnit("{call}"))
	pendingAge, _ = meter.Float64ObservableGauge(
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

type hook struct {
	name string
	url  string
	// paths are sorted, none below another, and at most maxPaths.
	paths []string
	keys  [][]byte

	// changes are of the webhook's notes.
	*changes

	mu sync.Mutex
	// sending says that this server is the sender, and oldest is when it
	// first saw the oldest note it still has, zero when it has none.
	sending bool
	oldest  time.Time
}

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
