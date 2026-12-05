package storage

import (
	"os"
	"testing"
)

// TestS3StorageIntegration runs against a real S3-compatible endpoint. It is
// skipped unless REALM_S3_TEST_ENDPOINT and REALM_S3_TEST_BUCKET are set, e.g.
// against MinIO:
//
//	docker run -d -p 9000:9000 minio/minio server /data
//	AWS_ACCESS_KEY_ID=minioadmin AWS_SECRET_ACCESS_KEY=minioadmin AWS_REGION=us-east-1 \
//	REALM_S3_TEST_ENDPOINT=http://localhost:9000 REALM_S3_TEST_BUCKET=realm-test go test ./pkg/storage -run S3
func TestS3StorageIntegration(t *testing.T) {
	endpoint, bucket := os.Getenv("REALM_S3_TEST_ENDPOINT"), os.Getenv("REALM_S3_TEST_BUCKET")
	if endpoint == "" || bucket == "" {
		t.Skip("REALM_S3_TEST_ENDPOINT / REALM_S3_TEST_BUCKET not set")
	}

	testBucketStorage(t, func(prefix string) (Storage, error) {
		return NewS3Storage(map[string]string{
			"bucket": bucket, "endpoint": endpoint, "force_path_style": "true", "prefix": prefix,
		})
	})
}
