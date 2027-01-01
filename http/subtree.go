package http

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// DefaultMaxSubtreeChambers is the default cap on the chambers a subtree read
// or watch may hold (see HandlerConfig.MaxSubtreeChambers).
const DefaultMaxSubtreeChambers = 10000

// subtreeFlushEvery is how many entries a subtree read writes between
// flushes, so clients receive a large subtree as it is read.
const subtreeFlushEvery = 64

// subtreeEntry is one view in a subtree read: its rules, or why they cannot
// be built.
type subtreeEntry struct {
	Path string `json:"path"`
	// Rules is never omitted when the view was built, even when empty.
	Rules    map[string]*realm.Flag `json:"rules,omitzero"`
	Revision uint64                 `json:"revision,omitempty"`
	Error    string                 `json:"error,omitempty"`
}

// subtreeEvent is the data of a subtree stream's chamber and deleted events:
// the view of a path, why it cannot be built, or (for deleted) the path
// alone.
type subtreeEvent struct {
	Path  string                 `json:"path"`
	Rules map[string]*realm.Flag `json:"rules,omitzero"`
	Error string                 `json:"error,omitempty"`
}

// syncedEvent is the data of a subtree stream's synced event.
type syncedEvent struct {
	// Chambers counts the views the client should then know of, including
	// any that could not be built: those of the snapshot or, when Resumed,
	// those the stream left out too.
	Chambers int `json:"chambers"`
	// Resumed reports that the stream sent only what changed after the
	// position its client sent.
	Resumed bool `json:"resumed,omitempty"`
	// Position is the client's position; "" when it has none.
	Position string `json:"position,omitempty"`
}

// positionEvent is the data of a subtree stream's position event.
type positionEvent struct {
	Position string `json:"position"`
}

// subtrees serves subtree reads and watches (GET
// /v1/chambers/<root>?subtree=true, with or without watch=true): the view of
// a root and of every chamber below it.
type subtrees struct {
	chambers *storage.Chambers
	views    *sharedViews
	brk      *broker
	// limit caps the chambers below a root (see
	// HandlerConfig.MaxSubtreeChambers).
	limit int
	// compress gzips responses to requests that accept it (see
	// HandlerConfig.DisableSubtreeCompression).
	compress bool
	// positions are how clients resume streams; nil when they do not.
	positions *positions
}

// listing is what storage.ListStored returns of a subtree.
type listing struct {
	paths, stored []string
}

// list lists the subtree at root, with an error to answer the request with.
func (s *subtrees) list(ctx context.Context, root string) (listing, error) {
	paths, stored, err := storage.ListStored(ctx, s.chambers.Store(), root, s.limit)
	if errors.Is(err, storage.ErrSubtreeTooLarge) {
		err = fmt.Errorf("%w; read a smaller subtree", err)
	}
	return listing{paths: paths, stored: stored}, err
}

// sharedList is list for streams, which share what was listed since the latest
// change announced (see sharedViews) and must not change it.
func (s *subtrees) sharedList(ctx context.Context, root string) (listing, error) {
	return shared(ctx, s.views, func(g *viewGeneration) map[string]*sharedCall[listing] { return g.listings }, root, func(ctx context.Context, _ *viewGeneration) (listing, error) {
		listed, err := s.list(ctx, root)
		if err != nil && !errors.Is(err, storage.ErrSubtreeTooLarge) {
			logging.Ctx(ctx).WarnCtx(ctx).Str("root", root).Str("error", err.Error()).Msg("subtree streams could not list the subtree; they will retry")
		}
		return listed, err
	})
}

// serve responds with the view of root and every chamber below it, written
// as they are read (see docs/design/subtree.md). The caller has checked that
// the request may read root, which covers the paths below it. A failure
// partway through ends the body early, so clients see JSON that does not
// parse and retry. The body is gzipped when the request accepts it, and
// each flush sends the entries written so far. A header gives the client its
// position (see api.PositionHeader).
func (s *subtrees) serve(w http.ResponseWriter, r *http.Request, root string) {
	ctx := r.Context()
	logger := logging.Ctx(ctx)
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Bool("realm.server.subtree", true))
	varyByEncoding(w)

	// before anything is read, so that what is covers every change up to it
	heard := s.brk.Heard()
	listed, err := s.list(ctx, root)
	if err != nil {
		respondErr(ctx, w, err)
		return
	}
	if at := s.positions.at(root, heard, time.Now()); at != "" {
		w.Header().Set(api.PositionHeader, at)
	}
	principal := auth.FromContext(ctx)

	w, end := compressible(w, r, s.compress)
	defer end()
	span.SetAttributes(attribute.String("realm.server.contentEncoding", contentEncoding(w)))
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/json")
	if _, err := io.WriteString(w, `{"data":{"chambers":[`); err != nil {
		return
	}
	n := 0
	for v, err := range s.chambers.ReadTree(ctx, listed.paths) {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			noteFailure(ctx, recordedStatus(ctx, http.StatusInternalServerError, err), fmt.Errorf("the subtree read failed after %d chambers: %w", n, err))
			return
		}
		entry := subtreeEntry{Path: v.Path, Revision: v.Revision}
		if v.Err != nil {
			entry.Error = visibleError(principal, v.Err)
			logger.WarnCtx(ctx).Str("path", v.Path).Str("error", v.Err.Error()).Msg("the inherited view cannot be built")
		} else {
			entry.Rules = v.Chamber.Rules
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			noteFailure(ctx, http.StatusInternalServerError, err)
			return
		}
		if n > 0 {
			raw = append([]byte{','}, raw...)
		}
		if _, err := w.Write(raw); err != nil {
			return // the client is gone
		}
		n++
		if n%subtreeFlushEvery == 0 {
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
	span.SetAttributes(attribute.Int("realm.server.subtree.chambers", n))
	_, _ = io.WriteString(w, "]}}\n")
}

// stream holds an SSE connection open and keeps the client's views of root
// and every chamber below it current (see docs/design/subtree.md): a
// snapshot of every view, then synced, then the views each change affects.
// With since, the position the client was last given, it sends what changed
// after it instead of the snapshot, when it can tell (see
// subtreeStream.resume). The stream is gzipped when the request accepts it,
// and each flush (a batch of events, or a heartbeat) sends what was written so
// far. The caller has checked that the request may read root.
func (s *subtrees) stream(w http.ResponseWriter, r *http.Request, root, since string) {
	ctx := r.Context()
	logger := logging.Ctx(ctx)
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Bool("realm.server.watch", true), attribute.Bool("realm.server.subtree", true))
	varyByEncoding(w)

	st := &subtreeStream{subtrees: s, principal: auth.FromContext(ctx), root: root, pending: map[string]struct{}{}}
	// first sends what the stream starts with
	var first func(context.Context) error
	stream := openStream(ctx, w, s.brk.drain, func() (<-chan struct{}, func(), bool) {
		sub, unsubscribe, ok := s.brk.SubscribeTree(root)
		if !ok {
			return nil, nil, false
		}
		st.sub = sub
		return sub.C(), unsubscribe, true
	}, func(w http.ResponseWriter) (http.ResponseWriter, func(), bool) {
		var err error
		if first, err = st.prepare(ctx, since); err != nil {
			if errors.Is(err, errBehind) {
				w.Header().Set("Retry-After", "1")
				// clients reuse connections, on which the next attempt
				// would reach this server again
				w.Header().Set("Connection", "close")
			}
			respondErr(ctx, w, err)
			return nil, nil, false
		}
		cw, end := compressible(w, r, s.compress)
		return cw, end, true
	})
	if stream == nil {
		return
	}
	defer stream.close()
	st.conn, stream.beat = stream.conn, st.beat
	retry := &stream.retry

	// attempt runs step, and schedules it to run again after a failed read.
	// It returns false when the stream should end.
	attempt := func(step func(context.Context) error) bool {
		err := step(ctx)
		switch {
		case err == nil:
			retry.succeed()
			return true
		case ctx.Err() != nil, errors.Is(err, errStreamGone):
			return false
		case errors.Is(err, storage.ErrSubtreeTooLarge), errors.Is(err, storage.ErrInvalidPath):
			// the client reconnects, and is told why
			logger.WarnCtx(ctx).Str("path", root).Str("error", err.Error()).Msg("ending a subtree stream")
			return false
		}
		delay := retry.fail()
		// shared reads log their failures themselves, once for every stream
		logger.DebugCtx(ctx).Str("path", root).Str("error", err.Error()).Dur("retryIn", delay).Msg("could not read the subtree for a stream")
		return true
	}
	update := func() bool { return attempt(st.update) }

	if !attempt(first) {
		return
	}
	onSignal := func() bool {
		st.take()
		return update()
	}
	stream.run(ctx, onSignal, update)
}

// errStreamGone reports that a stream's client is gone.
var errStreamGone = errors.New("the stream's client is gone")

// heldView is what a subtree stream last sent for a path it holds.
type heldView struct {
	// sum is the hash of the data last sent, or zero when it was an earlier
	// stream that sent it (see resume): the view is then sent again the first
	// time a change may have altered it.
	sum uint64
}

// subtreeStream is the state of one subtree watch.
type subtreeStream struct {
	*subtrees
	// principal is who the stream is for: it is told why a view cannot be
	// built only when it may read the chamber at fault (see mayKnowWhy).
	principal *auth.Principal
	conn      *streamConn
	sub       *treeSubscription
	root      string
	// held maps each path the client holds a view of (the root, and every
	// path below it that holds a chamber) to what was last sent for it.
	held map[string]heldView
	// pending holds the paths whose changes are not sent yet: each may change
	// the view there and every view below it. The root stands for the paths
	// above it too.
	pending map[string]struct{}
	// resyncDue reports that the client needs a whole snapshot: the
	// stream cannot tell which views changed, or the last snapshot failed.
	resyncDue bool
	// relistDue reports that this server may have missed changes: the
	// subtree may hold chambers that no pending change names.
	relistDue bool
	// heard is the storage revision up to which every change was taken: the
	// client's views are complete up to it once those pending are sent. It is
	// 0 while not known (see broker.Heard).
	heard uint64
	// told is the revision of the position the client was last given.
	told uint64
	// full is when the client was last sent every view, by this stream or an
	// earlier one.
	full time.Time
	// resuming reports that the stream continues an earlier one, and that the
	// client has yet to be sent all of what changed in between.
	resuming bool
}

// prepare lists the subtree and, when since is set, readies the stream to
// resume from it. It returns what sends the client its first events. The
// stream has subscribed, so that a chamber created meanwhile is listed,
// announced, or both, and has not responded, so that an error can still be
// answered with its status.
func (s *subtreeStream) prepare(ctx context.Context, since string) (first func(context.Context) error, err error) {
	s.restart()
	if since != "" && s.positions == nil {
		countResume(ctx, outcomeOff)
		since = ""
	}
	if since != "" {
		// All the clients of a server that went away resume at once, so they
		// share a listing. What it is too old to hold is announced after the
		// stream subscribed, and resume waits until it is; a stream that does
		// not resume waits for nothing, so it lists afresh.
		listed, err := s.sharedList(ctx, s.root)
		if err != nil {
			return nil, err
		}
		return s.update, s.resume(ctx, since, listed.stored)
	}
	listed, err := s.list(ctx, s.root)
	if err != nil {
		return nil, err
	}
	s.resyncDue = true // should the snapshot fail
	return func(ctx context.Context) error { return s.snapshot(ctx, listed.paths) }, nil
}

// take notes the changes announced since the last take as pending.
func (s *subtreeStream) take() {
	changes := s.sub.Take()
	s.heard = changes.heard
	s.resyncDue = s.resyncDue || changes.overflow
	s.relistDue = s.relistDue || changes.missed
	for _, c := range changes.paths {
		s.changed(c)
	}
}

// changed notes a change of the chamber at path as pending.
func (s *subtreeStream) changed(path string) {
	switch {
	case strings.HasPrefix(s.root, path):
		s.pending[s.root] = struct{}{}
	case strings.HasPrefix(path, s.root):
		s.pending[path] = struct{}{}
	}
}

// at returns the client's position, which it is about to be given: its views
// are complete once what was written so far arrives. It returns "" when there
// is none to give.
func (s *subtreeStream) at() string {
	s.told = s.heard
	return s.positions.at(s.root, s.heard, s.full)
}

// moved returns a position event, or nil when the client's position has not
// moved since it was last given, or there is none to give.
func (s *subtreeStream) moved() []byte {
	if s.told == s.heard {
		return nil
	}
	at := s.at()
	if at == "" {
		return nil
	}
	return jsonEvent("position", positionEvent{Position: at})
}

// due reports whether the client has yet to be sent something.
func (s *subtreeStream) due() bool {
	return s.resyncDue || s.relistDue || s.resuming || len(s.pending) > 0
}

// beat returns what to send with a heartbeat: a position event, when changes
// elsewhere have moved the client's position. It returns nil while something is
// due, whose signal or retry is still to come.
func (s *subtreeStream) beat() []byte {
	s.take()
	if s.due() {
		return nil
	}
	return s.moved()
}

// synced writes the synced event that follows a snapshot or, when resumed,
// what changed since an earlier stream, with chambers views in all.
func (s *subtreeStream) synced(chambers int, resumed bool) bool {
	return s.conn.buffer(jsonEvent("synced", syncedEvent{Chambers: chambers, Resumed: resumed, Position: s.at()}))
}

// snapshot sends the view of every path in paths (of a listing), views
// that cannot be built included; then deleted for every path sent before
// that the snapshot no longer holds, as clients cannot tell where a resync
// starts; then synced. It holds the views sent as the client's.
func (s *subtreeStream) snapshot(ctx context.Context, paths []string) error {
	if err := s.views.prefill(ctx, paths); err != nil {
		return err
	}
	held := make(map[string]heldView, len(paths))
	// a snapshot cut short has sent some views: remember them, so the next
	// one says which of them went
	defer func() {
		if s.resyncDue {
			if s.held == nil {
				s.held = map[string]heldView{}
			}
			maps.Copy(s.held, held)
		}
	}()
	for _, p := range paths {
		v, err := s.views.view(ctx, p)
		if err != nil {
			return err
		}
		if p != s.root && !v.Stored {
			continue // a path that only leads to chambers below it
		}
		ev, err := v.event(s.principal)
		if err != nil {
			return err
		}
		if !s.conn.buffer(ev.event) {
			return errStreamGone
		}
		held[p] = heldView{sum: ev.sum}
	}
	var gone []string
	for p := range s.held {
		if _, ok := held[p]; !ok {
			gone = append(gone, p)
		}
	}
	slices.Sort(gone)
	for _, p := range gone {
		if !s.conn.buffer(jsonEvent("deleted", subtreeEvent{Path: p})) {
			return errStreamGone
		}
	}
	s.full = time.Now()
	if !s.synced(len(held), false) || !s.conn.flush() {
		return errStreamGone
	}
	s.held = held
	s.resyncDue, s.resuming = false, false
	return nil
}

// resync lists the subtree again and sends a whole snapshot.
func (s *subtreeStream) resync(ctx context.Context) error {
	s.restart()
	listed, err := s.sharedList(ctx, s.root)
	if err != nil {
		return err
	}
	return s.snapshot(ctx, listed.paths)
}

// relist lists the subtree again, so that update looks at every chamber it
// now holds as well as every view the client does.
func (s *subtreeStream) relist(ctx context.Context) error {
	listed, err := s.scan(ctx)
	if err != nil {
		return err
	}
	s.changed(s.root)
	for _, p := range listed.stored {
		if _, held := s.held[p]; !held {
			s.changed(p)
		}
	}
	s.relistDue = false
	return nil
}

// scan lists the subtree and, when the storage can, reads all of it with one
// scan, for an update that needs much of it.
func (s *subtreeStream) scan(ctx context.Context) (listing, error) {
	listed, err := s.sharedList(ctx, s.root)
	if err != nil {
		return listing{}, err
	}
	return listed, s.views.prefill(ctx, listed.paths)
}

// restart forgets the changes announced so far. What the caller does next
// covers them: it lists the subtree, then reads every view or, to resume, asks
// the storage what changed since the client's position.
func (s *subtreeStream) restart() {
	s.heard = s.sub.Take().heard
	clear(s.pending)
	s.relistDue = false
}

// A stream that resumes scans the subtree, as a snapshot does, when it needs more
// than scanOver views, and more than one in scanShare of those the client holds.
// With 0.5 ms to the database and back, scanning 10,000 chambers takes as long as
// reading about 600 one at a time. An open stream reads what a change affects one
// at a time, because the streams of other roots share those reads.
var (
	scanOver  = 256
	scanShare = 10
)

// update sends the views that pending changes affect and that differ from
// what the client holds, and deleted for the paths that no longer hold a
// chamber, then the client's position, or synced when the stream is resuming,
// flushing them together. After a failed read the changes stay pending.
// Changes that take the subtree past its limit return an error wrapping
// storage.ErrSubtreeTooLarge instead of sending a new chamber, which ends the
// stream: the client reconnects, and is refused as ListTree would.
func (s *subtreeStream) update(ctx context.Context) error {
	if s.resyncDue {
		return s.resync(ctx)
	}
	if s.relistDue {
		if err := s.relist(ctx); err != nil {
			return err
		}
	}
	if !s.due() {
		return nil
	}
	affected := s.affected()
	if n := len(affected); s.resuming && n > scanOver && n > len(s.held)/scanShare {
		if _, err := s.scan(ctx); err != nil {
			return err
		}
	}
	// tree is what treeAfter returned at the first new chamber, or at one
	// created since
	var tree map[string]struct{}
	sent := false
	flush := func() error {
		if sent && !s.conn.flush() {
			return errStreamGone
		}
		return nil
	}
	for _, p := range affected {
		v, err := s.views.view(ctx, p)
		if err != nil {
			return cmp.Or(flush(), err)
		}
		h, held := s.held[p]
		ev, err := v.event(s.principal)
		if err != nil {
			return cmp.Or(flush(), err)
		}
		switch {
		case p != s.root && !v.Stored:
			// an earlier stream may have sent it, when this one resumes
			if !held && !s.resuming {
				continue
			}
			delete(s.held, p)
			if !s.conn.buffer(jsonEvent("deleted", subtreeEvent{Path: p})) {
				return errStreamGone
			}
			sent = true
		case held && h.sum == ev.sum:
			// unchanged, or failing as it did
		default:
			if _, counted := tree[p]; !held && !counted && s.limit > 0 {
				if tree, err = s.treeAfter(ctx, affected); err != nil {
					return cmp.Or(flush(), err)
				}
				if len(tree) > s.limit {
					return cmp.Or(flush(), fmt.Errorf("%w: %s has more than %d chambers below it", storage.ErrSubtreeTooLarge, s.root, s.limit))
				}
			}
			// a view that cannot be built is sent with its error: the
			// client keeps the last view it received
			if !s.conn.buffer(ev.event) {
				return errStreamGone
			}
			s.held[p] = heldView{sum: ev.sum}
			sent = true
		}
	}
	clear(s.pending)
	switch {
	case s.resuming:
		s.resuming, sent = false, true
		if !s.synced(len(s.held), true) {
			return errStreamGone
		}
	case sent:
		if at := s.moved(); at != nil && !s.conn.buffer(at) {
			return errStreamGone
		}
	}
	return flush()
}

// treeAfter returns the paths that storage.ListTree counts toward the
// subtree's limit, as of the end of an update of affected: each path below the
// root that holds a chamber or leads to one. affected is sorted, so a chamber
// deleted may come after the new ones it makes room for.
func (s *subtreeStream) treeAfter(ctx context.Context, affected []string) (map[string]struct{}, error) {
	tree := make(map[string]struct{}, len(s.held))
	for h := range s.held {
		if _, ok := slices.BinarySearch(affected, h); !ok {
			addTreePaths(tree, s.root, h)
		}
	}
	for _, p := range affected {
		v, err := s.views.view(ctx, p)
		if err != nil {
			return nil, err
		}
		if v.Stored {
			addTreePaths(tree, s.root, p)
		}
	}
	return tree, nil
}

// addTreePaths adds to tree p, when it lies below root, and each path
// between root and p.
func addTreePaths(tree map[string]struct{}, root, p string) {
	for i := len(root); i < len(p); i++ {
		if p[i] == '/' {
			tree[p[:i+1]] = struct{}{}
		}
	}
}

// affected returns the paths whose views the pending changes may have
// changed, parents first: each pending path, where a chamber may have been
// created or deleted, and each held path at or below one.
func (s *subtreeStream) affected() []string {
	if len(s.pending) == 0 {
		return nil // the stream resumes, and nothing changed
	}
	set := maps.Clone(s.pending)
	_, all := s.pending[s.root]
	for h := range s.held {
		if all {
			set[h] = struct{}{}
			continue
		}
		// a change at h, or at any path between the root and h
		for i := len(s.root); i < len(h); i++ {
			if h[i] != '/' {
				continue
			}
			if _, ok := s.pending[h[:i+1]]; ok {
				set[h] = struct{}{}
				break
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}
