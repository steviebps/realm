// Package buckettest provides throwaway key prefixes in test buckets.
package buckettest

import (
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
// The caller clears what it stores: a shared bucket keeps what a test leaves.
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
