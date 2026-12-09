package realm

import (
	"context"
	"sync"
	"time"
)

// snapshot is what flag reads evaluate against, and how it is fetched and
// kept current: the chamber at one path (WithPath, chamberSnapshot), or the
// views of a subtree that a path template picks from (WithPathTemplate,
// subtreeSnapshot). Both hold their views in a viewSet, so each is safe for
// concurrent use.
type snapshot interface {
	// readPath returns the path realm reads: the chamber's, or the
	// template's root.
	readPath() string
	// loaded reports whether a load or a stream has delivered it.
	loaded() bool
	// pick returns the view flag reads with ec use, or nil when there is
	// none yet. ec is as the caller gave it, before WithAttributes.
	pick(ec EvaluationContext) *ChamberEntry
	// pinned returns the view NewContext pins: the chamber, or the view of
	// the template's root; nil when there is none yet.
	pinned() *ChamberEntry
	// fetch fetches the snapshot and applies it, unless the snapshot
	// changed from version (see viewSet.version) while it was being fetched.
	fetch(ctx context.Context, version uint64) error
	// stream returns the handler of one stream of the snapshot.
	stream() streamHandler
}

// viewSet holds the views flag reads evaluate against, one per path, and
// counts their changes, so that a snapshot fetched while a newer one arrived
// (from the stream, say) never replaces it. It is safe for concurrent use:
// reads share its lock, and every change goes through edit or editIf, which
// advance its version and refresh time. Its views are immutable; the map
// holding them may change in place under the lock, so a change costs the
// same however many views it holds.
type viewSet struct {
	mu sync.RWMutex
	// views holds the view of each path; nil until the first change.
	views map[string]*ChamberEntry
	// version counts the changes.
	version uint64
	// refreshed is when the views last changed.
	refreshed time.Time
}

// view returns the view of path, or nil when there is none.
func (s *viewSet) view(path string) *ChamberEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.views[path]
}

// resolve returns the view template resolves ec to (see
// pathTemplate.resolve).
func (s *viewSet) resolve(template *pathTemplate, ec EvaluationContext) *ChamberEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return template.resolve(s.views, ec)
}

// loaded reports whether the views were ever set.
func (s *viewSet) loaded() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.views != nil
}

// currentVersion returns the views' version, to pass to editIf.
func (s *viewSet) currentVersion() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.version
}

// refreshedAt returns when the views last changed, or the zero time if they
// never did.
func (s *viewSet) refreshedAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.refreshed
}

// edit applies fn to the views under the lock. fn returns the views to hold
// (those it was given, changed in place, or new ones) and whether they
// changed; when they did, the version advances. It reports whether they
// changed.
func (s *viewSet) edit(fn func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply(fn)
}

// editIf is edit, unless the views changed from version (see currentVersion)
// since: then it changes nothing, and reports false.
func (s *viewSet) editIf(version uint64, fn func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version != version {
		return false
	}
	return s.apply(fn)
}

// apply applies fn. s.mu must be held.
func (s *viewSet) apply(fn func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool)) bool {
	views, changed := fn(s.views)
	if !changed {
		return false
	}
	s.views = views
	s.version++
	s.refreshed = time.Now()
	return true
}

// chamberSnapshot is the snapshot of the chamber at one path.
type chamberSnapshot struct {
	rlm *Realm
	// path is the chamber's canonical path (see utils.CanonicalPath).
	path string
	// views holds the chamber's view, at path.
	views *viewSet
}

func (s *chamberSnapshot) readPath() string                     { return s.path }
func (s *chamberSnapshot) loaded() bool                         { return s.views.loaded() }
func (s *chamberSnapshot) pick(EvaluationContext) *ChamberEntry { return s.views.view(s.path) }
func (s *chamberSnapshot) pinned() *ChamberEntry                { return s.views.view(s.path) }
func (s *chamberSnapshot) stream() streamHandler                { return chamberStream{s} }

func (s *chamberSnapshot) fetch(ctx context.Context, version uint64) error {
	c, rev, err := s.rlm.retrieveChamber(ctx, s.path)
	if err != nil {
		return err
	}
	s.set(ctx, c, rev, &version)
	return nil
}

// set replaces the chamber with c, at the server's revision rev (0 when
// unknown). With version, c was fetched while the snapshot was at *version,
// and replaces nothing if the snapshot has changed since: a newer chamber
// (from the stream, say) arrived while c was in flight.
func (s *chamberSnapshot) set(ctx context.Context, c *Chamber, rev uint64, version *uint64) {
	entry := s.rlm.newView(s.path, c, rev)
	replace := func(map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
		return map[string]*ChamberEntry{s.path: entry}, true
	}
	if version == nil {
		s.views.edit(replace)
	} else if !s.views.editIf(*version, replace) {
		return
	}
	s.rlm.noteUnsupported(ctx, subtreeView{path: s.path, chamber: c})
}

// subtreeSnapshot is the snapshot of the subtree at a path template's root:
// the view of each path at or below it, which the template picks from.
type subtreeSnapshot struct {
	rlm      *Realm
	template *pathTemplate
	// views holds the view of each path.
	views *viewSet
}

func (s *subtreeSnapshot) readPath() string      { return s.template.root }
func (s *subtreeSnapshot) loaded() bool          { return s.views.loaded() }
func (s *subtreeSnapshot) pinned() *ChamberEntry { return s.views.view(s.template.root) }
func (s *subtreeSnapshot) stream() streamHandler { return newSubtreeStream(s) }

func (s *subtreeSnapshot) pick(ec EvaluationContext) *ChamberEntry {
	return s.views.resolve(s.template, ec.withDefaults(s.rlm.attributes))
}

func (s *subtreeSnapshot) fetch(ctx context.Context, version uint64) error {
	views, err := s.rlm.retrieveSubtree(ctx, s.template.root)
	if err != nil {
		return err
	}
	s.setIf(ctx, views, version)
	return nil
}

// setIf replaces the views with views, fetched while the snapshot was at
// version, unless the snapshot has changed since. A view that could not be
// built keeps the one the snapshot holds for its path, if any.
func (s *subtreeSnapshot) setIf(ctx context.Context, views []subtreeView, version uint64) {
	rlm := s.rlm
	m := make(map[string]*ChamberEntry, len(views))
	var unbuilt []subtreeView
	for _, v := range views {
		if v.chamber == nil {
			unbuilt = append(unbuilt, v)
			continue
		}
		m[v.path] = rlm.newView(v.path, v.chamber, v.revision)
	}
	applied := s.views.editIf(version, func(held map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
		for _, v := range unbuilt {
			if _, ok := m[v.path]; ok {
				continue
			}
			if old, ok := held[v.path]; ok {
				m[v.path] = old
			}
		}
		return m, true
	})
	if !applied {
		return
	}

	rlm.noteUnsupported(ctx, views...)
	if len(unbuilt) == 0 {
		if n, reported := rlm.badViews.ok(); reported {
			rlm.logger.InfoCtx(ctx).Int("failures", n).Msg("every chamber view of the subtree could be built again")
		}
	} else if log, n := rlm.badViews.fail(time.Now()); log {
		rlm.logger.WarnCtx(ctx).Str("path", unbuilt[0].path).Str("error", unbuilt[0].err).Int("views", len(unbuilt)).Int("failures", n).
			Msg("the realm server could not build some chamber views of the subtree; keeping the last ones received for them")
	}
}
