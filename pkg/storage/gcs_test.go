package storage

import (
	"errors"
	"fmt"
	"testing"

	gcs "cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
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
//	fake-gcs-server -scheme http -port 4443 -public-host localhost:4443 -data /tmp/gcs
//	STORAGE_EMULATOR_HOST=localhost:4443 REALM_GCS_TEST_BUCKET=realm-test go test ./pkg/storage
//
// The public host must be the emulator host exactly: the client reads
// objects path-style from it, and the server takes any other host for a
// bucket's name. CI's gcs job runs the fsouza/fake-gcs-server image instead,
// in memory, and creates the bucket through the JSON API. Each test writes
// under a fresh prefix and deletes what it wrote.
func TestGCSStorageIntegration(t *testing.T) {
	testBucketStorage(t, "gcs")
}

func TestNewGCSStorageRequiresBucket(t *testing.T) {
	if _, err := NewGCSStorage(map[string]string{"prefix": "realm"}); err == nil {
		t.Fatal("NewGCSStorage without a bucket: expected an error")
	}
}
