package http

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
)

// hungStorage is storage that, once hung, answers no call of op, "Get" or
// "Put", until the caller gives up.
type hungStorage struct {
	storage.Storage
	op   string
	hung atomic.Bool
}

func (h *hungStorage) wait(ctx context.Context, op string) error {
	if op != h.op || !h.hung.Load() {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (h *hungStorage) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if err := h.wait(ctx, "Get"); err != nil {
		return nil, err
	}
	return h.Storage.Get(ctx, key)
}

func (h *hungStorage) Put(ctx context.Context, e storage.StorageEntry) error {
	if err := h.wait(ctx, "Put"); err != nil {
		return err
	}
	return h.Storage.Put(ctx, e)
}

// TestStorageTimeoutsAreUnavailable checks that a request the storage does not
// answer in time gets a 503 that says when to retry, wherever it waited.
func TestStorageTimeoutsAreUnavailable(t *testing.T) {
	const chamber = `{"rules":{}}`
	for _, tt := range []struct {
		name         string
		hangs        string
		method, path string
		token        string
	}{
		{"a read", "Get", http.MethodGet, "/v1/chambers/a/", testAdminKey},
		{"an evaluation", "Get", http.MethodPost, "/v1/evaluate/a/", testAdminKey},
		{"a write that reads", "Get", http.MethodPost, "/v1/chambers/a/", testAdminKey},
		{"a write that has begun", "Put", http.MethodPost, "/v1/chambers/a/", testAdminKey},
		{"checking a key", "Get", http.MethodGet, "/v1/chambers/a/", auth.KeyPrefix + strings.Repeat("0", 16) + "_" + strings.Repeat("0", 64)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stg := &hungStorage{Storage: newBigCache(t), op: tt.hangs}
				// the cache's cleanup goroutine must end before the bubble does
				defer stg.Close(context.Background())
				h, err := NewHandler(t.Context(), HandlerConfig{Chambers: storage.NewChambers(stg, true), Auth: adminKeyAuth(t)})
				if err != nil {
					t.Fatal(err)
				}
				stg.hung.Store(true)
				time.Sleep(time.Minute) // past what the server remembers of its keys
				req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(chamber))
				req.Header.Set("Authorization", "Bearer "+tt.token)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), storageTimeoutMessage) {
					t.Errorf("%d %v %s, want a 503 with Retry-After", rec.Code, rec.Header(), rec.Body)
				}
			})
		})
	}
}

// TestHangUpsAreNotServerErrors checks that a request that fails because its
// client left is not logged as an error of the server's, and that one that
// fails for another reason still is.
func TestHangUpsAreNotServerErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		err    error
		status int
		level  string
	}{
		{"the read it canceled", fmt.Errorf("get: %w", context.Canceled), statusClientLeft, "debug"},
		{"storage that failed", errors.New("disk full"), http.StatusInternalServerError, "error"},
		{"storage that hung", context.DeadlineExceeded, http.StatusServiceUnavailable, "error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs lockedBuffer
			h := withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				respondErr(r.Context(), w, tt.err)
			}), logging.New(&logs), time.Second)
			ctx, leave := context.WithCancel(t.Context())
			leave()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/chambers/a/", nil))
			lines := logs.lines(t)
			for _, line := range lines {
				if line["level"] != tt.level || line["status"] != float64(tt.status) || line["error"] != tt.err.Error() {
					t.Errorf("logged %v, want level %s and status %d", line, tt.level, tt.status)
				}
			}
			if len(lines) == 0 {
				t.Error("logged nothing")
			}
		})
	}
}

// TestHangUpDuringASubtreeRead checks the same of a request whose response had
// begun when its client left.
func TestHangUpDuringASubtreeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stg := &heldStorage{Storage: newBigCache(t), key: "/a/b/"}
		// the cache's cleanup goroutine must end before the bubble does
		defer stg.Close(context.Background())
		storeChambers(t, stg, map[string]string{"/a/": `{"rules":{}}`, "/a/b/": `{"rules":{}}`})
		var logs lockedBuffer
		h, err := NewHandler(logging.New(&logs).WithContext(t.Context()), HandlerConfig{Chambers: storage.NewChambers(stg, true)})
		if err != nil {
			t.Fatal(err)
		}
		stg.armed.Store(true)
		ctx, leave := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/chambers/a/?subtree=true", nil))
		}()
		synctest.Wait()
		leave()
		<-done
		var noted bool
		for _, line := range logs.lines(t) {
			if line["level"] == "error" {
				t.Errorf("logged %v", line)
			}
			reason, _ := line["error"].(string)
			noted = noted || strings.Contains(reason, "the subtree read failed")
		}
		if !noted {
			t.Error("the access log does not say why the read failed")
		}
	})
}

// TestReadinessNeedsStorage checks that a server whose storage fails, or takes
// longer than readyTimeout, is not ready, and is ready again once it answers.
func TestReadinessNeedsStorage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := newBigCache(t)
		// the cache's cleanup goroutine must end before the bubble does
		defer raw.Close(context.Background())
		failing := &countingStorage{Storage: raw}
		stg := &hungStorage{Storage: failing, op: "Get"}
		h, err := NewHandler(t.Context(), HandlerConfig{Chambers: storage.NewChambers(stg, true)})
		if err != nil {
			t.Fatal(err)
		}
		probe := func(state string, want int, took time.Duration) {
			t.Helper()
			time.Sleep(readyCacheFor)
			start := time.Now()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if elapsed := time.Since(start); rec.Code != want || elapsed != took {
				t.Errorf("storage %s: ready = %d after %v, want %d after %v", state, rec.Code, elapsed, want, took)
			}
		}
		failing.fail.Store(true)
		probe("fails", http.StatusServiceUnavailable, 0)
		failing.fail.Store(false)
		stg.hung.Store(true)
		probe("hangs", http.StatusServiceUnavailable, readyTimeout)
		stg.hung.Store(false)
		probe("answers", http.StatusOK, 0)
	})
}

// TestWriteFailsBeforeItsHistory checks what a write leaves that fails, on
// storage without transactions, between its chamber and its history entry: the
// chamber changed, an error, and a history that the next write continues.
func TestWriteFailsBeforeItsHistory(t *testing.T) {
	stg := &refusing{newBigCache(t), revisionKey("/app/", 2)}
	srv := newInheritableTestServerOn(t, stg)
	url := srv.URL + "/v1/chambers/app/"
	recorded := func() (revisions []int) {
		for _, rev := range history(t, http.DefaultClient, srv.URL+"/v1/history/app/", "") {
			revisions = append(revisions, rev.Revision)
		}
		return revisions
	}
	putChamber(t, srv.URL, "app", fmt.Sprintf(flagBody, "false"))

	if resp, _ := do(t, http.MethodPost, url, fmt.Sprintf(flagBody, "true"), nil); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("a write whose history fails = %d, want 500", resp.StatusCode)
	}
	if _, out := do(t, http.MethodGet, url, "", nil); !strings.Contains(string(out.Data), "true") {
		t.Errorf("the chamber is %s, want the change that landed", out.Data)
	}
	if got := recorded(); !slices.Equal(got, []int{1}) {
		t.Errorf("revisions after the failed write = %v, want only 1", got)
	}
	stg.key = ""
	putChamber(t, srv.URL, "app", fmt.Sprintf(flagBody, "true"))
	if got := recorded(); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("revisions after writing it again = %v, want 2 and 1", got)
	}
}
