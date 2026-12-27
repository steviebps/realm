// Package buckettest provides throwaway key prefixes in test buckets, and
// clears them.
package buckettest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
)

// Options returns the options of the bucket-backed store name ("gcs" or
// "s3") for a test, under a fresh key prefix, or nil when the environment
// names no bucket to test it against:
//
//	gcs  REALM_GCS_TEST_BUCKET, with the standard Google credentials, or
//	     STORAGE_EMULATOR_HOST for an emulator (see TestGCSStorageIntegration)
//	s3   REALM_S3_TEST_ENDPOINT and REALM_S3_TEST_BUCKET, with the standard
//	     AWS credentials (see TestS3StorageIntegration)
//
// The caller clears what it stores (see Clear): a shared bucket keeps what a
// test leaves.
func Options(t testing.TB, name string) map[string]string {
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

// Store is the part of a storage.Storage that Clear uses.
type Store interface {
	// List is storage.Storage's List.
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete is storage.Storage's Delete.
	Delete(ctx context.Context, key string) error
}

// Clear deletes every entry at and below the logical path p, so a test leaves
// nothing behind in a shared bucket. It reports what it could not delete.
func Clear(t testing.TB, s Store, p string) {
	t.Helper()
	ctx := context.Background()
	names, err := s.List(ctx, p)
	if err != nil {
		t.Errorf("clearing %s: %v", p, err)
		return
	}
	for _, name := range names {
		if name != "." {
			Clear(t, s, p+name)
		} else if err := s.Delete(ctx, p); err != nil {
			t.Errorf("clearing %s: %v", p, err)
		}
	}
}
