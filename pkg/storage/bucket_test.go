package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestBucketLayout(t *testing.T) {
	tests := []struct {
		prefix, logical, wantKey, wantList string
	}{
		{"", "/", "_entry", ""},
		{"", "/app/", "app/_entry", "app/"},
		{"", "/app/prod/", "app/prod/_entry", "app/prod/"},
		{"realm", "/", "realm/_entry", "realm/"},
		{"realm", "/app/prod/", "realm/app/prod/_entry", "realm/app/prod/"},
		{"/realm/", "/app/", "realm/app/_entry", "realm/app/"},
		{"a/b", "/app/", "a/b/app/_entry", "a/b/app/"},
		{"", "/_realm/history/%2Fapp%2F/3/", "_realm/history/%2Fapp%2F/3/_entry", "_realm/history/%2Fapp%2F/3/"},
	}
	for _, test := range tests {
		t.Run(test.prefix+test.logical, func(t *testing.T) {
			l := newBucketLayout(test.prefix)
			if got := l.objectKey(test.logical); got != test.wantKey {
				t.Errorf("objectKey(%q) = %q, want %q", test.logical, got, test.wantKey)
			}
			list := l.listPrefix(test.logical)
			if list != test.wantList {
				t.Errorf("listPrefix(%q) = %q, want %q", test.logical, list, test.wantList)
			}
			// a listing finds a chamber's entry directly under its list prefix
			if got := entryIn(list); got != test.wantKey {
				t.Errorf("entryIn(%q) = %q, want the entry's key %q", list, got, test.wantKey)
			}
		})
	}
}

// testBucketStorage runs the contract the bucket-backed stores (GCS, S3) share
// against a real bucket. open creates a store under a key prefix; each run
// uses fresh prefixes and deletes what it wrote.
func testBucketStorage(t *testing.T, open func(prefix string) (Storage, error)) {
	t.Helper()
	ctx := context.Background()
	run := fmt.Sprintf("test-%d", time.Now().UnixNano())

	strg, err := open(run + "/a")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = strg.Close(context.Background()) })
	// another realm in the same bucket, under a sibling prefix
	other, err := open(run + "/b")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = other.Close(context.Background()) })

	var nf *NotFoundError
	if _, err := strg.Get(ctx, "/app/"); !errors.As(err, &nf) {
		t.Fatalf("Get missing: expected NotFoundError, got %v", err)
	}
	if err := strg.Delete(ctx, "/app/"); !errors.As(err, &nf) {
		t.Fatalf("Delete missing: expected NotFoundError, got %v", err)
	}

	paths := []string{"/", "/app/", "/app/prod/", "/app/staging/", "/_realm/history/%2Fapp%2F/1/"}
	for _, p := range paths {
		if err := strg.Put(ctx, StorageEntry{Key: p, Value: []byte(`{"rules":{}}`)}); err != nil {
			t.Fatalf("Put %s: %v", p, err)
		}
		t.Cleanup(func() { _ = strg.Delete(context.Background(), p) })
	}
	got, err := strg.Get(ctx, "/app/prod/")
	if err != nil || string(got.Value) != `{"rules":{}}` {
		t.Fatalf("Get: %v %+v", err, got)
	}
	// a Put replaces the entry
	if err := strg.Put(ctx, StorageEntry{Key: "/app/prod/", Value: []byte(`{"rules":{"a":null}}`)}); err != nil {
		t.Fatalf("Put again: %v", err)
	}
	if got, err := strg.Get(ctx, "/app/prod/"); err != nil || string(got.Value) != `{"rules":{"a":null}}` {
		t.Fatalf("Get after Put again: %v %+v", err, got)
	}

	lists := []struct {
		prefix string
		want   []string
	}{
		{"/", []string{".", "_realm/", "app/"}},
		{"/app/", []string{".", "prod/", "staging/"}},
		{"/app/prod/", []string{"."}},
		{"/_realm/history/", []string{"%2Fapp%2F/"}},
		{"/missing/", []string{}},
	}
	for _, l := range lists {
		names, err := strg.List(ctx, l.prefix)
		if err != nil {
			t.Fatalf("List(%s): %v", l.prefix, err)
		}
		if !slices.Equal(names, l.want) {
			t.Errorf("List(%s) = %v, want %v", l.prefix, names, l.want)
		}
	}

	// the other prefix sees none of it
	if _, err := other.Get(ctx, "/app/"); !errors.As(err, &nf) {
		t.Errorf("Get under another prefix: expected NotFoundError, got %v", err)
	}
	if names, err := other.List(ctx, "/"); err != nil || len(names) != 0 {
		t.Errorf("List(/) under another prefix = %v, %v; want none", names, err)
	}

	if err := strg.Delete(ctx, "/app/staging/"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := strg.Get(ctx, "/app/staging/"); !errors.As(err, &nf) {
		t.Fatalf("Get after delete: expected NotFoundError, got %v", err)
	}
	if names, err := strg.List(ctx, "/app/"); err != nil || !slices.Equal(names, []string{".", "prod/"}) {
		t.Errorf("List(/app/) after delete = %v, %v; want [. prod/]", names, err)
	}

	if err := strg.Put(ctx, StorageEntry{Key: "/../x/"}); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Put of a path with \"..\": expected ErrInvalidPath, got %v", err)
	}
}
