package webhooks

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// mortal is one server's connection to a shared storage. Once kill cuts it,
// the server can change nothing any more: as far as the others can tell, it
// died, without releasing its lease.
type mortal struct {
	sharedStorage
	mu   sync.Mutex
	dead bool
	// delay is how long each change takes, and renewed when the last change
	// of the lease that was made began.
	delay   time.Duration
	renewed time.Time
}

type sharedStorage interface {
	storage.Transactional
	storage.Watchable
	storage.Scanner
}

func (m *mortal) kill()   { m.set(true) }
func (m *mortal) revive() { m.set(false) }

func (m *mortal) set(dead bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dead = dead
}

func (m *mortal) err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dead {
		return errDown
	}
	return nil
}

func (m *mortal) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if err := m.err(); err != nil {
		return nil, err
	}
	return m.sharedStorage.Get(ctx, key)
}

func (m *mortal) Scan(ctx context.Context, prefix string) iter.Seq2[*storage.StorageEntry, error] {
	if err := m.err(); err != nil {
		return func(yield func(*storage.StorageEntry, error) bool) { yield(nil, err) }
	}
	return m.sharedStorage.Scan(ctx, prefix)
}

func (m *mortal) Txn(ctx context.Context, checks []storage.Check, ops []storage.Op) error {
	if err := m.err(); err != nil {
		return err
	}
	began := time.Now()
	time.Sleep(m.delay) //sleepcheck:allow the fake's latency
	err := m.sharedStorage.Txn(ctx, checks, ops)
	if err == nil && ops[0].Key == leaseKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.renewed = began
	}
	return err
}

// TestSenderStops checks that when a sender that shares its storage stops,
// the other server makes its calls: at once when it was shut down, and
// otherwise once its lease has gone unrenewed for 30 seconds.
func TestSenderStops(t *testing.T) {
	for _, tt := range []struct {
		name string
		stop func(a *server, conn *mortal)
		// how long after the change b calls
		min, max time.Duration
	}{
		{"shut down", func(a *server, _ *mortal) { a.halt() }, 2 * time.Second, 5 * time.Second},
		{"dead", func(a *server, conn *mortal) { conn.kill(); a.halt() }, 22 * time.Second, 45 * time.Second},
		{"cut off", func(_ *server, conn *mortal) { conn.kill() }, 22 * time.Second, 45 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site, store := &website{}, newMemory()
				conn := &mortal{sharedStorage: store}
				a := newServer(t, conn, site.as("a"), "/prod/").start()
				time.Sleep(time.Second)
				b := newServer(t, store, site.as("b"), "/prod/").start()

				// b leaves notes, and a sends them
				b.change("/prod/a/")
				time.Sleep(time.Hour)
				if calls := site.received(); len(calls) != 1 || calls[0].server != "a" {
					t.Fatalf("before a stopped, the calls were %+v, want one, by a", calls)
				}

				tt.stop(a, conn)
				b.change("/prod/b/")
				changed := time.Now()
				time.Sleep(time.Minute)
				conn.revive()
				b.change("/prod/c/")
				time.Sleep(time.Minute)

				calls := site.received()
				checkCalls(t, calls, []string{"/prod/a/"}, []string{"/prod/b/"}, []string{"/prod/c/"})
				for _, c := range calls[1:] {
					if c.server != "b" {
						t.Errorf("%s was called for %v after it stopped", c.server, c.paths)
					}
				}
				if d := calls[1].at.Sub(changed); d < tt.min || d > tt.max {
					t.Errorf("b called %v after the change, want within %v and %v", d, tt.min, tt.max)
				}
				checkNotes(t, b)
			})
		})
	}
}

// TestCutOffSenderStopsCalling checks that a sender that cannot renew its
// lease makes no call by the time another may take the lease over, though it
// has a call to make. Others may have seen the last renewal when it began,
// however long its answer took.
func TestCutOffSenderStopsCalling(t *testing.T) {
	for _, delay := range []time.Duration{0, 4 * time.Second} {
		t.Run(fmt.Sprintf("renewals take %v", delay), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site := &website{answer: func(int, *http.Request) (*http.Response, error) { return respond(500), nil }}
				conn := &mortal{sharedStorage: newMemory(), delay: delay}
				a := newServer(t, conn, site.as("a"), "/prod/")
				a.hooks.timing.maxRetry = time.Second // call often
				a.start()
				a.change("/prod/a/")
				time.Sleep(time.Minute)
				conn.kill()
				time.Sleep(time.Minute)
				calls := site.received()
				if last := calls[len(calls)-1].at.Sub(conn.renewed); last < 18*time.Second || last > 20*time.Second {
					t.Errorf("the last call came %v after the last renewal began, want just under 20 seconds", last)
				}
			})
		})
	}
}

// TestSenderLosesLease checks that a sender that finds another holding the
// lease, as after it was paused for a while, stops calling.
func TestSenderLosesLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{answer: func(int, *http.Request) (*http.Response, error) { return respond(500), nil }}
		store := newMemory()
		a := newServer(t, store, site.as("a"), "/prod/")
		a.hooks.timing.maxRetry = time.Second // call often
		a.start()
		a.change("/prod/a/")
		time.Sleep(time.Minute + time.Second) // between two renewals
		if err := store.Put(t.Context(), storage.StorageEntry{Key: leaseKey, Value: []byte(`{"holder":"another","renewals":1}`)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second) // a finds out when it next renews
		before := len(site.received())
		time.Sleep(15 * time.Second) // too soon for a to take the lease over
		if n := len(site.received()) - before; n != 0 {
			t.Errorf("a made %d calls once another server held the lease", n)
		}
	})
}

// TestSenderDies checks that a call whose sender dies is made by another
// server, whenever in the call that was.
func TestSenderDies(t *testing.T) {
	testSenderDies(t, defaultTiming, func(t *testing.T, test func(*testing.T, sharedStorage)) {
		synctest.Test(t, func(t *testing.T) { test(t, newMemory()) })
	})
}

// testSenderDies is TestSenderDies on the storage that run gives each test.
func testSenderDies(t *testing.T, timing timing, run func(t *testing.T, test func(*testing.T, sharedStorage))) {
	for _, tt := range []struct {
		name string
		// during says whether the website has the call when its sender dies,
		// and answered whether the sender has the answer.
		during, answered bool
	}{
		{"before the call", false, false},
		{"during the call", true, false},
		{"after the call, before it deletes the note", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run(t, func(t *testing.T, store sharedStorage) {
				site, conn := &website{}, &mortal{sharedStorage: store}
				a := newServer(t, conn, site.as("a"), "/prod/")
				b := newServer(t, store, site.as("b"), "/prod/")
				a.hooks.timing, b.hooks.timing = timing, timing
				// a cannot delete the note of a call that was answered, and must not
				// call again before the test stops it
				a.hooks.timing.retry, a.hooks.timing.maxRetry = time.Hour, time.Hour
				if !tt.during {
					// a never gets as far as a call
					a.hooks.timing.settle, a.hooks.timing.maxDelay = time.Hour, time.Hour
				}
				called := make(chan struct{})
				site.answer = func(n int, req *http.Request) (*http.Response, error) {
					if n > 1 || !tt.during {
						return respond(204), nil
					}
					conn.kill()
					close(called)
					if !tt.answered {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					return respond(204), nil
				}
				a.start()
				eventually(t, store, "a becomes the sender", func() bool {
					l, err := b.hooks.lease.read(context.Background())
					return err == nil && l != ""
				})
				b.start()
				b.change("/prod/a/")
				if tt.during {
					<-called
				} else {
					conn.kill()
				}
				a.halt()
				eventually(t, store, "b sends the note, and deletes it", func() bool { return len(b.notes()) == 0 })

				calls := site.received()
				want := [][]string{{"/prod/a/"}}
				if tt.during {
					want = append(want, want[0])
				}
				checkCalls(t, calls, want...)
				if last := calls[len(calls)-1]; last.server != "b" {
					t.Errorf("the last call was made by %s", last.server)
				}
				if calls[0].id != calls[len(calls)-1].id {
					t.Error("the repeated call has a new id")
				}
			})
		})
	}
}

// eventually waits until done reports true, asking again after each change of
// store.
func eventually(t *testing.T, store storage.Watchable, what string, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	changes := store.Watch(ctx)
	for !done() {
		select {
		case <-changes:
		case <-ctx.Done():
			t.Fatalf("timed out waiting: %s", what)
		}
	}
}
