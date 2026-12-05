package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"testing"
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
func bucketTestOptions(t *testing.T, name string) map[string]string {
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

// clearStorage deletes every entry at and below the logical path p, so a
// test leaves nothing behind in a shared bucket. It reports what it could not
// delete.
func clearStorage(t *testing.T, s Storage, p string) {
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
		c := map[string]string{}
		for k, v := range conf {
			c[k] = v
		}
		c["prefix"] = prefix
		s, err := StorageOptions[name](c)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		t.Cleanup(func() {
			clearStorage(t, s, "/")
			_ = s.Close(context.Background())
		})
		return s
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
