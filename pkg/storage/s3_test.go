package storage

import "testing"

// TestS3StorageIntegration runs against a real S3-compatible endpoint. It is
// skipped unless REALM_S3_TEST_ENDPOINT and REALM_S3_TEST_BUCKET are set. They
// also add s3 to the contract tests every backend runs (backends), so run the
// whole package, e.g. against MinIO:
//
//	docker run -d -p 9000:9000 minio/minio server /data
//	AWS_ACCESS_KEY_ID=minioadmin AWS_SECRET_ACCESS_KEY=minioadmin AWS_REGION=us-east-1 \
//	REALM_S3_TEST_ENDPOINT=http://localhost:9000 REALM_S3_TEST_BUCKET=realm-test go test ./pkg/storage
//
// Each test writes under a fresh prefix and deletes what it wrote.
func TestS3StorageIntegration(t *testing.T) {
	testBucketStorage(t, "s3")
}
