package http

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"github.com/steviebps/realm/pkg/storage/pgtest"
)

// sharedBackends maps every locally testable backend that several servers
// can share to a function that prepares fresh, empty data for a test and
// returns a function opening one server's storage over it.
func sharedBackends(t *testing.T) map[string]func(t *testing.T) func() (storage.Storage, error) {
	out := map[string]func(t *testing.T) func() (storage.Storage, error){}
	if os.Getenv(pgtest.EnvURL) != "" {
		out["postgres"] = func(t *testing.T) func() (storage.Storage, error) {
			url := pgtest.URL(t)
			return func() (storage.Storage, error) { return storage.NewPostgresStorage(map[string]string{"url": url}) }
		}
	}
	if os.Getenv(etcdtest.EnvEndpoints) != "" {
		out["etcd"] = func(t *testing.T) func() (storage.Storage, error) {
			conf := etcdtest.Options(t)
			return func() (storage.Storage, error) { return storage.NewEtcdStorage(conf) }
		}
	}
	if len(out) == 0 {
		t.Skipf("set %s or %s to run replica tests", pgtest.EnvURL, etcdtest.EnvEndpoints)
	}
	return out
}

// forEachSharedBackend runs test for every backend several servers can
// share, with a pair of servers sharing fresh data, as replicas behind a
// load balancer would.
func forEachSharedBackend(t *testing.T, test func(t *testing.T, a, b *httptest.Server)) {
	for name, prepare := range sharedBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := newReplicas(t, 2, prepare(t))
			test(t, s[0], s[1])
		})
	}
}

// newReplicas starts n servers whose storage open opens over shared data.
func newReplicas(t *testing.T, n int, open func() (storage.Storage, error)) []*httptest.Server {
	t.Helper()
	servers := make([]*httptest.Server, n)
	for i := range servers {
		strg, err := open()
		if err != nil {
			t.Fatalf("storage: %v", err)
		}
		inh := storage.NewChambers(strg, true)
		h, err := NewHandler(context.Background(), HandlerConfig{Chambers: inh})
		if err != nil {
			t.Fatalf("handler: %v", err)
		}
		servers[i] = httptest.NewServer(h)
		t.Cleanup(func() {
			servers[i].Close()
			_ = strg.Close(context.Background())
		})
	}
	return servers
}

// catchUp returns once the server at base has heard of every change its storage
// holds. Until then, it may give positions older than the views it sends, and
// send a stream again what the client already has.
func catchUp(t *testing.T, base string) {
	t.Helper()
	// resumeFrom waits for the feed even when it cannot use the position
	visit(t, http.DefaultClient, since(base+"/v1/chambers/?subtree=true&watch=true", "none"))
}

func TestReplicasStreamEachOthersWrites(t *testing.T) {
	forEachSharedBackend(t, testReplicasStreamEachOthersWrites)
}

func testReplicasStreamEachOthersWrites(t *testing.T, a, b *httptest.Server) {
	putChamber(t, a.URL, "app", fmt.Sprintf(flagBody, "false"))
	putChamber(t, a.URL, "app/web", `{"rules":{}}`)

	// b streams the inherited view of a child; a changes its parent
	resp, err := http.Get(b.URL + "/v1/chambers/app/web?watch=true")
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()
	events := dataEvents(bufio.NewScanner(resp.Body))
	if first := waitData(t, events, 2*time.Second); !strings.Contains(first, `"value":false`) {
		t.Fatalf("initial event = %s", first)
	}

	putChamber(t, a.URL, "app", fmt.Sprintf(flagBody, "true"))
	// well within any poll interval, so the change feed pushed it
	if next := waitData(t, events, 2*time.Second); !strings.Contains(next, `"value":true`) {
		t.Fatalf("update event = %s", next)
	}
}

func TestReplicasStreamSubtrees(t *testing.T) {
	forEachSharedBackend(t, testReplicasStreamSubtrees)
}

// testReplicasStreamSubtrees verifies that a subtree stream on one replica
// hears which chambers another replica's writes change, from the change feed.
func testReplicasStreamSubtrees(t *testing.T, a, b *httptest.Server) {
	putChamber(t, a.URL, "app", fmt.Sprintf(flagBody, "false"))
	putChamber(t, a.URL, "app/web", `{"rules":{}}`)
	putChamber(t, a.URL, "app/web/eu", `{"rules":{"beta":{"type":"boolean","value":true}}}`)

	catchUp(t, b.URL)
	events := openSubtreeStream(t, b.URL+"/v1/chambers/app/?subtree=true&watch=true", "")
	want := []string{"chamber /app/={beta:false}", "chamber /app/web/={beta:false}", "chamber /app/web/eu/={beta:true}"}
	if got := untilSynced(t, events); !slices.Equal(got, want) {
		t.Fatalf("snapshot = %q, want %q", got, want)
	}

	// the chamber below that overrides the flag keeps its view
	putChamber(t, a.URL, "app", fmt.Sprintf(flagBody, "true"))
	expectEvents(t, events, "chamber /app/={beta:true}", "chamber /app/web/={beta:true}")

	putChamber(t, a.URL, "app/api", `{"rules":{}}`)
	expectEvents(t, events, "chamber /app/api/={beta:true}")

	if resp, out := do(t, http.MethodDelete, a.URL+"/v1/chambers/app/web/?recursive=true", "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d %v", resp.StatusCode, out.Errors)
	}
	expectEvents(t, events, "deleted /app/web/", "deleted /app/web/eu/")
}

// TestReplicasResumeEachOthersStreams verifies that a client whose subtree
// stream ended continues it on any replica, one that has just started
// included: it is sent what changed since the position it was last given.
func TestReplicasResumeEachOthersStreams(t *testing.T) {
	for name, prepare := range sharedBackends(t) {
		t.Run(name, func(t *testing.T) {
			open := prepare(t)
			servers := newReplicas(t, 2, open)
			a, b := servers[0].URL, servers[1].URL
			const watch = "/v1/chambers/app/?subtree=true&watch=true"
			putChamber(t, a, "app", fmt.Sprintf(flagBody, "false"))
			putChamber(t, a, "app/api", `{"rules":{}}`)
			putChamber(t, a, "app/web", `{"rules":{}}`)
			putChamber(t, a, "app/web/eu", `{"rules":{}}`)

			// resume continues on the server at base from position, checks
			// what is sent up to synced, and returns the position it gives
			resume := func(base, position string, want ...string) string {
				t.Helper()
				got, last := visit(t, http.DefaultClient, since(base+watch, position))
				if !slices.Equal(got, want) {
					t.Errorf("after %s:\n  %q\nwant\n  %q", position, got, want)
				}
				if last.data.Position == "" {
					t.Fatal("synced gives no position")
				}
				return last.data.Position
			}

			// a's client is given a position with the change it is sent
			catchUp(t, a)
			events, end := openStreamOf(t, http.DefaultClient, a+watch)
			untilSynced(t, events)
			putChamber(t, a, "app/api", `{"rules":{"limit":{"type":"number","value":1}}}`)
			_, last := eventsUntil(t, events, "position")
			end()

			// nothing changed but a chamber elsewhere
			putChamber(t, a, "other", `{"rules":{}}`)
			catchUp(t, b)
			position := resume(b, last.data.Position, "resumed 4")

			// changes made while it is away
			putChamber(t, a, "app/web", `{"rules":{"beta":{"type":"boolean","value":true}}}`)
			putChamber(t, a, "app/tmp", `{"rules":{}}`)
			for _, path := range []string{"app/tmp/", "app/api/"} {
				if resp, out := do(t, http.MethodDelete, a+"/v1/chambers/"+path, "", nil); resp.StatusCode != http.StatusNoContent {
					t.Fatalf("delete %s: %d %v", path, resp.StatusCode, out.Errors)
				}
			}
			position = resume(b, position,
				"deleted /app/api/",
				"deleted /app/tmp/",
				"chamber /app/web/={beta:true}",
				"chamber /app/web/eu/={beta:true}",
				"resumed 3",
			)

			// a server that starts afterwards answers from the database's history
			putChamber(t, a, "app/web/eu", `{"rules":{"limit":{"type":"number","value":2}}}`)
			started := newReplicas(t, 1, open)[0].URL
			position = resume(started, position, "chamber /app/web/eu/={beta:true limit:2}", "resumed 3")

			// a change of the root may change every view
			putChamber(t, a, "app", fmt.Sprintf(flagBody, "true"))
			resume(b, position,
				"chamber /app/={beta:true}",
				"chamber /app/web/={beta:true}",
				"chamber /app/web/eu/={beta:true limit:2}",
				"synced 3",
			)
		})
	}
}

// TestReplicasResumeFromReads verifies that a subtree read gives a position
// that a stream continues from, on whichever replica it opens: SDKs read the
// subtree before their first stream.
func TestReplicasResumeFromReads(t *testing.T) {
	forEachSharedBackend(t, func(t *testing.T, a, b *httptest.Server) {
		const watch = "/v1/chambers/app/?subtree=true&watch=true"
		putChamber(t, a.URL, "app/api", `{"rules":{}}`)
		putChamber(t, a.URL, "app/web", `{"rules":{}}`)
		catchUp(t, a.URL)

		resp, views, _ := getSubtree(t, a.URL+"/v1/chambers/app/?subtree=true", "")
		position := resp.Header.Get("X-Realm-Position")
		if position == "" || len(views) != 3 {
			t.Fatalf("read %d views at position %q", len(views), position)
		}
		catchUp(t, b.URL)
		putChamber(t, b.URL, "app/api", `{"rules":{"beta":{"type":"boolean","value":true}}}`)
		got, _ := visit(t, http.DefaultClient, since(b.URL+watch, position))
		if want := []string{"chamber /app/api/={beta:true}", "resumed 3"}; !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q", got, want)
		}
	})
}

func TestReplicasEnforceIfMatchTogether(t *testing.T) {
	forEachSharedBackend(t, testReplicasEnforceIfMatchTogether)
}

func testReplicasEnforceIfMatchTogether(t *testing.T, a, b *httptest.Server) {
	putChamber(t, a.URL, "app", fmt.Sprintf(flagBody, "false"))

	resp, _ := do(t, http.MethodGet, b.URL+"/v1/chambers/app?inherit=false", "", nil)
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("expected an ETag from the other replica")
	}

	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for i, srv := range []*httptest.Server{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := do(t, http.MethodPost, srv.URL+"/v1/chambers/app", fmt.Sprintf(`{"rules":{"beta":{"type":"boolean","value":true},"by":{"type":"number","value":%d}}}`, i), map[string]string{"If-Match": etag})
			statuses <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)
	got := map[int]int{}
	for s := range statuses {
		got[s]++
	}
	if got[http.StatusCreated] != 1 || got[http.StatusPreconditionFailed] != 1 {
		t.Fatalf("statuses = %v, want one 201 and one 412", got)
	}
}

func TestReplicasKeepCompleteHistory(t *testing.T) {
	forEachSharedBackend(t, testReplicasKeepCompleteHistory)
}

func testReplicasKeepCompleteHistory(t *testing.T, a, b *httptest.Server) {

	const perServer = 10
	var wg sync.WaitGroup
	for _, srv := range []*httptest.Server{a, b} {
		for i := range perServer {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, _ := do(t, http.MethodPost, srv.URL+"/v1/chambers/app", fmt.Sprintf(`{"rules":{"n":{"type":"number","value":%d}}}`, i), nil)
				if resp.StatusCode != http.StatusCreated {
					t.Errorf("POST: %d", resp.StatusCode)
				}
			}()
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, _ := do(t, http.MethodPatch, srv.URL+"/v1/catalog/tenant", fmt.Sprintf(`{"values":{"%s-%d":"label"}}`, srv.URL, i), nil)
				if resp.StatusCode != http.StatusOK {
					t.Errorf("PATCH catalog: %d", resp.StatusCode)
				}
			}()
		}
	}
	wg.Wait()

	// no revision or catalog value may be lost to a concurrent writer
	_, out := do(t, http.MethodGet, b.URL+"/v1/history/app", "", nil)
	var revs []Revision
	if err := json.Unmarshal(out.Data, &revs); err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(revs) != 2*perServer {
		t.Fatalf("history has %d revisions, want %d", len(revs), 2*perServer)
	}
	for i, r := range revs {
		if want := 2*perServer - i; r.Revision != want {
			t.Fatalf("revision %d is numbered %d, want %d", i, r.Revision, want)
		}
	}

	_, out = do(t, http.MethodGet, a.URL+"/v1/catalog/tenant", "", nil)
	var catalog struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(out.Data, &catalog); err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(catalog.Values) != 2*perServer {
		t.Fatalf("catalog has %d values, want %d", len(catalog.Values), 2*perServer)
	}
}

// TestReplicasShareTheAccessLog has two servers sharing a backend create
// keys at once: the log's version-checked head lets each entry be written
// once, so every key is in a chain that both servers check and accept.
func TestReplicasShareTheAccessLog(t *testing.T) {
	ctx := context.Background()
	for name, prepare := range sharedBackends(t) {
		t.Run(name, func(t *testing.T) {
			open := prepare(t)
			servers := make([]*auth.Authenticator, 2)
			for i := range servers {
				strg, err := open()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = strg.Close(ctx) })
				if servers[i], err = auth.New(ctx, *adminKeyAuth(t), strg); err != nil {
					t.Fatal(err)
				}
			}
			const each = 5
			tokens := make(chan string, 2*each)
			var wg sync.WaitGroup
			for _, srv := range servers {
				for i := range each {
					wg.Go(func() {
						_, token, err := srv.Keys().Create(ctx, auth.NewKeyRequest{Name: fmt.Sprint("k", i), Access: auth.AccessRead}, "admin@example.com")
						if err != nil {
							t.Error(err)
							return
						}
						tokens <- token
					})
				}
			}
			wg.Wait()
			close(tokens)
			for i, srv := range servers {
				if list, err := srv.Keys().List(ctx); err != nil || len(list) != 2*each {
					t.Errorf("server %d lists %d keys, %v; want %d", i, len(list), err, 2*each)
				}
				if p := srv.AccessLog().Problem(); p != nil {
					t.Errorf("server %d: Problem = %+v", i, p)
				}
			}
			for token := range tokens {
				for i, srv := range servers {
					if _, err := srv.Keys().Verify(ctx, token); err != nil {
						t.Errorf("server %d: %v", i, err)
					}
				}
			}
		})
	}
}
