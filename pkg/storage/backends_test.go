package storage

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"github.com/steviebps/realm/pkg/storage/pgtest"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// backends returns a fresh instance of every locally testable backend.
func backends(t *testing.T) map[string]Storage {
	t.Helper()
	out := map[string]Storage{}
	confs := map[string]map[string]string{
		"file":     {"path": t.TempDir()},
		"boltdb":   {"path": t.TempDir()},
		"bigcache": {},
	}
	if os.Getenv(pgtest.EnvURL) != "" {
		confs["postgres"] = map[string]string{"url": pgtest.URL(t)}
	}
	if os.Getenv(etcdtest.EnvEndpoints) != "" {
		confs["etcd"] = etcdtest.Options(t)
	}
	for name, conf := range confs {
		if err := checkOptions(name, conf); err != nil {
			t.Fatal(err)
		}
		s, err := StorageOptions[name](conf)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		out[name] = s
	}
	for _, name := range []string{"gcs", "s3"} {
		if s := openTestBucket(t, name); s != nil {
			out[name] = s
		}
	}
	return out
}

// testBigCache returns an in-memory store, for tests that need any one
// backend.
func testBigCache(t testing.TB) Storage {
	t.Helper()
	s, err := NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatalf("bigcache: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// TestCancelledCallsFail checks that the local backends, which no client
// library cancels for them, fail a call whose context is done and change
// nothing.
func TestCancelledCallsFail(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	all := backends(t)
	for _, name := range []string{"file", "boltdb", "bigcache"} {
		s := all[name]
		t.Run(name, func(t *testing.T) {
			mustPut(t, s, "/kept/", `1`)
			for call, do := range map[string]func() error{
				"Get":    func() error { _, err := s.Get(done, "/kept/"); return err },
				"List":   func() error { _, err := s.List(done, "/"); return err },
				"Put":    func() error { return s.Put(done, StorageEntry{Key: "/kept/", Value: []byte(`2`)}) },
				"Delete": func() error { return s.Delete(done, "/kept/") },
			} {
				if err := do(); !errors.Is(err, context.Canceled) {
					t.Errorf("%s = %v, want context.Canceled", call, err)
				}
			}
			if got := valueOf(t, s, "/kept/"); got != `1` {
				t.Errorf("the entry is now %s, want it unchanged", got)
			}
		})
	}
}

// TestMissingEntryIsNotFound checks that every backend answers a read or a
// delete of an entry that does not exist with a NotFoundError, and does not
// mark its span failed.
func TestMissingEntryIsNotFound(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) }) // or it would record later tests' spans too
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			spans.Reset()
			if _, err := s.Get(t.Context(), "/missing/"); !isNotFoundErr(err) {
				t.Errorf("Get = %v, want a NotFoundError", err)
			}
			if err := s.Delete(t.Context(), "/missing/"); !isNotFoundErr(err) {
				t.Errorf("Delete = %v, want a NotFoundError", err)
			}
			var got []codes.Code
			for _, span := range spans.Ended() {
				// a client library's own do not count: Google's marks them failed
				if span.InstrumentationScope().Name == "github.com/steviebps/realm" {
					got = append(got, span.Status().Code)
				}
			}
			if want := []codes.Code{codes.Unset, codes.Unset}; !slices.Equal(got, want) {
				t.Errorf("the spans of Get and Delete are %v, want %v", got, want)
			}
		})
	}
}

func TestDeleteRemovesEntry(t *testing.T) {
	ctx := context.Background()
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			mustPut(t, s, "/a/b/", `{}`)
			mustPut(t, s, "/a/", `{}`)
			if err := s.Delete(ctx, "/a/b/"); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if _, err := s.Get(ctx, "/a/b/"); !isNotFoundErr(err) {
				t.Errorf("Get after Delete: expected NotFoundError, got %v", err)
			}
			if got := valueOf(t, s, "/a/"); got != `{}` {
				t.Errorf("the parent's entry = %s after deleting its child", got)
			}
		})
	}
}

func TestListImmediateChildren(t *testing.T) {
	ctx := context.Background()
	// every backend lists the entry at the prefix as "." and each child as
	// "name/", sorted
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			// /y/ holds no chamber of its own, only one below it
			for _, key := range []string{"/", "/a/", "/a/b/", "/a/b/c/", "/a/d/", "/x/", "/y/z/"} {
				if err := s.Put(ctx, StorageEntry{Key: key, Value: []byte(`{}`)}); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			for _, tt := range []struct {
				prefix string
				want   []string
			}{
				{"/", []string{".", "a/", "x/", "y/"}},
				{"/a/", []string{".", "b/", "d/"}},
				{"/a/b/", []string{".", "c/"}},
				{"/y/", []string{"z/"}},
				{"/a/b/c/", []string{"."}},
			} {
				got, err := s.List(ctx, tt.prefix)
				if err != nil {
					t.Fatalf("List(%s): %v", tt.prefix, err)
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("List(%s) = %v, want %v", tt.prefix, got, tt.want)
				}
			}
		})
	}
}

// TestPutStoresValueVerbatim checks that every backend returns exactly the
// bytes it was given, which ETags (hashes of the stored bytes) rely on.
func TestPutStoresValueVerbatim(t *testing.T) {
	ctx := context.Background()
	values := []string{
		`{"rules":{}}`,
		`{"rules":{"a":{"type":"string","value":"<b>&</b>"}}}`,
		"{\n  \"pretty\": true\n}",
	}
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			for _, v := range values {
				if err := s.Put(ctx, StorageEntry{Key: "/verbatim/", Value: []byte(v)}); err != nil {
					t.Fatalf("put: %v", err)
				}
				e, err := s.Get(ctx, "/verbatim/")
				if err != nil {
					t.Fatalf("get: %v", err)
				}
				if string(e.Value) != v {
					t.Errorf("Get returned %q, want %q", e.Value, v)
				}
			}
		})
	}
}
