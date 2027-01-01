package http

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/panics"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
)

// builtView is a view, with what streams of each kind send of it: made when
// the first of them asks, and shared by the rest.
type builtView struct {
	storage.View
	// subtreeEvent is the event subtree streams send, without an id when the
	// view cannot be built. hiddenEvent is the one for principals that may not
	// be told why it cannot (see visibleError), and nil when it can.
	subtreeEvent, hiddenEvent func() (streamPayload, error)
	// chamberEvent is the event streams of the chamber send, and evaluator
	// evaluates the view for evaluation streams. Both are nil when the view
	// cannot be built.
	chamberEvent func() (streamPayload, error)
	evaluator    func() *realm.Evaluator[streamedValue]
}

// event returns what subtree streams send p of the view: its rules, or why it
// cannot be built.
func (b builtView) event(p *auth.Principal) (streamPayload, error) {
	if b.hiddenEvent != nil && !mayKnowWhy(p, b.Err) {
		return b.hiddenEvent()
	}
	return b.subtreeEvent()
}

// sharedViewsTTL is how long the views and chambers read for the latest
// change are kept for streams that have yet to ask for them.
var sharedViewsTTL = 30 * time.Second

// maxSharedReads bounds what one generation of shared reads holds of each
// kind (see viewGeneration). Past it, a read is made for its caller alone, so
// the reads anyone may ask for cannot grow the server's memory without bound; a
// server's streams and evaluations seldom need as many paths between two
// changes.
var maxSharedReads = 50_000

// sharedViews builds views for subtree streams. A write high in the tree
// wakes every subtree stream below it at once, and can change thousands of
// views; rather than each stream reading the chambers and merging the views
// itself, the streams on a replica share the reads, so each stored chamber is
// read at most once per change, and the views built from them.
//
// Chamber and evaluation streams share them too, and so do evaluations with
// an evaluate key (see chamberReader).
//
// A stream shares only what was read after the latest change the broker
// announced before it asked, so a stream woken by a change never receives a
// view read before that change. Other requests read storage directly: a
// change made through another replica of a Watchable backend is announced
// only after it is read back from the change feed, so a shared read could
// miss a client's own write.
type sharedViews struct {
	chambers *storage.Chambers
	brk      *broker
	// timeout bounds each shared read.
	timeout time.Duration

	mu sync.Mutex
	// cur holds what was read since the latest change; nil when nothing
	// was read since, or it expired.
	cur *viewGeneration
	// expiry forgets cur sharedViewsTTL after the latest change.
	expiry *time.Timer
}

// newSharedViews returns the shared views of chambers.
func newSharedViews(chambers *storage.Chambers, brk *broker, timeout time.Duration) *sharedViews {
	return &sharedViews{chambers: chambers, brk: brk, timeout: timeout}
}

// viewGeneration holds what was read since one change.
type viewGeneration struct {
	gen    uint64
	layers map[string]*sharedCall[storage.Layer]
	views  map[string]*sharedCall[builtView]
	// scans holds, by root, the scans that filled layers (see prefill).
	scans map[string]*sharedCall[struct{}]
	// listings holds, by root, what subtrees.sharedList returns.
	listings map[string]*sharedCall[listing]
}

type sharedCall[T any] struct {
	// done is closed once val and err are set.
	done chan struct{}
	val  T
	err  error
}

// generation returns what was read since the latest change the broker
// announced, starting afresh after a newer one. The caller holds s.mu.
func (s *sharedViews) generation() *viewGeneration {
	gen := s.brk.Generation()
	if s.cur != nil && s.cur.gen >= gen {
		return s.cur
	}
	s.cur = &viewGeneration{gen: gen, layers: map[string]*sharedCall[storage.Layer]{}, views: map[string]*sharedCall[builtView]{}, scans: map[string]*sharedCall[struct{}]{}, listings: map[string]*sharedCall[listing]{}}
	if s.expiry == nil {
		s.expiry = time.AfterFunc(sharedViewsTTL, func() {
			s.mu.Lock()
			s.cur = nil
			s.mu.Unlock()
		})
	} else {
		s.expiry.Reset(sharedViewsTTL)
	}
	return s.cur
}

// shared returns the value at key in the map of the latest generation that
// pick selects, loading it with load (given that generation) unless another
// caller already is. Failures are not shared with later callers, which load
// again.
func shared[T any](ctx context.Context, s *sharedViews, pick func(*viewGeneration) map[string]*sharedCall[T], key string, load func(context.Context, *viewGeneration) (T, error)) (T, error) {
	s.mu.Lock()
	g := s.generation()
	m := pick(g)
	c, ok := m[key]
	if !ok {
		if len(m) >= maxSharedReads {
			// read without keeping it: anyone holding a published evaluate
			// key may ask for any number of paths
			s.mu.Unlock()
			return load(ctx, g)
		}
		c = &sharedCall[T]{done: make(chan struct{})}
		m[key] = c
		go func() {
			defer close(c.done)
			// Detached from the caller: the stream that started the read may
			// end before the others sharing it.
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
			defer cancel()
			defer func() {
				if c.err != nil {
					s.mu.Lock()
					if m[key] == c {
						delete(m, key)
					}
					s.mu.Unlock()
				}
			}()
			defer panics.Contain(rctx, &c.err)
			c.val, c.err = load(rctx, g)
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	case <-c.done:
		return c.val, c.err
	}
}

// layer returns the chamber stored at p (see storage.Chambers.Layer).
func (s *sharedViews) layer(ctx context.Context, p string) (storage.Layer, error) {
	return shared(ctx, s, func(g *viewGeneration) map[string]*sharedCall[storage.Layer] { return g.layers }, p, func(ctx context.Context, _ *viewGeneration) (storage.Layer, error) {
		l, err := s.chambers.Layer(ctx, p)
		if err != nil {
			logging.Ctx(ctx).WarnCtx(ctx).Str("path", p).Str("error", err.Error()).Msg("a shared read of the chamber failed; its streams will retry")
		}
		return l, err
	})
}

// prefill reads the chambers stored at paths (from ListTree, the root first)
// with one scan when the storage can scan (see storage.ScanLayers), so
// that a snapshot's views are built without a read per chamber. Streams of the
// same root share the scan, once per change; chambers already read since the
// change are kept.
func (s *sharedViews) prefill(ctx context.Context, paths []string) error {
	if !storage.CanScan(s.chambers.Store()) || len(paths) == 0 {
		return nil
	}
	_, err := shared(ctx, s, func(g *viewGeneration) map[string]*sharedCall[struct{}] { return g.scans }, paths[0], func(ctx context.Context, g *viewGeneration) (struct{}, error) {
		layers, _, err := storage.ScanLayers(ctx, s.chambers.Store(), paths)
		if err != nil {
			logging.Ctx(ctx).WarnCtx(ctx).Str("root", paths[0]).Str("error", err.Error()).Msg("subtree streams could not scan the subtree; they will retry")
			return struct{}{}, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for p, l := range layers {
			if _, ok := g.layers[p]; ok {
				continue
			}
			c := &sharedCall[storage.Layer]{done: make(chan struct{}), val: l}
			close(c.done)
			g.layers[p] = c
		}
		return struct{}{}, nil
	})
	return err
}

// view returns the view of p, built from shared reads.
func (s *sharedViews) view(ctx context.Context, p string) (builtView, error) {
	return shared(ctx, s, func(g *viewGeneration) map[string]*sharedCall[builtView] { return g.views }, p, func(ctx context.Context, _ *viewGeneration) (builtView, error) {
		v, err := s.chambers.ViewFrom(ctx, s.layer, p)
		if err != nil {
			return builtView{}, err
		}
		b := builtView{View: v}
		event := func(rev uint64, e subtreeEvent) func() (streamPayload, error) {
			return sync.OnceValues(func() (streamPayload, error) {
				data, err := json.Marshal(e)
				return newStreamPayload("chamber", rev, data), err
			})
		}
		if v.Err != nil {
			b.subtreeEvent = event(0, subtreeEvent{Path: p, Error: v.Err.Error()})
			// it names a chamber that cannot be parsed, which some may not read
			b.hiddenEvent = event(0, subtreeEvent{Path: p, Error: hiddenChamberError})
			return b, nil
		}
		b.subtreeEvent = event(v.Revision, subtreeEvent{Path: p, Rules: v.Chamber.Rules})
		b.chamberEvent = sync.OnceValues(func() (streamPayload, error) {
			data, err := encodeChamber(v.Chamber)
			return newStreamPayload("chamber", v.Revision, data), err
		})
		b.evaluator = sync.OnceValue(func() *realm.Evaluator[streamedValue] {
			return realm.NewEvaluator(v.Chamber, newStreamedValue)
		})
		return b, nil
	})
}

// served returns the view of the chamber at p, built from shared reads. It
// returns a NotFoundError when no chamber is stored at p, and why the view
// cannot be built when it cannot.
func (s *sharedViews) served(ctx context.Context, p string) (builtView, error) {
	v, err := s.view(ctx, p)
	switch {
	case err != nil:
		return builtView{}, err
	case !v.Stored:
		return builtView{}, &storage.NotFoundError{Key: p}
	}
	return v, v.Err
}
