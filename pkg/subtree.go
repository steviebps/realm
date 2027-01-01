package realm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel/attribute"
)

// maxSubtreeBytes bounds a subtree read (see WithPathTemplate). The server
// caps a subtree at 10,000 chambers by default, so this allows views of
// about 100 KiB each on average. The response is decoded as it is read, one
// view at a time, so it is never held whole in memory. It bounds the
// decoded bytes: a gzipped response (which the HTTP client decompresses
// as it reads) cannot inflate past it. A variable, so tests can lower it.
var maxSubtreeBytes int64 = 1 << 30

// errNotSubtree reports an answer to a subtree read or watch that is not a
// subtree: the server likely predates subtree reads.
var errNotSubtree = errors.New("not a subtree; the realm server may predate subtree reads (?subtree=true): upgrade it, or use WithPath")

// errTooLarge reports a subtree read larger than maxSubtreeBytes.
var errTooLarge = fmt.Errorf("the response is larger than %d bytes", maxSubtreeBytes)

// subtreeEntry is one view of a subtree read, or the data of a subtree
// stream's chamber or deleted event, as the server sends it.
type subtreeEntry struct {
	Path     string          `json:"path"`
	Rules    json.RawMessage `json:"rules"`
	Revision json.RawMessage `json:"revision"`
	Error    string          `json:"error"`
}

// subtreeView is a decoded subtreeEntry.
type subtreeView struct {
	// path is the view's canonical path.
	path string
	// chamber is the view, or nil when it could not be built (see err).
	chamber  *receivedChamber
	revision uint64
	// err says why the view could not be built.
	err string
}

// decode decodes e, which must name a path. A view without rules, or with
// rules that cannot be read or are larger than maxChamberBytes, is one that
// could not be built.
func (e *subtreeEntry) decode() (subtreeView, error) {
	if e.Path == "" {
		return subtreeView{}, fmt.Errorf(`%w: an entry has no "path"`, errNotSubtree)
	}
	v := subtreeView{path: utils.CanonicalPath(e.Path), revision: parseRevision(string(e.Revision))}
	switch {
	case e.Error != "":
		v.err = e.Error
	case e.Rules == nil:
		v.err = `the entry holds neither "rules" nor "error"`
	case len(e.Rules) > maxChamberBytes:
		v.err = fmt.Sprintf("the view is larger than %d bytes", maxChamberBytes)
	default:
		c, err := chamberFromRules(e.Rules)
		if err != nil {
			v.err = err.Error()
			break
		}
		v.chamber = c
	}
	return v, nil
}

// subtreeRead is what a subtree read delivered.
type subtreeRead struct {
	views []subtreeView
	// position is the views' (see api.PositionHeader); empty when the server
	// gave none.
	position string
}

// retrieveSubtree reads the views of root and of every chamber below it.
func (rlm *Realm) retrieveSubtree(ctx context.Context, root string) (_ subtreeRead, err error) {
	ctx, span, end := rlm.traceRefresh(ctx, "retrieveSubtree", root)
	defer func() { end(err) }()

	res, err := rlm.client.GetSubtree(ctx, root)
	if err != nil {
		return subtreeRead{}, fmt.Errorf("could not get the subtree at %q: %w", root, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return subtreeRead{}, fmt.Errorf("could not get the subtree at %q: %w", root, newStatusError(res))
	}
	read, err := readSubtreeResponse(res, root)
	if err != nil {
		return subtreeRead{}, fmt.Errorf("could not read the subtree at %q: %w", root, err)
	}
	span.SetAttributes(attribute.Int("realm.chambers", len(read.views)))
	return read, nil
}

// readSubtreeResponse reads a response envelope holding the subtree at
// root, of at most maxSubtreeBytes. It must hold an entry for root, which
// the server always sends, so that a stray answer never wipes out every
// view.
func readSubtreeResponse(res *http.Response, root string) (subtreeRead, error) {
	views, err := decodeSubtree(&boundedReader{r: res.Body, n: maxSubtreeBytes})
	if err != nil {
		return subtreeRead{}, err
	}
	if !slices.ContainsFunc(views, func(v subtreeView) bool { return v.path == root }) {
		return subtreeRead{}, fmt.Errorf("%w: it holds no view of its root %s", errNotSubtree, root)
	}
	return subtreeRead{views: views, position: res.Header.Get(api.PositionHeader)}, nil
}

// decodeSubtree decodes a response envelope holding a subtree,
// {"data":{"chambers":[…]}}, one entry at a time. Like readChamberResponse,
// it ignores fields it does not know.
func decodeSubtree(r io.Reader) ([]subtreeView, error) {
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{'); err != nil {
		return nil, fmt.Errorf("the response is not a realm response: %w", err)
	}
	var (
		views    []subtreeView
		found    bool
		messages []string
	)
	for dec.More() {
		name, err := objectKey(dec)
		if err != nil {
			return nil, err
		}
		switch {
		case strings.EqualFold(name, "data"):
			views, found, err = decodeSubtreeData(dec)
		case strings.EqualFold(name, "errors"):
			err = dec.Decode(&messages)
		default:
			err = dec.Decode(new(json.RawMessage))
		}
		if err != nil {
			return nil, err
		}
	}
	if err := expectDelim(dec, '}'); err != nil {
		return nil, err
	}
	if len(messages) > 0 {
		return nil, errors.New(strings.Join(messages, "; "))
	}
	if !found {
		return nil, fmt.Errorf(`%w: the response holds no "chambers"`, errNotSubtree)
	}
	return views, nil
}

func decodeSubtreeData(dec *json.Decoder) (views []subtreeView, found bool, err error) {
	if err := expectDelim(dec, '{'); err != nil {
		return nil, false, fmt.Errorf("%w: its data is not an object", errNotSubtree)
	}
	for dec.More() {
		name, err := objectKey(dec)
		if err != nil {
			return nil, false, err
		}
		if !strings.EqualFold(name, "chambers") {
			if err := dec.Decode(new(json.RawMessage)); err != nil {
				return nil, false, err
			}
			continue
		}
		if err := expectDelim(dec, '['); err != nil {
			return nil, false, fmt.Errorf(`%w: its "chambers" is not a list`, errNotSubtree)
		}
		views = views[:0]
		for dec.More() {
			var e subtreeEntry
			if err := dec.Decode(&e); err != nil {
				return nil, false, err
			}
			v, err := e.decode()
			if err != nil {
				return nil, false, err
			}
			views = append(views, v)
		}
		if err := expectDelim(dec, ']'); err != nil {
			return nil, false, err
		}
		found = true
	}
	return views, found, expectDelim(dec, '}')
}

// expectDelim reads the next token, which must be d.
func expectDelim(dec *json.Decoder, d json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != d {
		return fmt.Errorf("expected %v, found %v", d, tok)
	}
	return nil
}

// objectKey reads the name of an object's next field.
func objectKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	name, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("expected a field name, found %v", tok)
	}
	return name, nil
}

// boundedReader reads from r until n bytes have been read, then fails with
// errTooLarge if r holds more.
type boundedReader struct {
	r io.Reader
	n int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.n <= 0 {
		var one [1]byte
		n, err := b.r.Read(one[:])
		if n > 0 {
			return 0, errTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.n {
		p = p[:b.n]
	}
	n, err := b.r.Read(p)
	b.n -= int64(n)
	return n, err
}

// newView returns the read view of the chamber c at path (canonical), at
// the server's revision rev. It shares c's rules and realm's process-wide
// attributes, which nothing changes afterwards, and counts the values it
// serves.
func (rlm *Realm) newView(path string, c *receivedChamber, rev uint64) *ChamberEntry {
	return &ChamberEntry{rules: c.Rules, attributes: rlm.attributes, version: rlm.semver, revision: rev, path: path,
		digest: c.digest, evaluations: &viewEvaluations{}}
}

// noteUnsupported logs, once each, the flags of views that this SDK cannot
// fully evaluate: a flag of an unknown type returns the caller's default, and
// a rule with an unknown operator never matches.
func (rlm *Realm) noteUnsupported(ctx context.Context, views ...subtreeView) {
	var found map[string]string
	for _, v := range views {
		if v.chamber == nil {
			continue
		}
		for _, key := range v.chamber.unsupportedFlags() {
			if found == nil {
				found = make(map[string]string)
			}
			if _, ok := found[key]; !ok {
				found[key] = v.path
			}
		}
	}
	if len(found) == 0 {
		return
	}
	rlm.mu.Lock()
	if rlm.unsupportedSeen == nil {
		rlm.unsupportedSeen = make(map[string]struct{}, len(found))
	}
	var fresh []string
	for key := range found {
		if _, ok := rlm.unsupportedSeen[key]; !ok {
			rlm.unsupportedSeen[key] = struct{}{}
			fresh = append(fresh, key)
		}
	}
	rlm.mu.Unlock()
	if len(fresh) == 0 {
		return
	}
	slices.Sort(fresh)
	rlm.logger.WarnCtx(ctx).Strs("flags", fresh).Str("path", found[fresh[0]]).Msg("these flags use flag types or targeting operators this version of the realm SDK does not support: a flag of an unknown type returns the caller's default, and a rule with an unknown operator never matches; upgrade the SDK")
}

// streamHandler applies what one stream sends: a single chamber, or a
// subtree.
type streamHandler interface {
	// open opens the stream.
	open(ctx context.Context) (*http.Response, error)
	// answered handles an answer that is not an event stream, received while
	// the snapshot was at version. It returns errNotStreaming when it applied
	// what the server sent instead (the server predates streaming).
	answered(ctx context.Context, res *http.Response, version uint64) error
	// event handles one event, reporting whether the stream has delivered
	// (see Realm.streamDelivered), or an error that ends the stream.
	event(ctx context.Context, name, id string, data []byte) (bool, error)
}

// chamberStream is the stream of a chamber snapshot's chamber.
type chamberStream struct{ snap *chamberSnapshot }

func (s chamberStream) open(ctx context.Context) (*http.Response, error) {
	return s.snap.rlm.client.Watch(ctx, s.snap.path)
}

func (s chamberStream) answered(ctx context.Context, res *http.Response, version uint64) error {
	// A server that predates streaming ignores ?watch=true and answers with
	// the chamber. Anything else (a proxy's sign-in page, say) is a failed
	// attempt, retried as a stream.
	c, rev, err := readChamberResponse(res)
	if err != nil {
		return fmt.Errorf("chamber stream: the server answered with neither an event stream nor a chamber: %w", err)
	}
	s.snap.set(ctx, c, rev, &version)
	return errNotStreaming
}

func (s chamberStream) event(ctx context.Context, name, id string, data []byte) (bool, error) {
	// Only chamber events carry a chamber; others, which a newer server may
	// send, are skipped, as the TypeScript SDK skips them.
	if name != "chamber" {
		return false, nil
	}
	return s.snap.applyEvent(ctx, data, parseRevision(id)), nil
}

// subtreeStream is the stream of the subtree at the Realm's template root,
// which continues from the position of the views held, if they have one. It
// decodes each event, and applies to the snapshot's views what its
// subtreeSync makes of it.
type subtreeStream struct {
	snap *subtreeSnapshot
	sync *subtreeSync
}

func newSubtreeStream(snap *subtreeSnapshot) *subtreeStream {
	return &subtreeStream{snap: snap, sync: newSubtreeSync()}
}

func (s *subtreeStream) open(ctx context.Context) (*http.Response, error) {
	since := s.snap.views.currentPosition()
	s.sync.continues = since != ""
	return s.snap.rlm.client.WatchSubtreeSince(ctx, s.snap.template.root, since)
}

func (s *subtreeStream) answered(ctx context.Context, res *http.Response, version uint64) error {
	read, err := readSubtreeResponse(res, s.snap.template.root)
	if err != nil {
		return fmt.Errorf("subtree stream: the server answered with neither an event stream nor a subtree: %w", err)
	}
	s.snap.setIf(ctx, read, version)
	return errNotStreaming
}

func (s *subtreeStream) event(ctx context.Context, name, id string, data []byte) (bool, error) {
	switch name {
	case "chamber":
		return false, s.chamber(ctx, id, data)
	case "deleted":
		return false, s.deleted(ctx, data)
	case "position":
		s.position(ctx, data)
		return false, nil
	case "synced":
		return true, s.synced(data)
	}
	// Events with other names, which newer servers may send, are skipped.
	return false, nil
}

// chamber applies a chamber event. One that names no path ends the stream:
// the server does not stream subtrees.
func (s *subtreeStream) chamber(ctx context.Context, id string, data []byte) error {
	rlm := s.snap.rlm
	var e subtreeEntry
	if err := json.Unmarshal(data, &e); err != nil {
		s.missed()
		rlm.badEvent(ctx, "chamber", "", err)
		return nil
	}
	v, err := e.decode()
	if err != nil {
		s.missed()
		return fmt.Errorf("subtree stream: %w", err)
	}
	if id != "" {
		v.revision = parseRevision(id)
	}
	if v.chamber == nil {
		s.apply(viewChange{path: v.path})
		rlm.badEvent(ctx, "chamber", v.path, errors.New(v.err))
		return nil
	}
	_, _ = rlm.badEvents.OK()
	rlm.noteUnsupported(ctx, v)
	s.apply(viewChange{path: v.path, view: rlm.newView(v.path, v.chamber, v.revision)})
	return nil
}

// deleted applies a deleted event.
func (s *subtreeStream) deleted(ctx context.Context, data []byte) error {
	var e subtreeEntry
	if err := json.Unmarshal(data, &e); err != nil {
		s.missed()
		s.snap.rlm.badEvent(ctx, "chamber", "", err)
		return nil
	}
	if e.Path == "" {
		s.missed()
		return fmt.Errorf(`subtree stream: %w: a deleted event has no "path"`, errNotSubtree)
	}
	s.apply(viewChange{path: utils.CanonicalPath(e.Path), deleted: true})
	return nil
}

// apply applies the change c to the views, or leaves it staged.
func (s *subtreeStream) apply(c viewChange) {
	if s.sync.sent(c) {
		s.snap.views.edit(func(held *viewState) bool { return held.apply(c) })
	}
}

// missed notes an event whose path could not be read. What it changed is not
// known, so neither is how far the views are complete.
func (s *subtreeStream) missed() {
	if s.sync.missed() {
		s.snap.views.setPosition("")
	}
}

// position applies a position event. One that brings none is skipped: the
// views stay complete as far as they were.
func (s *subtreeStream) position(ctx context.Context, data []byte) {
	var body struct {
		Position string `json:"position"`
	}
	err := json.Unmarshal(data, &body)
	if err == nil && body.Position == "" {
		err = errors.New(`it has no "position"`)
	}
	if err != nil {
		s.snap.rlm.badEvent(ctx, "position", "", err)
		return
	}
	if s.sync.positioned() {
		s.snap.views.setPosition(body.Position)
	}
}

// synced applies a synced event. It returns an error, which ends the stream,
// when the stream may not continue from the views held (see
// subtreeSync.synced).
func (s *subtreeStream) synced(data []byte) (err error) {
	var ev *syncedData
	if json.Unmarshal(data, &ev) != nil {
		ev = nil
	}
	s.snap.views.edit(func(held *viewState) (changed bool) {
		changed, err = s.sync.synced(ev, held)
		return changed
	})
	return err
}

// syncedData is the data of a synced event.
type syncedData struct {
	// Chambers is nil when the event does not count them.
	Chambers *int   `json:"chambers"`
	Resumed  bool   `json:"resumed"`
	Position string `json:"position"`
}

// subtreeSync is what one subtree stream has sent, and what each event makes
// of the views held (sdk/conformance/stream.json, which the TypeScript SDK
// follows too). It stages what the stream sends until its first synced event,
// and applies that together; after it, each view and deletion applies as it
// arrives. Each synced event that ends a snapshot drops the paths the stream
// did not send since the last. It holds no lock and does no I/O: the caller
// applies the changes to the views (see viewSet.edit). It is not safe for
// concurrent use: it belongs to the goroutine reading its stream, as does the
// subtreeStream holding it.
type subtreeSync struct {
	// continues reports that the stream was asked to continue from the
	// position of the views held.
	continues bool
	// live reports that the first synced event has arrived.
	live bool
	// staged holds, by path, the changes sent before it that still count (see
	// stage).
	staged map[string][]viewChange
	// sentPaths holds the paths sent since the last synced event, built or
	// not.
	sentPaths map[string]struct{}
	// unread reports an event since the last synced event whose path could
	// not be read: then the stream is not known to have sent every path.
	unread bool
	// lacking reports that the views may lack a change the stream sent or
	// left out. They then have no position until a whole snapshot arrives.
	lacking bool
}

func newSubtreeSync() *subtreeSync {
	return &subtreeSync{staged: make(map[string][]viewChange), sentPaths: make(map[string]struct{})}
}

// sent records the change c, and reports whether it applies to the views held
// now: false while it is staged.
func (s *subtreeSync) sent(c viewChange) bool {
	if c.deleted {
		delete(s.sentPaths, c.path)
	} else {
		s.sentPaths[c.path] = struct{}{}
	}
	if !s.live {
		s.stage(c)
	}
	return s.live
}

// stage stages the change c in place of the changes of its path it makes
// irrelevant, so that a snapshot the server starts over, which it does as
// often as reading the chambers fails, does not grow what is staged.
func (s *subtreeSync) stage(c viewChange) {
	was := s.staged[c.path]
	switch {
	case c.deleted || c.view != nil:
		s.staged[c.path] = append(was[:0], c)
	case len(was) == 0 || was[len(was)-1].deleted:
		// The view could not be built, so the one before it stays, unless
		// that was deleted: then the path is known again, without a view.
		s.staged[c.path] = append(was, c)
	}
}

// missed records an event whose path could not be read, and reports whether
// the views held now may lack its change: false while changes are staged.
func (s *subtreeSync) missed() bool {
	s.unread, s.lacking = true, true
	return s.live
}

// positioned reports whether a position the stream sends is the views' now.
func (s *subtreeSync) positioned() bool {
	return s.live && !s.lacking
}

// synced applies to held a synced event, nil when it could not be read, and
// before it, what is staged; it reports whether the views changed. The first
// always counts as a change, so that no read begun before it replaces them.
//
// A snapshot drops the paths not sent since the last synced event, but only
// when the stream is known to have sent every path: no event's path went
// unread, and it sent at least as many as the event counts (which includes
// views the server could not build). Otherwise it cannot tell a deleted
// chamber from one it missed, so it keeps the views of the paths not sent:
// dropping a view it cannot rebuild would serve its parent's instead.
//
// A stream that resumed left out what did not change, so it drops nothing.
// When its count is not that of the paths held, or is missing, the stream may
// not have continued from the views held: synced returns an error, and leaves
// them without a position, so that the next stream sends every view.
func (s *subtreeSync) synced(ev *syncedData, held *viewState) (changed bool, err error) {
	if ev == nil {
		// had it said that the stream resumed, the stream left paths out
		ev = &syncedData{Resumed: s.continues && !s.live}
	}
	sent, unread := s.sentPaths, s.unread
	s.sentPaths, s.unread = make(map[string]struct{}, len(sent)), false
	if !s.live {
		s.live, changed = true, true
		if held.views == nil {
			held.views = make(map[string]*ChamberEntry, len(s.staged))
		}
		for _, changes := range s.staged {
			for _, c := range changes {
				held.apply(c)
			}
		}
		s.staged = nil
	}
	held.position = ""

	switch known := len(held.views); {
	case !ev.Resumed:
		s.lacking = unread || ev.Chambers != nil && len(sent) < *ev.Chambers
		if s.lacking {
			break
		}
		for path := range held.views {
			if _, ok := sent[path]; !ok {
				held.apply(viewChange{path: path, deleted: true})
				changed = true
			}
		}
	case ev.Chambers == nil:
		return changed, errors.New("subtree stream: it resumed, but its synced event does not count the chambers; asking for every view again")
	case *ev.Chambers != known:
		return changed, fmt.Errorf("subtree stream: it resumed with %d chambers, and realm knows of %d; asking for every view again", *ev.Chambers, known)
	}
	if !s.lacking {
		held.position = ev.Position
	}
	return changed, nil
}

// badEvent logs, rate-limited, a streamed event that was skipped: the kind
// ("chamber" or "position") of what it brings, and its path, if known.
func (rlm *Realm) badEvent(ctx context.Context, kind, path string, err error) {
	if log, n := rlm.badEvents.Fail(time.Now()); log {
		ev := rlm.logger.WarnCtx(ctx).Err(err).Int("failures", n)
		if path != "" {
			ev = ev.Str("path", path)
		}
		ev.Msg("skipped a streamed " + kind + " that could not be read; keeping the last one")
	}
}
