package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"iter"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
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
		// spaces are part of keys
		{"realm ", "/ app/", "realm / app/_entry", "realm / app/"},
		{"", "/_realm/history/%2Fapp%2F/3/", "_realm/history/%2Fapp%2F/3/_entry", "_realm/history/%2Fapp%2F/3/"},
	}
	for _, test := range tests {
		t.Run(test.prefix+test.logical, func(t *testing.T) {
			l := newBucketLayout(test.prefix)
			if got := l.objectKey(test.logical); got != test.wantKey {
				t.Errorf("objectKey(%q) = %q, want %q", test.logical, got, test.wantKey)
			}
			listing := l.listing(test.logical)
			if listing.Prefix != test.wantList {
				t.Errorf("listing(%q).Prefix = %q, want %q", test.logical, listing.Prefix, test.wantList)
			}
			// a listing reports the chamber's own entry, a child, and nothing else
			listing.addObject(test.wantKey)
			listing.addObject(test.wantList + "other_entry")
			listing.addPrefix(test.wantList + "child/")
			if got, want := listing.result(), []string{".", "child/"}; !slices.Equal(got, want) {
				t.Errorf("listing(%q).result() = %v, want %v", test.logical, got, want)
			}
		})
	}
}

// bucketTestOptions returns the options of the bucket-backed store name
// ("gcs" or "s3") for a test, under a fresh key prefix, or nil when the
// environment names no bucket to test it against:
//
//	gcs  REALM_GCS_TEST_BUCKET, with the standard Google credentials, or
//	     STORAGE_EMULATOR_HOST for an emulator (see TestGCSStorageIntegration)
//	s3   REALM_S3_TEST_ENDPOINT and REALM_S3_TEST_BUCKET, with the standard
//	     AWS credentials (see TestS3StorageIntegration)
func bucketTestOptions(t testing.TB, name string) map[string]string {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	prefix := "realm-test-" + hex.EncodeToString(b)
	switch name {
	case "gcs":
		if bucket := os.Getenv("REALM_GCS_TEST_BUCKET"); bucket != "" {
			return map[string]string{"bucket": bucket, "prefix": prefix}
		}
	case "s3":
		endpoint, bucket := os.Getenv("REALM_S3_TEST_ENDPOINT"), os.Getenv("REALM_S3_TEST_BUCKET")
		if endpoint != "" && bucket != "" {
			return map[string]string{"bucket": bucket, "endpoint": endpoint, "force_path_style": "true", "prefix": prefix}
		}
	}
	return nil
}

// openTestBucket opens the bucket-backed store name ("gcs" or "s3") under a
// fresh key prefix, clearing it after the test, or returns nil when the
// environment names no bucket to test it against (see bucketTestOptions).
func openTestBucket(t testing.TB, name string) Storage {
	t.Helper()
	conf := bucketTestOptions(t, name)
	if conf == nil {
		return nil
	}
	return openBucket(t, name, conf)
}

// openBucket opens the bucket-backed store name with conf, clearing it after
// the test.
func openBucket(t testing.TB, name string, conf map[string]string) Storage {
	t.Helper()
	s, err := StorageOptions[name](conf)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() {
		// a shared bucket keeps what a test leaves
		clearStorage(t, s, "/")
		_ = s.Close(context.Background())
	})
	return s
}

// memBucket is an in-memory bucket in the object layout GCS and S3 share,
// listed as they list one, so its scan is the one they run. Each call (a
// Get, a List, a page of a scan's listing) counts in calls, after delay.
type memBucket struct {
	bucketLayout
	delay      time.Duration
	listsStart bool
	calls      atomic.Int64

	mu      sync.Mutex
	objects map[string][]byte
}

var _ Scanner = (*memBucket)(nil)

func newMemBucket(prefix string) *memBucket {
	return &memBucket{bucketLayout: newBucketLayout(prefix), objects: map[string][]byte{}}
}

func (b *memBucket) call() {
	b.calls.Add(1)
	time.Sleep(b.delay)
}

// keys returns the bucket's object keys, sorted.
func (b *memBucket) keys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.objects))
}

func (b *memBucket) Get(_ context.Context, p string) (*StorageEntry, error) {
	if err := ValidatePath(p); err != nil {
		return nil, err
	}
	b.call()
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.objects[b.objectKey(p)]
	if !ok {
		return nil, &NotFoundError{p}
	}
	return &StorageEntry{Key: p, Value: bytes.Clone(v)}, nil
}

func (b *memBucket) Put(_ context.Context, e StorageEntry) error {
	if err := ValidatePath(e.Key); err != nil {
		return err
	}
	b.call()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[b.objectKey(e.Key)] = bytes.Clone(e.Value)
	return nil
}

func (b *memBucket) Delete(_ context.Context, p string) error {
	if err := ValidatePath(p); err != nil {
		return err
	}
	b.call()
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.objects[b.objectKey(p)]; !ok {
		return &NotFoundError{p}
	}
	delete(b.objects, b.objectKey(p))
	return nil
}

// List lists the objects one level below prefix, with the delimiter "/".
func (b *memBucket) List(_ context.Context, prefix string) ([]string, error) {
	if err := ValidatePath(prefix); err != nil {
		return nil, err
	}
	b.call()
	listing := b.listing(prefix)
	for _, key := range b.keys() {
		rest, ok := strings.CutPrefix(key, listing.Prefix)
		if !ok {
			continue
		}
		if dir, _, nested := strings.Cut(rest, "/"); !nested {
			listing.addObject(key)
		} else if p := listing.Prefix + dir + "/"; !slices.Contains(listing.names, dir+"/") {
			listing.addPrefix(p)
		}
	}
	return listing.result(), nil
}

// list lists the keys under prefix after start, a page of 1,000 a call, as
// S3Storage lists them (see bucketLister), or from start when listsStart,
// as GCSStorage does.
func (b *memBucket) list(_ context.Context, prefix, start string, add func(string) bool) error {
	b.call()
	n := 0
	for _, key := range b.keys() {
		if key < start || key == start && !b.listsStart || !strings.HasPrefix(key, prefix) {
			continue
		}
		if n > 0 && n%1000 == 0 {
			b.call()
		}
		n++
		if !add(key) {
			break
		}
	}
	return nil
}

func (b *memBucket) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	return b.scan(ctx, otel.Tracer("memBucket"), "memBucket Scan", prefix, b.list, b.Get)
}

func (b *memBucket) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return scanKeysOf(b.scan(ctx, otel.Tracer("memBucket"), "memBucket ScanKeys", prefix, b.list, nil))
}

func (b *memBucket) Close(context.Context) error { return nil }

// TestBucketScanListsEntriesAlone checks what a bucket's scan leaves out:
// objects that are not entries Get reads, objects outside the store's
// prefix, and, at "/", realm's reserved paths, which it never lists.
func TestBucketScanListsEntriesAlone(t *testing.T) {
	for _, listsStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("listsStart=%t", listsStart), func(t *testing.T) {
			ctx := context.Background()
			b := newMemBucket("realm")
			b.listsStart = listsStart
			for _, p := range []string{"/", "/a/", "/a/b/", "/_realm/history/x/", "/z/"} {
				mustPut(t, b, p, `{}`)
			}
			// objects at the ranges' starts ("realm/", "realm/_realm0") too,
			// which only listsStart lists
			strays := []string{"realm/", "realm/_realm0", "realm/a/", "realm/a/notes.txt", "realm/a/b_entry", "realm/c/_entry/x", "realm/c//d/_entry", "realm/c..d/_entry", "realm0/_entry", "other/_entry"}
			for _, key := range strays {
				b.objects[key] = []byte(`{}`)
			}
			want := []string{"/", "/a/", "/a/b/", "/z/"}
			if got := collectScan(t, b.ScanKeys(ctx, "/")); !slices.Equal(got, want) {
				t.Errorf("ScanKeys(/) = %v, want %v", got, want)
			}
			if got := keysOf(collectScan(t, b.Scan(ctx, "/"))); !slices.Equal(got, want) {
				t.Errorf("Scan(/) = %v, want %v", got, want)
			}
			if got, want := collectScan(t, b.ScanKeys(ctx, "/a/")), []string{"/a/", "/a/b/"}; !slices.Equal(got, want) {
				t.Errorf("ScanKeys(/a/) = %v, want %v", got, want)
			}

			// the keys the scan reads on through, rather than stopping at
			var listed []string
			record := func(ctx context.Context, prefix, start string, add func(string) bool) error {
				return b.list(ctx, prefix, start, func(key string) bool {
					if !add(key) {
						return false
					}
					listed = append(listed, key)
					return true
				})
			}
			if _, err := b.listKeys(ctx, "/", record); err != nil {
				t.Fatal(err)
			}
			for _, key := range listed {
				if strings.HasPrefix(key, "realm/_realm/") {
					t.Errorf("a scan of / listed %s, under realm's reserved paths", key)
				}
			}
		})
	}
}

// clearStorage deletes every entry at and below the logical path p, so a
// test leaves nothing behind in a shared bucket. It reports what it could not
// delete.
func clearStorage(t testing.TB, s Storage, p string) {
	t.Helper()
	ctx := context.Background()
	names, err := s.List(ctx, p)
	if err != nil {
		t.Errorf("clearing %s: %v", p, err)
		return
	}
	for _, name := range names {
		if name != "." {
			clearStorage(t, s, p+name)
		} else if err := s.Delete(ctx, p); err != nil {
			t.Errorf("clearing %s: %v", p, err)
		}
	}
}

// testBucketStorage checks what the bucket-backed stores (GCS, S3) add to
// the contract every backend meets (backends_test.go): stores under sibling
// prefixes of one bucket see none of each other's entries, and realm's
// reserved keys list like any other. It is skipped unless the environment
// names a bucket (bucketTestOptions).
func testBucketStorage(t *testing.T, name string) {
	t.Helper()
	conf := bucketTestOptions(t, name)
	if conf == nil {
		t.Skipf("no %s bucket to test against", name)
	}
	ctx := context.Background()
	open := func(prefix string) Storage {
		t.Helper()
		c := maps.Clone(conf)
		c["prefix"] = prefix
		return openBucket(t, name, c)
	}
	strg, other := open(conf["prefix"]+"/a"), open(conf["prefix"]+"/b")

	for _, p := range []string{"/", "/app/", "/_realm/history/%2Fapp%2F/1/"} {
		mustPut(t, strg, p, `{"rules":{}}`)
	}
	lists := []struct {
		prefix string
		want   []string
	}{
		{"/", []string{".", "_realm/", "app/"}},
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
	if got := valueOf(t, strg, "/_realm/history/%2Fapp%2F/1/"); got != `{"rules":{}}` {
		t.Errorf("Get of a reserved key = %s", got)
	}

	// the store under the sibling prefix sees none of it
	if _, err := other.Get(ctx, "/app/"); !isNotFoundErr(err) {
		t.Errorf("Get under another prefix: expected NotFoundError, got %v", err)
	}
	if names, err := other.List(ctx, "/"); err != nil || len(names) != 0 {
		t.Errorf("List(/) under another prefix = %v, %v; want none", names, err)
	}
}
