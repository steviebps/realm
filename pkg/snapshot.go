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
	viewState
	version uint64
	// refreshed is when the views last changed.
	refreshed time.Time
	// listeners are told when the flags the views serve change.
	listeners listeners
}

// viewState is what a viewSet holds, for edit and editIf to change.
type viewState struct {
	// views holds the view of each path, and is nil until the first change. A
	// path whose view the server could not build, and none was held of, has a
	// nil one: its chamber is known of, but serves nothing. Only apply and
	// replace change what it holds, since they note a change of flags.
	views map[string]*ChamberEntry
	// position is how far through the server's changes the views of a subtree
	// are complete (see api.PositionHeader), or empty when that is not known.
	position string
	// flagsChanged reports that the edit under way changed the flags served: a
	// chamber sent again changes the views, but not its flags.
	flagsChanged bool
}

// viewChange is what a chamber or deleted event of a subtree stream makes of
// the view held for its path.
type viewChange struct {
	path string
	// view is nil when the server could not build it: the one held stays.
	view    *ChamberEntry
	deleted bool
}

// apply makes the change c, and reports whether it changed the views, which
// must not be nil.
func (st *viewState) apply(c viewChange) bool {
	held, known := st.views[c.path]
	switch {
	case c.deleted:
		st.flagsChanged = st.flagsChanged || held != nil
		delete(st.views, c.path)
		return known
	case c.view == nil && known:
		return false
	}
	st.flagsChanged = st.flagsChanged || !sameFlags(held, c.view)
	st.views[c.path] = c.view
	return true
}

// replace replaces every view.
func (st *viewState) replace(views map[string]*ChamberEntry) {
	st.flagsChanged = st.flagsChanged || !sameViews(st.views, views)
	st.views = views
}

// sameFlags reports whether a and b, nil for no view, serve the same flags.
func sameFlags(a, b *ChamberEntry) bool {
	return a == b || a != nil && b != nil && a.digest == b.digest
}

// sameViews reports whether a and b serve the same flags at every path. A
// path with a nil view serves what one that is missing does.
func sameViews(a, b map[string]*ChamberEntry) bool {
	unmatched := 0
	for _, view := range a {
		if view != nil {
			unmatched++
		}
	}
	for path, view := range b {
		if view == nil {
			continue
		}
		if !sameFlags(a[path], view) {
			return false
		}
		unmatched--
	}
	return unmatched == 0
}

// currentPosition returns the views' position, or "" when they have none.
func (s *viewSet) currentPosition() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.position
}

// setPosition replaces the views' position. The views did not change, so
// their version stays.
func (s *viewSet) setPosition(position string) {
	s.edit(func(held *viewState) bool {
		held.position = position
		return false
	})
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

// edit applies fn, under the lock, to what is held. fn reports whether it
// changed the views, as edit then does; when it did, the version advances.
func (s *viewSet) edit(fn func(held *viewState) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply(fn)
}

// editIf is edit, unless the views changed from version (see currentVersion)
// since: then it changes nothing, and reports false.
func (s *viewSet) editIf(version uint64, fn func(held *viewState) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version != version {
		return false
	}
	return s.apply(fn)
}

// apply applies fn, and tells the listeners when the flags served changed.
// s.mu must be held, so a listener reads the new views, however soon it does.
func (s *viewSet) apply(fn func(held *viewState) bool) bool {
	// the first views count as a change, even when they hold no flag
	s.flagsChanged = s.views == nil
	if !fn(&s.viewState) {
		return false
	}
	s.version++
	s.refreshed = time.Now()
	if s.flagsChanged {
		s.listeners.notify()
	}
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
func (s *chamberSnapshot) set(ctx context.Context, c *receivedChamber, rev uint64, version *uint64) {
	entry := s.rlm.newView(s.path, c, rev)
	replace := func(held *viewState) bool {
		held.replace(map[string]*ChamberEntry{s.path: entry})
		return true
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
	read, err := s.rlm.retrieveSubtree(ctx, s.template.root)
	if err != nil {
		return err
	}
	s.setIf(ctx, read, version)
	return nil
}

// setIf replaces the views, and their position, with those of read, fetched
// while the snapshot was at version, unless the snapshot has changed since. A
// view that could not be built keeps the one the snapshot holds for its path,
// if any.
func (s *subtreeSnapshot) setIf(ctx context.Context, read subtreeRead, version uint64) {
	rlm := s.rlm
	m := make(map[string]*ChamberEntry, len(read.views))
	var unbuilt []subtreeView
	for _, v := range read.views {
		if v.chamber == nil {
			unbuilt = append(unbuilt, v)
			continue
		}
		m[v.path] = rlm.newView(v.path, v.chamber, v.revision)
	}
	applied := s.views.editIf(version, func(held *viewState) bool {
		for _, v := range unbuilt {
			if _, ok := m[v.path]; !ok {
				m[v.path] = held.views[v.path]
			}
		}
		held.replace(m)
		held.position = read.position
		return true
	})
	if !applied {
		return
	}

	rlm.noteUnsupported(ctx, read.views...)
	if len(unbuilt) == 0 {
		if n, reported := rlm.badViews.OK(); reported {
			rlm.logger.InfoCtx(ctx).Int("failures", n).Msg("every chamber view of the subtree could be built again")
		}
	} else if log, n := rlm.badViews.Fail(time.Now()); log {
		rlm.logger.WarnCtx(ctx).Str("path", unbuilt[0].path).Str("error", unbuilt[0].err).Int("views", len(unbuilt)).Int("failures", n).
			Msg("the realm server could not build some chamber views of the subtree; keeping the last ones received for them")
	}
}
