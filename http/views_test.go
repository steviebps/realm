package http

import (
	"context"
	"strings"
	"testing"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
)

// panicOnce is storage whose first read panics.
type panicOnce struct {
	storage.Storage
	panicked bool
}

func (p *panicOnce) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if !p.panicked {
		p.panicked = true
		panic("boom")
	}
	return p.Storage.Get(ctx, key)
}

// TestSharedReadSurvivesAPanic checks that a panic in a shared read, which
// runs in a goroutine of its own, fails that read alone, and is logged as a
// handler's is.
func TestSharedReadSurvivesAPanic(t *testing.T) {
	stg := newBigCache(t)
	storeChambers(t, stg, map[string]string{"/a/": `{"rules":{}}`})
	views := newSharedViews(storage.NewChambers(&panicOnce{Storage: stg}, false), newBroker(1), DefaultHandlerTimeout)
	var logs lockedBuffer
	ctx := logging.New(&logs).WithContext(t.Context())

	if _, err := views.view(ctx, "/a/"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("a read that panicked = %v, want an error that says so", err)
	}
	var stack any
	for _, line := range logs.lines(t) {
		if line["panic"] == "boom" {
			stack = line["stack"]
		}
	}
	if s, _ := stack.(string); !strings.Contains(s, "panicOnce") {
		t.Errorf("logged stack %q, want where it panicked", s)
	}
	if _, err := views.view(ctx, "/a/"); err != nil {
		t.Errorf("the next read = %v, want the view", err)
	}
}
