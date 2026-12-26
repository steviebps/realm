package webhooks

import (
	"context"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/pkg/storage/buckettest"
	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"github.com/steviebps/realm/pkg/storage/pgtest"
)

// The tests in this file run on real storage, and so on the real clock,
// which these shorten.
var shortTiming = timing{
	settle:   time.Millisecond,
	maxDelay: 50 * time.Millisecond,
	call:     time.Minute,
	retry:    time.Millisecond,
	maxRetry: 10 * time.Millisecond,
	renew:    100 * time.Millisecond,
	lapse:    time.Second,
	takeover: 2 * time.Second,
}

// sharedOptions returns the options of each backend that several servers can
// share, over fresh, empty data, that the environment gives one to test.
func sharedOptions(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	if os.Getenv(pgtest.EnvURL) != "" {
		out["postgres"] = map[string]string{"url": pgtest.URL(t)}
	}
	if os.Getenv(etcdtest.EnvEndpoints) != "" {
		out["etcd"] = etcdtest.Options(t)
	}
	return out
}

func open(t *testing.T, name string, options map[string]string) storage.Storage {
	t.Helper()
	s, err := storage.StorageOptions[name](options)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	t.Cleanup(func() {
		if name == "gcs" || name == "s3" {
			buckettest.Clear(t, s, "/")
		}
		_ = s.Close(context.Background())
	})
	return s
}

// forEachBackend runs test on a fresh instance of every backend.
func forEachBackend(t *testing.T, test func(t *testing.T, store storage.Storage)) {
	options := sharedOptions(t)
	options["bigcache"] = map[string]string{}
	options["boltdb"] = map[string]string{"path": t.TempDir()}
	options["file"] = map[string]string{"path": t.TempDir()}
	for _, name := range []string{"gcs", "s3"} {
		if o := buckettest.Options(t, name); o != nil {
			options[name] = o
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		t.Run(name, func(t *testing.T) { test(t, open(t, name, options[name])) })
	}
}

// receive returns what is next sent on c.
func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(time.Minute):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// TestChangeDuringCallOnEveryBackend checks that every backend keeps the note
// of a change made during a call, and deletes the notes a call carried.
func TestChangeDuringCallOnEveryBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store storage.Storage) {
		site := &website{}
		s := newServer(t, store, site.as("a"), "/prod/")
		s.hooks.timing = shortTiming
		// a call for notes that have not settled would be made twice
		s.hooks.timing.maxDelay = time.Minute
		done := make(chan struct{})
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			switch n {
			case 1:
				s.change("/prod/a/")
			case 2:
				// the third call is made only once the second is finished
				s.change("/prod/b/x/")
			case 3:
				close(done)
			}
			return respond(204), nil
		}
		s.start()
		s.change("/prod/a/")
		receive(t, done, "the third call")
		checkCalls(t, site.received()[:3], []string{"/prod/a/"}, []string{"/prod/a/"}, []string{"/prod/b/x/"})
		s.halt()
		for _, p := range s.notes() {
			if p != "/prod/b/x/" { // the third call's, which may not have been deleted yet
				t.Errorf("a note for %s is left", p)
			}
			if err := store.Delete(context.Background(), noteKey("site", p)); err != nil {
				t.Error(err)
			}
		}
	})
}

// TestChangesRaceCalls changes a path again and again while its notes are
// sent and deleted, and checks that the last change is sent whichever way
// those interleave.
func TestChangesRaceCalls(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store storage.Storage) {
		const changes = 100
		// each change has a time of its own, which the call says
		saved := func(i int) time.Time { return time.Unix(int64(i), 0).UTC() }
		site := &website{}
		last := make(chan struct{}, 1)
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			if c := site.received()[n-1]; c.saved.Equal(saved(changes)) {
				select {
				case last <- struct{}{}:
				default: // it was sent before, unsettled
				}
			}
			return respond(204), nil
		}
		s := newServer(t, store, site.as("a"), "/prod/")
		s.hooks.timing = shortTiming
		s.start()
		for i := range changes {
			s.write("/prod/a/", `{"rules":{}}`, saved(i+1))
		}
		receive(t, last, "the call for the last change")
	})
}

// TestSchedulesOnEveryBackend checks that a rule that starts while no server
// runs, and one that starts while one does, each cause a call.
func TestSchedulesOnEveryBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store storage.Storage) {
		site, calls := &website{}, make(chan call, 100)
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			calls <- site.received()[n-1]
			return respond(204), nil
		}
		start := func() *server {
			// not every backend can store the second path
			s := newServer(t, store, site.as("a"), "/prod/a/", "/prod/urn:tenant:a/")
			s.hooks.timing = shortTiming
			return s.start()
		}
		// called waits for the call of a change of path made at from or
		// later, which may name just a path above it that changed too
		called := func(path string, from time.Time) {
			t.Helper()
			for {
				c := receive(t, calls, "the call for "+path)
				if !c.saved.Before(from) && slices.ContainsFunc(c.paths, func(p string) bool { return strings.HasPrefix(path, p) }) {
					return
				}
			}
		}
		s := start()
		starts := time.Now().Add(100 * time.Millisecond).Truncate(time.Millisecond)
		s.write("/prod/a/", scheduled(starts, time.Time{}), time.Now())
		called("/prod/a/", starts)
		s.halt()

		// after the time that s got to
		down := time.Now().Truncate(time.Millisecond).Add(time.Millisecond)
		// without a note, as if its write's call had been made
		if err := store.Put(context.Background(), storage.StorageEntry{Key: "/prod/a/x/", Value: []byte(scheduled(down, time.Time{}))}); err != nil {
			t.Fatal(err)
		}
		s = start()
		called("/prod/a/x/", down)

		up := time.Now().Add(300 * time.Millisecond).Truncate(time.Millisecond)
		// above the webhook's path, which inherits it
		s.write("/prod/", scheduled(up, time.Time{}), time.Now())
		called("/prod/a/", up)
	})
}

// TestNotesFitEveryBackend checks that a webhook never makes a backend refuse
// a write that it would take without one: a note's key must be one it can
// store, and the notes must fit in one transaction.
func TestNotesFitEveryBackend(t *testing.T) {
	name := strings.Repeat("x", 100)
	deep := "/prod/" + strings.Repeat(name+"/", 5)
	for _, tt := range []struct {
		name   string
		paths  []string
		change string
		want   []string
	}{
		{"above as many paths as a webhook may have", manyPaths(maxPaths), "/prod/", manyPaths(maxPaths)},
		{"above a path that not every backend can store", []string{"/prod/urn:tenant:a/"}, "/prod/", []string{"/prod/urn:tenant:a/"}},
		{"at a path longer than a file's name", []string{"/prod/"}, deep, []string{deep}},
		{"at the root", []string{"/"}, "/", []string{"/"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			forEachBackend(t, func(t *testing.T, store storage.Storage) {
				called, site := make(chan struct{}, 10), &website{}
				site.answer = func(int, *http.Request) (*http.Response, error) {
					called <- struct{}{}
					return respond(204), nil
				}
				s := newServer(t, store, site.as("a"), tt.paths...)
				s.hooks.timing = shortTiming
				s.start()
				s.change(tt.change)
				if t.Failed() {
					return
				}
				receive(t, called, "the call")
				checkCalls(t, site.received()[:1], tt.want)
			})
		})
	}
}

// TestSenderDiesOnSharedBackends is TestSenderDies on real storage.
func TestSenderDiesOnSharedBackends(t *testing.T) {
	options := sharedOptions(t)
	if len(options) == 0 {
		t.Skipf("set %s or %s to test the sender on storage servers share", pgtest.EnvURL, etcdtest.EnvEndpoints)
	}
	for name := range options {
		t.Run(name, func(t *testing.T) {
			testSenderDies(t, shortTiming, func(t *testing.T, test func(*testing.T, sharedStorage)) {
				t.Parallel() // each mostly waits for a lease to lapse
				// fresh data for each
				test(t, open(t, name, sharedOptions(t)[name]).(sharedStorage))
			})
		})
	}
}
