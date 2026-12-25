package webhooks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/retry"
	"github.com/steviebps/realm/pkg/storage"
)

const leaseKey = webhooksPrefix + "sender/"

// leaseTimeout bounds each read and write of the lease.
const leaseTimeout = 5 * time.Second

// lease elects the sender among the servers that share a storage. A server
// judges it by its own clock alone: it takes the lease over once it has seen
// it go unrenewed for timing.takeover, and its holder stops sending once it
// has failed to renew it for timing.lapse, which is shorter.
type lease struct {
	store  storage.Storage
	timing *timing
	// id names this server as the holder.
	id string
	// changed holds one signal that the lease may have changed.
	changed  chan struct{}
	failures retry.FailureLog
}

// leaseValue is the lease as stored.
type leaseValue struct {
	Holder string `json:"holder"`
	// Renewals makes each renewal change the value, for others to see.
	Renewals uint64 `json:"renewals"`
}

func newLease(s storage.Storage, t *timing) *lease {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	return &lease{store: s, timing: t, id: hex.EncodeToString(b), changed: make(chan struct{}, 1)}
}

func (l *lease) wake() {
	select {
	case l.changed <- struct{}{}:
	default: // a signal is pending already
	}
}

// run runs send whenever this server holds the lease, until ctx is done, and
// then releases it. send must return soon after its context is done, which it
// is once the lease is lost.
func (l *lease) run(ctx context.Context, send func(context.Context)) {
	backoff := retry.NewBackoff(time.Second, l.timing.renew)
	// the lease as last read, and when it was first read so
	var seen string
	since := time.Now()
	for ctx.Err() == nil {
		current, err := l.read(ctx)
		took, began := false, time.Now()
		if err == nil {
			if current != seen {
				seen, since = current, time.Now()
			}
			if current == "" || holderOf(current) == l.id || time.Since(since) >= l.timing.takeover {
				took, err = l.replace(ctx, func(stored string) bool { return stored == current })
			}
		}
		switch {
		case err != nil:
			l.logFailure(ctx, err)
			retry.Sleep(ctx, backoff.Wait())
		case took:
			l.failures.OK()
			backoff.Reset()
			logging.Ctx(ctx).InfoCtx(ctx).Msg("this server now sends the webhooks' calls")
			l.hold(ctx, began, send)
		case current != "" && holderOf(current) != l.id && time.Since(since) < l.timing.takeover:
			backoff.Reset()
			// the change feed reports a release at once
			select {
			case <-ctx.Done():
			case <-l.changed:
			case <-time.After(time.Until(since.Add(l.timing.takeover))):
			}
		default:
			// another server took it first: read who
		}
	}
	l.release(ctx)
}

// hold runs send while it renews the lease, taken at began, until the lease
// is lost or ctx is done.
func (l *lease) hold(ctx context.Context, began time.Time, send func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lapse := time.AfterFunc(time.Until(began.Add(l.timing.lapse)), cancel)
	defer lapse.Stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		send(ctx)
	}()
	wait := l.timing.renew
	for retry.Sleep(ctx, wait) {
		began = time.Now()
		held, err := l.replace(ctx, func(stored string) bool { return holderOf(stored) == l.id })
		switch {
		case err != nil:
			l.logFailure(ctx, err)
			wait = l.timing.renew / 10
		case !held:
			cancel()
		default:
			l.failures.OK()
			lapse.Reset(time.Until(began.Add(l.timing.lapse)))
			wait = l.timing.renew
		}
	}
	<-done
	logging.Ctx(ctx).InfoCtx(ctx).Msg("this server no longer sends the webhooks' calls")
}

// read returns the lease as stored, "" when nobody holds it.
func (l *lease) read(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	entry, err := storage.GetOptional(ctx, l.store, leaseKey)
	if entry == nil || err != nil {
		return "", err
	}
	return string(entry.Value), nil
}

// replace makes this server the lease's holder, or renews its hold, if
// allowed says it may, given the lease as stored ("" when nobody holds it).
func (l *lease) replace(ctx context.Context, allowed func(stored string) bool) (replaced bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	err = storage.Update(ctx, l.store, []string{leaseKey}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		stored := ""
		if e := cur[leaseKey]; e != nil {
			stored = string(e.Value)
		}
		if replaced = allowed(stored); !replaced {
			return nil, nil
		}
		next := parseLease(stored)
		next.Holder = l.id
		next.Renewals++
		value, err := json.Marshal(next)
		return []storage.Op{{Key: leaseKey, Value: value}}, err
	})
	return replaced && err == nil, err
}

// release gives the lease up if this server holds it, so that another takes
// it at once. ctx may be done.
func (l *lease) release(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseTimeout)
	defer cancel()
	err := storage.Update(ctx, l.store, []string{leaseKey}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		if e := cur[leaseKey]; e == nil || holderOf(string(e.Value)) != l.id {
			return nil, nil
		}
		return []storage.Op{{Key: leaseKey}}, nil
	})
	if err != nil {
		logging.Ctx(ctx).WarnCtx(ctx).Err(err).Msg("could not release the webhooks' lease; another server takes it over once it has gone unrenewed")
	}
}

func (l *lease) logFailure(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return // the storage did not fail: this server is stopping
	}
	if log, n := l.failures.Fail(time.Now()); log {
		logging.Ctx(ctx).ErrorCtx(ctx).Err(err).Int("failures", n).Msg("could not read or renew the webhooks' lease; trying again")
	}
}

// parseLease reads the lease as stored. One that realm did not write reads as
// held by nobody known, and is taken over like any other.
func parseLease(stored string) leaseValue {
	var v leaseValue
	_ = json.Unmarshal([]byte(stored), &v)
	return v
}

func holderOf(stored string) string { return parseLease(stored).Holder }
