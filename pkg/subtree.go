package realm

import (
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
	chamber  *Chamber
	revision uint64
	// err says why the view could not be built.
	err string
}

// decode decodes e, which must name a path. A view without rules, or with
// rules that cannot be read, is one that could not be built.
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

// retrieveSubtree reads the views of root and of every chamber below it.
func (rlm *Realm) retrieveSubtree(ctx context.Context, root string) (_ []subtreeView, err error) {
	ctx, span, end := rlm.traceRefresh(ctx, "retrieveSubtree", root)
	defer func() { end(err) }()

	res, err := rlm.client.GetSubtree(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("could not get the subtree at %q: %w", root, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not get the subtree at %q: %w", root, newStatusError(res))
	}
	views, err := readSubtreeResponse(res, root)
	if err != nil {
		return nil, fmt.Errorf("could not read the subtree at %q: %w", root, err)
	}
	span.SetAttributes(attribute.Int("realm.chambers", len(views)))
	return views, nil
}

// readSubtreeResponse reads a response envelope holding the subtree at
// root, of at most maxSubtreeBytes. It must hold an entry for root, which
// the server always sends, so that a stray answer never wipes out every
// view.
func readSubtreeResponse(res *http.Response, root string) ([]subtreeView, error) {
	views, err := decodeSubtree(&boundedReader{r: res.Body, n: maxSubtreeBytes})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(views, func(v subtreeView) bool { return v.path == root }) {
		return nil, fmt.Errorf("%w: it holds no view of its root %s", errNotSubtree, root)
	}
	return views, nil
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

// decodeSubtreeData decodes the envelope's data, reporting whether it held
// "chambers".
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
// serves at path.
func (rlm *Realm) newView(path string, c *Chamber, rev uint64) *ChamberEntry {
	return &ChamberEntry{rules: c.Rules, attributes: rlm.attributes, version: rlm.semver, revision: rev, path: path,
		evaluations: &viewEvaluations{path: path}}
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

// subtreeStream is the stream of the subtree at the Realm's template root.
// It decodes each event, and applies to the snapshot's views what its
// subtreeSync makes of it.
type subtreeStream struct {
	snap *subtreeSnapshot
	sync *subtreeSync
}

func newSubtreeStream(snap *subtreeSnapshot) *subtreeStream {
	return &subtreeStream{snap: snap, sync: newSubtreeSync()}
}

func (s *subtreeStream) open(ctx context.Context) (*http.Response, error) {
	return s.snap.rlm.client.WatchSubtree(ctx, s.snap.template.root)
}

func (s *subtreeStream) answered(ctx context.Context, res *http.Response, version uint64) error {
	views, err := readSubtreeResponse(res, s.snap.template.root)
	if err != nil {
		return fmt.Errorf("subtree stream: the server answered with neither an event stream nor a subtree: %w", err)
	}
	s.snap.setIf(ctx, views, version)
	return errNotStreaming
}

func (s *subtreeStream) event(ctx context.Context, name, id string, data []byte) (bool, error) {
	switch name {
	case "chamber":
		return false, s.chamber(ctx, id, data)
	case "deleted":
		return false, s.deleted(ctx, data)
	case "synced":
		s.synced(data)
		return true, nil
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
		s.sync.missed()
		rlm.badEvent(ctx, "", err)
		return nil
	}
	v, err := e.decode()
	if err != nil {
		s.sync.missed()
		return fmt.Errorf("subtree stream: %w", err)
	}
	if id != "" {
		v.revision = parseRevision(id)
	}
	if v.chamber == nil {
		s.sync.unbuilt(v.path)
		rlm.badEvent(ctx, v.path, errors.New(v.err))
		return nil
	}
	_, _ = rlm.badEvents.ok()
	view := rlm.newView(v.path, v.chamber, v.revision)
	rlm.noteUnsupported(ctx, v)
	if s.sync.sent(v.path, view) {
		s.snap.views.edit(func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
			if views == nil {
				views = make(map[string]*ChamberEntry)
			}
			views[v.path] = view
			return views, true
		})
	}
	return nil
}

// deleted applies a deleted event.
func (s *subtreeStream) deleted(ctx context.Context, data []byte) error {
	var e subtreeEntry
	if err := json.Unmarshal(data, &e); err != nil {
		s.sync.missed()
		s.snap.rlm.badEvent(ctx, "", err)
		return nil
	}
	if e.Path == "" {
		s.sync.missed()
		return fmt.Errorf(`subtree stream: %w: a deleted event has no "path"`, errNotSubtree)
	}
	path := utils.CanonicalPath(e.Path)
	if s.sync.deleted(path) {
		s.snap.views.edit(func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
			if _, ok := views[path]; !ok {
				return views, false
			}
			delete(views, path)
			return views, true
		})
	}
	return nil
}

// synced applies a synced event (see subtreeSync.synced).
func (s *subtreeStream) synced(data []byte) {
	var body struct {
		Chambers *int `json:"chambers"`
	}
	if json.Unmarshal(data, &body) != nil {
		body.Chambers = nil
	}
	s.snap.views.edit(func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
		return s.sync.synced(body.Chambers, views)
	})
}

// subtreeSync is what one subtree stream has sent, and what each event makes
// of the views held (sdk/conformance/stream.json, which the TypeScript SDK
// follows too). Until the stream's first synced event it stages the views
// the stream sends, which then replace those held; after it, each view and
// deletion applies as it arrives, and each synced event drops the paths the
// stream did not send since the last. It holds no lock and does no I/O: the
// caller applies what it returns to the views (see viewSet.edit). It is not
// safe for concurrent use: it belongs to the goroutine reading its stream,
// as does the subtreeStream holding it.
type subtreeSync struct {
	// staged holds the views sent before the first synced event, and is nil
	// after it.
	staged map[string]*ChamberEntry
	// sentPaths holds the paths sent since the last synced event, built or
	// not.
	sentPaths map[string]struct{}
	// unread reports an event since the last synced event whose path could
	// not be read: then the stream is not known to have sent every path.
	unread bool
}

func newSubtreeSync() *subtreeSync {
	return &subtreeSync{staged: make(map[string]*ChamberEntry), sentPaths: make(map[string]struct{})}
}

// sent records the view sent for path, and reports whether it applies to
// the views held now: false while it is staged.
func (s *subtreeSync) sent(path string, view *ChamberEntry) bool {
	s.sentPaths[path] = struct{}{}
	if s.staged != nil {
		s.staged[path] = view
		return false
	}
	return true
}

// unbuilt records a path sent whose view the server could not build: the
// view held for it stays.
func (s *subtreeSync) unbuilt(path string) {
	s.sentPaths[path] = struct{}{}
}

// missed records an event whose path could not be read.
func (s *subtreeSync) missed() {
	s.unread = true
}

// deleted records the deletion of path, and reports whether it applies to
// the views held now: false while views are staged.
func (s *subtreeSync) deleted(path string) bool {
	delete(s.sentPaths, path)
	if s.staged != nil {
		delete(s.staged, path)
		return false
	}
	return true
}

// synced ends a snapshot of the subtree, whose synced event counts chambers
// (nil when it does not say): it returns the views to hold in place of held,
// and whether they changed. It may change held in place. The first replaces
// held with the staged views; every one drops the paths not sent since the
// last.
//
// It drops them only when the stream is known to have sent every path: no
// event's path went unread, and it sent at least chambers paths (which
// counts views the server could not build too). Otherwise it cannot tell a
// deleted chamber from one it missed, so it keeps the views of the paths not
// sent: dropping a view it cannot rebuild would serve its parent's instead.
func (s *subtreeSync) synced(chambers *int, held map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
	complete := !s.unread && (chambers == nil || len(s.sentPaths) >= *chambers)
	sent := s.sentPaths
	s.sentPaths = make(map[string]struct{}, len(sent))
	s.unread = false

	if staged := s.staged; staged != nil {
		s.staged = nil
		for path, view := range held {
			if _, ok := staged[path]; ok {
				continue
			}
			// sent but not built, or perhaps not built
			if _, ok := sent[path]; ok || !complete {
				staged[path] = view
			}
		}
		return staged, true
	}
	if !complete {
		return held, false
	}
	n := len(held)
	maps.DeleteFunc(held, func(path string, _ *ChamberEntry) bool {
		_, ok := sent[path]
		return !ok
	})
	return held, len(held) != n
}

// badEvent logs, rate-limited, a streamed view that was skipped.
func (rlm *Realm) badEvent(ctx context.Context, path string, err error) {
	if log, n := rlm.badEvents.fail(time.Now()); log {
		ev := rlm.logger.WarnCtx(ctx).Err(err).Int("failures", n)
		if path != "" {
			ev = ev.Str("path", path)
		}
		ev.Msg("skipped a streamed chamber that could not be read; keeping the last one")
	}
}
