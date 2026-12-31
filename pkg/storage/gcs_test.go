package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	gcs "cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// TestGCSErrorMapsNotFound checks that a missing object is reported as a
// NotFoundError however the client returns it: bare from the XML API, or
// wrapped, as the JSON API returns it.
func TestGCSErrorMapsNotFound(t *testing.T) {
	other := errors.New("permission denied")
	tests := []struct {
		name     string
		err      error
		notFound bool
	}{
		{"bare", gcs.ErrObjectNotExist, true},
		{"wrapped", fmt.Errorf("%w: %w", gcs.ErrObjectNotExist, &googleapi.Error{Code: 404}), true},
		{"another error", other, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := gcsError("/a/", tt.err)
			if isNotFound(err) != tt.notFound {
				t.Errorf("gcsError(%v) = %v, want NotFoundError: %v", tt.err, err, tt.notFound)
			}
			if !tt.notFound && !errors.Is(err, tt.err) {
				t.Errorf("gcsError(%v) = %v, want the error passed on", tt.err, err)
			}
		})
	}
}

// TestGCSStorageIntegration runs against a real Google Cloud Storage bucket or
// an emulator. It is skipped unless REALM_GCS_TEST_BUCKET is set; credentials
// come from the standard Google chain, or none with STORAGE_EMULATOR_HOST.
// The variable also adds gcs to the contract tests every backend runs
// (backends), so run the whole package, e.g. against fake-gcs-server:
//
//	mkdir -p /tmp/gcs/realm-test
//	fake-gcs-server -scheme http -public-host localhost -data /tmp/gcs
//	STORAGE_EMULATOR_HOST=localhost:4443 REALM_GCS_TEST_BUCKET=realm-test go test ./pkg/storage
//
// Each test writes under a fresh prefix and deletes what it wrote.
func TestGCSStorageIntegration(t *testing.T) {
	testBucketStorage(t, "gcs")
}

// TestGCSRetries checks that every operation outlasts a request that fails in
// passing, and that a write sends its whole value again.
func TestGCSRetries(t *testing.T) {
	value := []byte(`{"big":"` + strings.Repeat("x", 300<<10) + `"}`)
	for name, op := range map[string]func(context.Context, *GCSStorage) error{
		"Put": func(ctx context.Context, s *GCSStorage) error {
			return s.Put(ctx, StorageEntry{Key: "/a/", Value: value})
		},
		"Delete": func(ctx context.Context, s *GCSStorage) error { return s.Delete(ctx, "/a/") },
		"Get":    func(ctx context.Context, s *GCSStorage) error { _, err := s.Get(ctx, "/a/"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var requests int
				srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body) // a body cut short fails the check below
					if requests++; requests == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if r.Method == http.MethodPost && !bytes.Contains(body, value) {
						t.Errorf("sent %d bytes, without the value", len(body))
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{}`)
				}))
				client, err := gcs.NewClient(t.Context(), option.WithHTTPClient(srv.Client()), option.WithEndpoint("http://gcs.test/storage/v1/"))
				if err != nil {
					t.Fatal(err)
				}
				if err := op(t.Context(), newGCSStorage(client, map[string]string{"bucket": "b"})); err != nil || requests != 2 {
					t.Errorf("= %v after %d requests, want no error after 2", err, requests)
				}
			})
		})
	}
}

func TestNewGCSStorageRequiresBucket(t *testing.T) {
	if _, err := NewGCSStorage(map[string]string{"prefix": "realm"}); err == nil {
		t.Fatal("NewGCSStorage without a bucket: expected an error")
	}
}
