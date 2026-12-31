package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
)

// newWebhooks returns webhooks over chambers: one, "site", which calls url
// when a value at or below path may have changed.
func newWebhooks(t *testing.T, chambers *storage.Chambers, url, path string) *webhooks.Webhooks {
	t.Helper()
	hooks, err := webhooks.New(chambers, []webhooks.Config{{Name: "site", URL: url, Paths: []string{path}, Secret: authtest.Ref(t, webhooks.NewSecret())}})
	if err != nil {
		t.Fatal(err)
	}
	return hooks
}

// journal is storage that records its reads and changes, in order.
type journal struct {
	storage.Storage
	mu  sync.Mutex
	ops []string
}

func (j *journal) record(op string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ops = append(j.ops, op)
}

func (j *journal) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	j.record("get " + key)
	return j.Storage.Get(ctx, key)
}

func (j *journal) Put(ctx context.Context, e storage.StorageEntry) error {
	j.record("put " + e.Key)
	return j.Storage.Put(ctx, e)
}

func (j *journal) Delete(ctx context.Context, key string) error {
	j.record("delete " + key)
	return j.Storage.Delete(ctx, key)
}

// TestWritesLeaveNotes checks that each write leaves the webhooks' note of it
// before it changes the chamber, having read the note first: storage.Update
// locks only the keys it reads on a backend without transactions, so a write
// that did not list the note's could replace it while the sender deletes it,
// and lose it.
func TestWritesLeaveNotes(t *testing.T) {
	ctx := context.Background()
	strg := &journal{Storage: newBigCache(t)}
	chambers := storage.NewChambers(strg, true)
	var announced []string
	w := newChamberWriter(chambers, newWebhooks(t, chambers, "https://www.example.com/", "/prod/a/"), func(keys ...string) { announced = append(announced, keys...) }, 0)
	noteOf := func(path string) string {
		return "/_realm/webhooks/notes/site" + path
	}
	for _, tt := range []struct {
		name string
		req  writeRequest
		// note is the path of the note left, "" for none
		note string
		// change is the chamber's first change
		change string
	}{
		{"a PUT above", writeRequest{Path: "/prod/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/", "put /prod/"},
		{"a PUT", writeRequest{Path: "/prod/a/x/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/a/x/", "put /prod/a/x/"},
		{"a PATCH", writeRequest{Path: "/prod/a/x/", Operation: PatchOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/a/x/", "put /prod/a/x/"},
		{"a PUT beside", writeRequest{Path: "/prod/b/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "", "put /prod/b/"},
		{"a recursive DELETE", writeRequest{Path: "/prod/a/", Operation: DeleteOperation, Recursive: true}, "/prod/a/", "delete /prod/a/x/"},
		{"a DELETE", writeRequest{Path: "/prod/", Operation: DeleteOperation}, "/prod/", "delete /prod/"},
	} {
		strg.ops, announced = nil, nil
		if _, err := w.Write(ctx, tt.req); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if tt.note == "" {
			if slices.ContainsFunc(strg.ops, func(op string) bool { return strings.Contains(op, "/webhooks/") }) {
				t.Errorf("%s left a note: %v", tt.name, strg.ops)
			}
			continue
		}
		read, left, changed := slices.Index(strg.ops, "get "+noteOf(tt.note)), slices.Index(strg.ops, "put "+noteOf(tt.note)), slices.Index(strg.ops, tt.change)
		if read < 0 || left < read || changed < left {
			t.Errorf("%s: want the note read, then left, then the chamber changed; got %v", tt.name, strg.ops)
		}
		if n := strings.Count(strings.Join(strg.ops, "\n"), "put /_realm/webhooks/"); n != 1 {
			t.Errorf("%s left %d notes, want one: %v", tt.name, n, strg.ops)
		}
		if !slices.Contains(announced, noteOf(tt.note)) {
			t.Errorf("%s announced %v, without its note", tt.name, announced)
		}
	}
}

// TestRecursiveDeleteLeavesNote checks that, on a server whose chambers do not
// inherit, only a recursive delete above a webhook's paths leaves it a note.
func TestRecursiveDeleteLeavesNote(t *testing.T) {
	chambers := storage.NewChambers(newBigCache(t), false)
	var announced []string
	w := newChamberWriter(chambers, newWebhooks(t, chambers, "https://www.example.com/", "/prod/a/"), func(keys ...string) { announced = keys }, 0)
	for _, tt := range []struct {
		req  writeRequest
		want []string
	}{
		{writeRequest{Path: "/prod/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, []string{"/prod/"}},
		{writeRequest{Path: "/prod/", Operation: DeleteOperation, Recursive: true}, []string{"/prod/", "/_realm/webhooks/notes/site/prod/"}},
	} {
		if _, err := w.Write(t.Context(), tt.req); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(announced, tt.want) {
			t.Errorf("%s of /prod/ announced %v, want %v", tt.req.Operation, announced, tt.want)
		}
	}
}

// refusing is storage that saves nothing at key.
type refusing struct {
	storage.Storage
	key string
}

func (r *refusing) Put(ctx context.Context, e storage.StorageEntry) error {
	if e.Key == r.key {
		return errors.New("the storage is down")
	}
	return r.Storage.Put(ctx, e)
}

// TestFailedWriteWakesSender checks that a write that failed, perhaps after
// part of it landed, still announces its note.
func TestFailedWriteWakesSender(t *testing.T) {
	chambers := storage.NewChambers(&refusing{newBigCache(t), "/prod/a/"}, true)
	var announced []string
	w := newChamberWriter(chambers, newWebhooks(t, chambers, "https://www.example.com/", "/prod/"), func(keys ...string) { announced = keys }, 0)
	if _, err := w.Write(t.Context(), writeRequest{Path: "/prod/a/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}); err == nil {
		t.Fatal("the write succeeded")
	}
	if want := []string{"/prod/a/", "/_realm/webhooks/notes/site/prod/a/"}; !slices.Equal(announced, want) {
		t.Errorf("announced %v, want %v", announced, want)
	}
}

// TestWebhookCalled checks that a change made through the API reaches a
// website, on storage of one server and, made at either server, on storage
// they share.
func TestWebhookCalled(t *testing.T) {
	// start starts a website, and n servers with a webhook that calls it
	start := func(t *testing.T, n int, open func() (storage.Storage, error)) (urls []string, calls <-chan webhooks.Message) {
		received := make(chan webhooks.Message, 10)
		site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			var m webhooks.Message
			if err := json.Unmarshal(body, &m); err != nil || r.Method != http.MethodPost {
				t.Errorf("%s with %s: %v", r.Method, body, err)
			}
			w.WriteHeader(http.StatusNoContent)
			received <- m
		}))
		t.Cleanup(site.Close)
		for range n {
			strg, err := open()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = strg.Close(context.Background()) })
			var hooks *webhooks.Webhooks
			urls = append(urls, subtreeTestServer(t, strg, func(c *HandlerConfig) {
				hooks = newWebhooks(t, c.Chambers, site.URL, "/prod/")
				c.Webhooks = hooks
			}))
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				hooks.Run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-stopped
			})
		}
		return urls, received
	}
	check := func(t *testing.T, url, chamber string, calls <-chan webhooks.Message) {
		t.Helper()
		putChamber(t, url, chamber, `{"rules":{}}`)
		select {
		case m := <-calls:
			if m.Type != webhooks.ChambersChanged || !slices.Equal(m.Data.Paths, []string{"/" + chamber + "/"}) {
				t.Errorf("the website was sent %+v, want a change of %s", m, chamber)
			}
		case <-time.After(time.Minute):
			t.Fatalf("the website was not called for %s", chamber)
		}
	}

	// each mostly waits for its notes to settle
	t.Run("bigcache", func(t *testing.T) {
		t.Parallel()
		servers, calls := start(t, 1, func() (storage.Storage, error) { return newBigCache(t), nil })
		check(t, servers[0], "prod/a", calls)
	})
	t.Run("shared", func(t *testing.T) { // its own, for sharedBackends may skip it
		for name, prepare := range sharedBackends(t) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				servers, calls := start(t, 2, prepare(t))
				check(t, servers[0], "prod/a", calls)
				check(t, servers[1], "prod/b", calls)
			})
		}
	})
}
