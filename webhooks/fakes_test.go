package webhooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
)

// memory is storage that several servers share, as Postgres and etcd are, in
// memory: tests of the sender's clock run in a synctest bubble, which a
// connection to a database would leave.
type memory struct {
	mu      sync.Mutex
	rev     uint64
	entries map[string]storage.StorageEntry
	watches []chan storage.Change
	// down fails every read and write, and hung never answers one.
	down, hung bool
	// panicsAt is the key at and below which every read panics, or "".
	panicsAt string
	// scanning is how long a scan takes for each entry.
	scanning time.Duration
}

// maxTxnOps is the most changes a transaction of memory takes, as etcd's
// default is.
const maxTxnOps = 128

var errDown = errors.New("the storage is down")

func newMemory() *memory { return &memory{entries: map[string]storage.StorageEntry{}} }

func (m *memory) setDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

func (m *memory) setHung(hung bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hung = hung
}

func (m *memory) setPanicsAt(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panicsAt = key
}

func (m *memory) checkPanic(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.panicsAt != "" && strings.HasPrefix(key, m.panicsAt) {
		panic("boom")
	}
}

// wait returns once the storage answers a request, or with ctx's error.
func (m *memory) wait(ctx context.Context) error {
	m.mu.Lock()
	hung := m.hung
	m.mu.Unlock()
	if hung {
		<-ctx.Done()
	}
	return ctx.Err()
}

func (m *memory) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	m.checkPanic(key)
	if err := m.wait(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	e, ok := m.entries[key]
	if !ok {
		return nil, &storage.NotFoundError{Key: key}
	}
	return &e, nil
}

func (m *memory) Put(ctx context.Context, e storage.StorageEntry) error {
	return m.Txn(ctx, nil, []storage.Op{{Key: e.Key, Value: e.Value}})
}

func (m *memory) Delete(ctx context.Context, key string) error {
	return m.Txn(ctx, nil, []storage.Op{{Key: key}})
}

func (m *memory) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	var names []string
	for key := range m.entries {
		if rest, ok := strings.CutPrefix(key, prefix); ok {
			name, _, _ := strings.Cut(rest, "/")
			names = append(names, name+"/")
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// Scan and ScanKeys yield entries as they are when the scan begins.
func (m *memory) Scan(ctx context.Context, prefix string) iter.Seq2[*storage.StorageEntry, error] {
	return func(yield func(*storage.StorageEntry, error) bool) {
		m.checkPanic(prefix)
		if err := m.wait(ctx); err != nil {
			yield(nil, err)
			return
		}
		m.mu.Lock()
		entries, down, scanning := maps.Clone(m.entries), m.down, m.scanning
		m.mu.Unlock()
		if down {
			yield(nil, errDown)
			return
		}
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			e := entries[key]
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			time.Sleep(scanning) //sleepcheck:allow the fake's latency
			if ctx.Err() != nil {
				yield(nil, ctx.Err())
				return
			}
			if !yield(&e, nil) {
				return
			}
		}
	}
}

func (m *memory) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for e, err := range m.Scan(ctx, prefix) {
			if err != nil {
				yield("", err)
				return
			}
			if !yield(e.Key, nil) {
				return
			}
		}
	}
}

func (m *memory) Close(context.Context) error { return nil }

func (m *memory) Txn(ctx context.Context, checks []storage.Check, ops []storage.Op) error {
	if err := m.wait(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errDown
	}
	if len(ops) > maxTxnOps {
		return storage.ErrTooLarge
	}
	for _, c := range checks {
		if m.entries[c.Key].Version != c.Version {
			return storage.ErrConflict
		}
	}
	m.rev++
	for _, op := range ops {
		if op.Value == nil {
			delete(m.entries, op.Key)
		} else {
			m.entries[op.Key] = storage.StorageEntry{Key: op.Key, Value: op.Value, Version: m.rev}
		}
		for _, w := range m.watches {
			w <- storage.Change{Rev: m.rev, Key: op.Key}
		}
	}
	return nil
}

func (m *memory) Watch(context.Context) <-chan storage.Change {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := make(chan storage.Change, 10_000)
	m.watches = append(m.watches, w)
	return w
}

// call is one call the website received.
type call struct {
	at   time.Time
	id   string
	body string
	// server names the server that made the call.
	server string
	paths  []string
	saved  time.Time
}

// website receives the calls, as an http.RoundTripper. It answers 204 unless
// answer says otherwise.
type website struct {
	mu     sync.Mutex
	calls  []call
	answer func(n int, req *http.Request) (*http.Response, error)
}

func respond(status int, headers ...string) *http.Response {
	res := &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}, Body: http.NoBody}
	for i := 0; i < len(headers); i += 2 {
		res.Header.Set(headers[i], headers[i+1])
	}
	return res
}

// as returns the RoundTripper of the server named name.
func (s *website) as(name string) http.RoundTripper {
	return roundTripper(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var m Message
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.calls = append(s.calls, call{at: time.Now(), id: req.Header.Get("webhook-id"), body: string(body), server: name, paths: m.Data.Paths, saved: m.Timestamp})
		n, answer := len(s.calls), s.answer
		s.mu.Unlock()
		if answer != nil {
			return answer(n, req)
		}
		return respond(http.StatusNoContent), nil
	})
}

func (s *website) received() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// logBuffer holds what a server logs, whose webhooks log side by side.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// answerError returns the error net/http gives for a website that sends
// answer, which is not valid HTTP.
func answerError(t testing.TB, answer string) error {
	client, site := net.Pipe()
	go func() {
		defer site.Close()
		if _, err := http.ReadRequest(bufio.NewReader(site)); err == nil {
			_, _ = io.WriteString(site, answer) // fails once the client has read enough
		}
	}()
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return client, nil }}
	res, err := transport.RoundTrip(httptest.NewRequest(http.MethodPost, "http://www.example.com/", http.NoBody))
	if err == nil {
		res.Body.Close()
		t.Fatalf("net/http can read %q", answer)
	}
	return err
}

// alone is storage of a single server, which neither applies changes together
// nor reports them.
type alone struct{ storage.Storage }

// server is one server with webhooks, as cmd and package http run them.
type server struct {
	t     testing.TB
	store storage.Storage
	hooks *Webhooks
	// ctx carries the server's logger.
	ctx  context.Context
	stop context.CancelFunc
	done chan struct{}
}

// capture returns what the server logs from now on.
func (s *server) capture() *logBuffer {
	logs := &logBuffer{}
	s.ctx = logging.New(logs).WithContext(context.Background())
	return logs
}

// newServer returns a server on store with one webhook, "site", on paths,
// which run starts.
func newServer(t testing.TB, store storage.Storage, transport http.RoundTripper, paths ...string) *server {
	t.Helper()
	w, err := New(storage.NewChambers(store, true), []Config{{Name: "site", URL: "https://www.example.com/api/realm", Paths: paths, Secret: authtest.Ref(t, NewSecret())}})
	if err != nil {
		t.Fatal(err)
	}
	w.transport = transport
	return &server{t: t, store: store, hooks: w, ctx: context.Background()}
}

// start runs the server until halt, or the end of the test.
func (s *server) start() *server {
	s.t.Helper()
	ctx, cancel := context.WithCancel(s.ctx)
	s.stop, s.done = cancel, make(chan struct{})
	var watching sync.WaitGroup
	if feed, ok := storage.ChangeFeed(s.store); ok {
		changes := feed.Watch(ctx)
		watching.Go(func() {
			for {
				select {
				case c, ok := <-changes:
					if !ok {
						return
					}
					s.hooks.Wake(c.Key)
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		defer close(s.done)
		s.hooks.Run(ctx)
		watching.Wait()
	}()
	s.t.Cleanup(s.halt)
	return s
}

// halt shuts the server down, and returns once it has stopped.
func (s *server) halt() {
	s.stop()
	<-s.done
}

// change changes the chamber at path, as chamberWriter.Write does.
func (s *server) change(path string) {
	s.t.Helper()
	s.write(path, `{"rules":{}}`, time.Now())
}

// write writes a chamber at path, saying that the change is made at t.
func (s *server) write(path, chamber string, t time.Time) {
	s.t.Helper()
	notes := s.hooks.Notes(path, false)
	err := storage.Update(context.Background(), s.store, append(notes.Keys(), path), func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		ops, err := notes.Ops(cur, t)
		return append(ops, storage.Op{Key: path, Value: []byte(chamber)}), err
	})
	if _, shared := storage.ChangeFeed(s.store); !shared {
		s.hooks.Wake(append(notes.Keys(), path)...)
	}
	if err != nil {
		s.t.Errorf("changing %s: %v", path, err)
	}
}

// notes returns the paths of the notes stored for the webhook.
func (s *server) notes() []string {
	s.t.Helper()
	var paths []string
	for e, err := range storage.Entries(context.Background(), s.store, notesKey("site")) {
		if err != nil {
			s.t.Fatal(err)
		}
		_, path, ok := parseNoteKey(e.Key)
		if !ok {
			s.t.Errorf("%s is not a note's key", e.Key)
		}
		paths = append(paths, path)
	}
	return paths
}
