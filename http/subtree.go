package http

import (
	"context"
	"crypto/sha256"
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
	// Position is the client's position; "" when streams do not resume.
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

// list returns what storage.ListStored does for the subtree at root, with an
// error to answer the request with.
func (s *subtrees) list(ctx context.Context, root string) (paths, stored []string, err error) {
	paths, stored, err = storage.ListStored(ctx, s.chambers.Store(), root, s.limit)
	if errors.Is(err, storage.ErrSubtreeTooLarge) {
		err = fmt.Errorf("%w; read a smaller subtree", err)
	}
	return paths, stored, err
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
	paths, _, err := s.list(ctx, root)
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
	for v, err := range s.chambers.ReadTree(ctx, paths) {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			noteFailure(ctx, http.StatusInternalServerError, fmt.Errorf("the subtree read failed after %d chambers: %w", n, err))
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
	retry := stream.retry

	// attempt runs step, and schedules it to run again after a failed read.
	// It returns false when the stream should end.
	attempt := func(step func() error) bool {
		err := step()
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
	update := func() bool { return attempt(func() error { return st.update(ctx) }) }

	if !attempt(func() error { return first(ctx) }) {
		return
	}
	onSignal := func() bool {
		st.take()
		return update()
	}
	stream.run(ctx, onSignal, update, nil)
}

// errStreamGone reports that a stream's client is gone.
var errStreamGone = errors.New("the stream's client is gone")

// heldView is what a subtree stream last sent for a path it holds.
type heldView struct {
	// sum is the hash of the data last sent, or zero when it was an earlier
	// stream that sent it (see resume): the view is then sent again the first
	// time a change may have altered it.
	sum [sha256.Size]byte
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
	// pending holds the paths below the root whose changes are not sent yet.
	pending map[string]struct{}
	// pendingAll reports a change at or above the root not sent yet: it may
	// change every view.
	pendingAll bool
	// resyncDue reports that the client needs a whole snapshot: the
	// stream cannot tell which views changed, or the last snapshot failed.
	resyncDue bool
	// relistDue reports that this server may have missed changes: the
	// subtree may hold chambers that no pending change names.
	relistDue bool
	// listed holds the subtree's paths, as listed again for relistDue, until
	// the views at each are sent. Other streams share it.
	listed []string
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
	paths, stored, err := s.list(ctx, s.root)
	if err != nil {
		return nil, err
	}
	if since != "" {
		return s.update, s.resume(ctx, since, stored)
	}
	s.resyncDue = true // should the snapshot fail
	return func(ctx context.Context) error { return s.snapshot(ctx, paths) }, nil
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
	case storage.IsReservedPath(path):
		// realm's metadata is never a chamber
	case strings.HasPrefix(s.root, path):
		s.pendingAll = true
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

// moved returns a position event, or "" when the client's position has not
// moved since it was last given, or there is none to give.
func (s *subtreeStream) moved() string {
	if s.told == s.heard {
		return ""
	}
	at := s.at()
	if at == "" {
		return ""
	}
	data, _ := json.Marshal(positionEvent{Position: at})
	return eventText("position", 0, data)
}

// beat returns what to send with a heartbeat: a position event, when changes
// elsewhere have moved the client's position. It returns "" while changes
// that concern the client are pending, whose signal or retry is still to come.
func (s *subtreeStream) beat() string {
	s.take()
	if s.resyncDue || s.relistDue || s.pendingAll || len(s.pending) > 0 {
		return ""
	}
	return s.moved()
}

// synced writes the synced event that follows a snapshot or, when resumed,
// what changed since an earlier stream, with chambers views in all.
func (s *subtreeStream) synced(chambers int, resumed bool) bool {
	data, _ := json.Marshal(syncedEvent{Chambers: chambers, Resumed: resumed, Position: s.at()})
	return s.conn.buffer(eventText("synced", 0, data))
}

// snapshot sends the view of every path in paths (from ListTree), views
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
		data, sum := v.event(s.principal)
		if !s.conn.buffer(eventText("chamber", v.id, data)) {
			return errStreamGone
		}
		held[p] = heldView{sum: sum}
	}
	var gone []string
	for p := range s.held {
		if _, ok := held[p]; !ok {
			gone = append(gone, p)
		}
	}
	slices.Sort(gone)
	for _, p := range gone {
		data, _ := json.Marshal(subtreeEvent{Path: p})
		if !s.conn.buffer(eventText("deleted", 0, data)) {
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
	paths, err := s.views.tree(ctx, s.root, s.limit)
	if err != nil {
		return err
	}
	return s.snapshot(ctx, paths)
}

// relist lists the subtree again, so that update looks at every chamber it
// now holds as well as every view the client does.
func (s *subtreeStream) relist(ctx context.Context) error {
	paths, err := s.views.tree(ctx, s.root, s.limit)
	if err != nil {
		return err
	}
	if err := s.views.prefill(ctx, paths); err != nil {
		return err
	}
	s.listed, s.pendingAll = paths, true
	s.relistDue = false
	return nil
}

// restart forgets the changes announced so far: the caller is about to list
// the subtree and read every view, which covers them.
func (s *subtreeStream) restart() {
	s.heard = s.sub.Take().heard
	s.settle()
	s.relistDue = false
}

// settle forgets the pending changes, once they have been sent.
func (s *subtreeStream) settle() {
	clear(s.pending)
	s.pendingAll = false
	s.listed = nil
}

// update sends the views that pending changes affect and that differ from
// what the client holds, and deleted for the paths that no longer hold a
// chamber, then the client's position, or synced when the stream is resuming,
// flushing them together. After a failed read the changes stay
// pending. A new chamber that takes the subtree past its limit returns an
// error wrapping storage.ErrSubtreeTooLarge, which ends the stream: the
// client reconnects, and is refused as ListTree would.
func (s *subtreeStream) update(ctx context.Context) error {
	if s.resyncDue {
		return s.resync(ctx)
	}
	if s.relistDue {
		if err := s.relist(ctx); err != nil {
			return err
		}
	}
	if !s.pendingAll && len(s.pending) == 0 && !s.resuming {
		return nil
	}
	// tree holds the paths below the root that the held views lead to,
	// built when the first new chamber is held, and again after a deletion
	var tree map[string]struct{}
	sent := false
	flush := func() error {
		if sent && !s.conn.flush() {
			return errStreamGone
		}
		return nil
	}
	for _, p := range s.affected() {
		v, err := s.views.view(ctx, p)
		if err != nil {
			if ferr := flush(); ferr != nil {
				return ferr
			}
			return err
		}
		h, held := s.held[p]
		data, sum := v.event(s.principal)
		switch {
		case p != s.root && !v.Stored:
			// an earlier stream may have sent it, when this one resumes
			if !held && !s.resuming {
				continue
			}
			delete(s.held, p)
			tree = nil
			data, _ := json.Marshal(subtreeEvent{Path: p})
			if !s.conn.buffer(eventText("deleted", 0, data)) {
				return errStreamGone
			}
			sent = true
		case held && h.sum == sum:
			// unchanged, or failing as it did
		default:
			if !held && s.limit > 0 {
				if tree == nil {
					tree = s.heldTree()
				}
				addTreePaths(tree, s.root, p)
				if len(tree) > s.limit {
					if err := flush(); err != nil {
						return err
					}
					return fmt.Errorf("%w: %s has more than %d chambers below it", storage.ErrSubtreeTooLarge, s.root, s.limit)
				}
			}
			// a view that cannot be built is sent with its error: the
			// client keeps the last view it received
			if !s.conn.buffer(eventText("chamber", v.id, data)) {
				return errStreamGone
			}
			s.held[p] = heldView{sum: sum}
			sent = true
		}
	}
	s.settle()
	switch {
	case s.resuming:
		s.resuming, sent = false, true
		if !s.synced(len(s.held), true) {
			return errStreamGone
		}
	case sent:
		if at := s.moved(); at != "" && !s.conn.buffer(at) {
			return errStreamGone
		}
	}
	return flush()
}

// heldTree returns the paths below the root that the held views lead to:
// each held path below the root and each path between the root and it, the
// paths storage.ListTree counts toward a subtree's limit.
func (s *subtreeStream) heldTree() map[string]struct{} {
	tree := make(map[string]struct{}, len(s.held))
	for h := range s.held {
		addTreePaths(tree, s.root, h)
	}
	return tree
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
// changed, parents first: each changed path below the root, which may have
// been created or deleted, and each held path at or below one; with a change
// at or above the root, the root and every held path; and after a relist,
// every path listed too.
func (s *subtreeStream) affected() []string {
	set := make(map[string]struct{}, len(s.pending)+len(s.listed))
	for p := range s.pending {
		set[p] = struct{}{}
	}
	for _, p := range s.listed {
		set[p] = struct{}{}
	}
	if s.pendingAll {
		set[s.root] = struct{}{}
	}
	for h := range s.held {
		if s.pendingAll {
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
	return slices.Sorted(func(yield func(string) bool) {
		for p := range set {
			if !yield(p) {
				return
			}
		}
	})
}
