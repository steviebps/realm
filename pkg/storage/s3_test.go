package storage

import "testing"

// TestS3StorageIntegration runs against a real S3-compatible endpoint. It is
// skipped unless REALM_S3_TEST_ENDPOINT and REALM_S3_TEST_BUCKET are set. They
// also add s3 to the contract tests every backend runs (backends), so run the
// whole package, e.g. against versitygw, an S3 gateway, as CI's s3 job does:
//
//	docker run -d -p 7070:7070 -e VGW_BACKEND=posix -e VGW_BACKEND_ARG=/tmp/vgw \
//		-e ROOT_ACCESS_KEY_ID=realm -e ROOT_SECRET_ACCESS_KEY=realm-test-secret versity/versitygw:v1.12.0
//	export AWS_ACCESS_KEY_ID=realm AWS_SECRET_ACCESS_KEY=realm-test-secret AWS_REGION=us-east-1
//	aws s3api create-bucket --bucket realm-test --endpoint-url http://localhost:7070
//	REALM_S3_TEST_ENDPOINT=http://localhost:7070 REALM_S3_TEST_BUCKET=realm-test go test ./pkg/storage
//
// The bucket must exist before the tests run. Each test writes under a fresh
// prefix and deletes what it wrote.
func TestS3StorageIntegration(t *testing.T) {
	testBucketStorage(t, "s3")
}
