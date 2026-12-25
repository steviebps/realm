package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
)

// newWebhooks returns webhooks over chambers: one, "site", which calls url
// when a value at or below path may have changed.
func newWebhooks(t *testing.T, chambers *storage.Chambers, url, path string) *webhooks.Webhooks {
	t.Helper()
	t.Setenv("SITE_WEBHOOK_SECRET", webhooks.NewSecret())
	hooks, err := webhooks.New(chambers, []webhooks.Config{{Name: "site", URL: url, Paths: []string{path}, Secret: "${SITE_WEBHOOK_SECRET}"}})
	if err != nil {
		t.Fatal(err)
	}
	return hooks
}

// journal is storage that records its reads and changes, in order.
type journal struct {
	storage.Storage
	ops []string
}

func (j *journal) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	j.ops = append(j.ops, "get "+key)
	return j.Storage.Get(ctx, key)
}

func (j *journal) Put(ctx context.Context, e storage.StorageEntry) error {
	j.ops = append(j.ops, "put "+e.Key)
	return j.Storage.Put(ctx, e)
}

func (j *journal) Delete(ctx context.Context, key string) error {
	j.ops = append(j.ops, "delete "+key)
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
	w := newChamberWriter(chambers, newWebhooks(t, chambers, "https://www.example.com/", "/prod/a/"), func(keys ...string) { announced = append(announced, keys...) })
	noteOf := func(path string) string {
		return "/_realm/webhooks/notes/site/" + strings.ReplaceAll(path, "/", "%2F") + "/"
	}
	for _, tt := range []struct {
		name string
		req  writeRequest
		// note is the path of the note left, "" for none
		note string
		// change is the chamber's first change
		change string
	}{
		{"a PUT above", writeRequest{Path: "/prod/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/a/", "put /prod/"},
		{"a PUT", writeRequest{Path: "/prod/a/x/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/a/x/", "put /prod/a/x/"},
		{"a PATCH", writeRequest{Path: "/prod/a/x/", Operation: PatchOperation, Body: mustChamber(t, `{"rules":{}}`)}, "/prod/a/x/", "put /prod/a/x/"},
		{"a PUT beside", writeRequest{Path: "/prod/b/", Operation: PutOperation, Body: mustChamber(t, `{"rules":{}}`)}, "", "put /prod/b/"},
		{"a recursive DELETE", writeRequest{Path: "/prod/a/", Operation: DeleteOperation, Recursive: true}, "/prod/a/", "delete /prod/a/x/"},
		{"a DELETE", writeRequest{Path: "/prod/", Operation: DeleteOperation}, "/prod/a/", "delete /prod/"},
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

// TestWebhookCalled checks that a change made through the API reaches a
// website, on storage of one server and, made at either server, on storage
// they share.
func TestWebhookCalled(t *testing.T) {
	calls := make(chan webhooks.Message, 10)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m webhooks.Message
		if err := json.Unmarshal(body, &m); err != nil || r.Method != http.MethodPost {
			t.Errorf("%s with %s: %v", r.Method, body, err)
		}
		w.WriteHeader(http.StatusNoContent)
		calls <- m
	}))
	t.Cleanup(site.Close)
	start := func(t *testing.T, strg storage.Storage) *httptest.Server {
		chambers := storage.NewChambers(strg, true)
		hooks := newWebhooks(t, chambers, site.URL, "/prod/")
		ctx, cancel := context.WithCancel(context.Background())
		h, err := NewHandler(ctx, HandlerConfig{Chambers: chambers, Webhooks: hooks})
		if err != nil {
			t.Fatal(err)
		}
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			hooks.Run(ctx)
		}()
		srv := httptest.NewServer(h)
		t.Cleanup(func() {
			srv.Close()
			cancel()
			<-stopped
		})
		return srv
	}
	check := func(t *testing.T, srv *httptest.Server, chamber string) {
		t.Helper()
		putChamber(t, srv.URL, chamber, `{"rules":{}}`)
		select {
		case m := <-calls:
			if m.Type != webhooks.ChambersChanged || !slices.Equal(m.Data.Paths, []string{"/" + chamber + "/"}) {
				t.Errorf("the website was sent %+v, want a change of %s", m, chamber)
			}
		case <-time.After(time.Minute):
			t.Fatalf("the website was not called for %s", chamber)
		}
	}

	t.Run("bigcache", func(t *testing.T) {
		check(t, start(t, newBigCache(t)), "prod/a")
	})
	t.Run("shared", func(t *testing.T) {
		for name, prepare := range sharedBackends(t) {
			t.Run(name, func(t *testing.T) {
				open := prepare(t)
				var servers []*httptest.Server
				for range 2 {
					strg, err := open()
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = strg.Close(context.Background()) })
					servers = append(servers, start(t, strg))
				}
				check(t, servers[0], "prod/a")
				check(t, servers[1], "prod/b")
			})
		}
	})
}
