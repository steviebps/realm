package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/auth"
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
