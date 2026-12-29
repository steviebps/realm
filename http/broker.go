package http

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel/metric"
)

// broker is an in-process publish/subscribe hub that notifies chamber watchers
// when a chamber at (or above) their watched path changes.
//
// It is deliberately small: subscribers receive a coalesced "you are stale"
// signal rather than the changed data, so a slow subscriber can never block a
// writer and at most one pending signal is ever queued per subscriber.
//
// The broker is process-local. When the storage is Watchable, its change feed
// (which includes other replicas' writes) drives Announce, so watchers on every
// replica hear of every change; otherwise the handler notifies it after its own
// writes only (see docs/ARCHITECTURE.md).
type broker struct {
	mu   sync.Mutex
	subs map[int]*subscription
	next int
	// max caps len(subs); zero means unlimited.
	max int
	// public counts the subscriptions in subs made with public set.
	public int
	// gen counts the changes announced (see Generation).
	gen atomic.Uint64
	// heard is the storage revision Heard returns.
	heard uint64
	// waiting holds, for each Await, a channel to close once heard reaches
	// the revision it waits for.
	waiting map[chan struct{}]uint64
	// drain ends the streams subscribed here when the server shuts down.
	drain StreamDrain
}

// publicMax returns how many public subscriptions the broker holds at most:
// three quarters of max, so that streams anyone can open (evaluation streams,
// opened with evaluate keys published in web pages) can never take the slots
// that server SDKs need to hear about changes. Zero means unlimited.
func (b *broker) publicMax() int {
	return b.max - b.max/4
}

// Generation returns the number of changes announced so far. Announce
// advances it before it signals any subscriber, so a subscriber woken by a
// change reads a generation at least as new as that change.
func (b *broker) Generation() uint64 {
	return b.gen.Load()
}

type subscription struct {
	// path is the watched chamber path, normalized with a trailing slash.
	path string
	// ch carries change signals. It has a buffer of one and sends are
	// non-blocking, so it holds at most one pending "stale" signal.
	ch chan struct{}
	// tree marks a subtree subscription (see SubscribeTree), which records
	// what changed in the fields below.
	tree bool

	mu sync.Mutex
	// dirty holds the paths changed since the subscriber last took them.
	dirty map[string]struct{}
	// overflow is set once more paths changed than dirty may hold before
	// the subscriber took them (see maxDirtyPaths).
	overflow bool
	// missed is set when changes may have been missed since the subscriber
	// last took them.
	missed bool
	// heard is the broker's, as of the last change recorded here.
	heard uint64
}

// maxDirtyPaths bounds the changed paths a subtree subscription records
// between two takes; past it, the subscriber treats every view as changed.
var maxDirtyPaths = 1024

// affectedBy reports whether a change at changed (normalized with a trailing
// slash) affects the subscriber. A chamber's view changes with a change at or
// above it, so a watcher is affected when its path starts with changed. A
// subtree watcher is also affected by every change below its root.
func (s *subscription) affectedBy(changed string) bool {
	if strings.HasPrefix(s.path, changed) {
		return true
	}
	return s.tree && strings.HasPrefix(changed, s.path)
}

// hear reports whether r, whose keys are normalized with a trailing slash,
// affects the subscriber. A subtree subscription records it, as a whole: the
// subscriber takes all of it or, for now, none.
func (s *subscription) hear(r storage.Revision) bool {
	if !s.tree {
		return r.Missed || slices.ContainsFunc(r.Keys, s.affectedBy)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	affected := r.Missed
	for _, p := range r.Keys {
		if s.affectedBy(p) {
			affected = true
			s.record(p)
		}
	}
	s.missed = s.missed || r.Missed
	if r.Rev != 0 {
		s.heard = r.Rev
	}
	return affected
}

// record notes, for a subtree subscription, that path changed. The caller
// holds s.mu.
func (s *subscription) record(path string) {
	if s.overflow {
		return
	}
	if _, ok := s.dirty[path]; ok {
		return
	}
	if len(s.dirty) >= maxDirtyPaths {
		// the subscriber will look at everything: the paths no longer matter
		s.overflow = true
		clear(s.dirty)
		return
	}
	s.dirty[path] = struct{}{}
}

// treeSubscription is a subscription to a subtree: a root and every chamber
// below it (see SubscribeTree).
type treeSubscription struct {
	sub *subscription
}

// C returns the channel that receives a signal whenever a change affects the
// subtree. Signals coalesce, so the subscriber takes the changed paths with
// Take after each one.
func (t *treeSubscription) C() <-chan struct{} {
	return t.sub.ch
}

// treeChanges is what changed in a subtree since its subscriber last took its
// changes.
type treeChanges struct {
	// paths are the changed paths, each once and in no particular order.
	paths []string
	// overflow reports that more paths changed than were recorded (see
	// maxDirtyPaths): the subscriber should treat every view as changed.
	overflow bool
	// missed reports that changes may have been missed: besides treating
	// every view as changed, the subscriber should look for chambers that no
	// change named.
	missed bool
	// heard is the storage revision up to which this and what was taken
	// before hold every change, or 0 while it is not known.
	heard uint64
}

// Take returns what changed since the last Take, and forgets it.
func (t *treeSubscription) Take() treeChanges {
	s := t.sub
	s.mu.Lock()
	defer s.mu.Unlock()
	c := treeChanges{paths: make([]string, 0, len(s.dirty)), overflow: s.overflow, missed: s.missed, heard: s.heard}
	for p := range s.dirty {
		c.paths = append(c.paths, p)
	}
	clear(s.dirty)
	s.overflow, s.missed = false, false
	return c
}

// newBroker returns a broker holding at most max subscriptions (zero means
// unlimited).
func newBroker(max int) *broker {
	return &broker{subs: make(map[int]*subscription), max: max, waiting: make(map[chan struct{}]uint64)}
}

// Subscribe registers a watcher for watchPath and returns a channel that
// receives a signal whenever a change affects that path, along with a function
// that unregisters the watcher. public marks a watcher anyone may open (see
// publicMax). ok is false, and nothing is registered, when the broker already
// holds its maximum number of subscriptions, or of public ones.
func (b *broker) Subscribe(watchPath string, public bool) (_ <-chan struct{}, _ func(), ok bool) {
	sub := &subscription{
		path: utils.EnsureTrailingSlash(watchPath),
		ch:   make(chan struct{}, 1),
	}
	unsubscribe, ok := b.add(sub, public)
	if !ok {
		return nil, nil, false
	}
	return sub.ch, unsubscribe, true
}

// SubscribeTree registers a watcher for root and every chamber below it, and
// returns its subscription along with a function that unregisters it. The
// subscription is signaled by every change at, above, or below root, and
// records which paths changed (see treeSubscription.Take). ok is false, and
// nothing is registered, when the broker already holds its maximum number of
// subscriptions.
func (b *broker) SubscribeTree(root string) (_ *treeSubscription, _ func(), ok bool) {
	sub := &subscription{
		path:  utils.EnsureTrailingSlash(root),
		ch:    make(chan struct{}, 1),
		tree:  true,
		dirty: map[string]struct{}{},
	}
	unsubscribe, ok := b.add(sub, false)
	if !ok {
		return nil, nil, false
	}
	return &treeSubscription{sub: sub}, unsubscribe, true
}

// add registers sub unless the broker is full (see Subscribe), and returns
// the function that unregisters it.
func (b *broker) add(sub *subscription, public bool) (_ func(), ok bool) {
	b.mu.Lock()
	if b.max > 0 && (len(b.subs) >= b.max || (public && b.public >= b.publicMax())) {
		b.mu.Unlock()
		return nil, false
	}
	id := b.next
	b.next++
	b.subs[id] = sub
	sub.heard = b.heard
	if public {
		b.public++
	}
	activeStreams.Add(context.Background(), 1)
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, id)
			if public {
				b.public--
			}
			b.mu.Unlock()
			activeStreams.Add(context.Background(), -1)
		})
	}
	return unsubscribe, true
}

// Notify announces one change of the chambers at changedPaths, as Announce
// does, when the revision it made is not known.
func (b *broker) Notify(changedPaths ...string) {
	b.Announce(storage.Revision{Keys: changedPaths})
}

// Announce announces what a revision of the storage changed, whose keys are
// all paths of chambers: it wakes every subscriber whose watched path is at or
// below one of them, and every subtree subscriber whose root is above one; or
// every subscriber, when changes may have been missed. Subtree subscribers
// also record what affects them (see treeSubscription.Take), all of it before
// they are signaled, so a subscriber woken by the change takes it whole.
//
// A watcher on "/a/b/" is affected by a write to "/a/" (its inherited view may
// change) but not by a write to "/a/b/c/". Matching is therefore a prefix test:
// the watched path must start with the changed path. A subtree watcher on
// "/a/b/" is affected by both.
//
// Revisions are announced in order, each once every change up to it has been.
// One may be lower than the last, with changes missed, when the storage went
// back to an earlier revision; it is 0 when it is not known.
func (b *broker) Announce(r storage.Revision) {
	changed := make([]string, len(r.Keys))
	for i, p := range r.Keys {
		changed[i] = utils.EnsureTrailingSlash(p)
	}
	r.Keys = changed
	if r.Missed || len(r.Keys) > 0 {
		b.gen.Add(1)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, sub := range b.subs {
		if !sub.hear(r) {
			continue
		}
		// Non-blocking: if a signal is already pending, coalesce into it.
		select {
		case sub.ch <- struct{}{}:
		default:
		}
	}
	if r.Rev == 0 {
		return
	}
	b.heard = r.Rev
	for reached, rev := range b.waiting {
		if r.Rev >= rev {
			close(reached)
			delete(b.waiting, reached)
		}
	}
}

// Heard returns the storage revision up to which every change has been
// announced, or 0 while it is not known: what is read from the storage after
// calling it reflects them all.
func (b *broker) Heard() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heard
}

// Await waits until every change up to the storage revision rev has been
// announced. It returns false when ctx is done first.
func (b *broker) Await(ctx context.Context, rev uint64) bool {
	b.mu.Lock()
	if b.heard >= rev {
		b.mu.Unlock()
		return true
	}
	reached := make(chan struct{})
	b.waiting[reached] = rev
	b.mu.Unlock()
	select {
	case <-reached:
		return true
	case <-ctx.Done():
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.waiting, reached)
		return false
	}
}

var activeStreams, _ = meter.Int64UpDownCounter(
	"realm.server.streams.active",
	metric.WithDescription("Watch (SSE) streams currently open."),
	metric.WithUnit("{stream}"))
