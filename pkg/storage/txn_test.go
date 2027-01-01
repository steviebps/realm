package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestUpdateValidatesKeysBeforeApplying writes a chamber whose history key is
// too long for the file backend, as the server's history keys (the escaped
// chamber path, in one segment) are for a long chamber path. The update must
// fail before writing anything, rather than writing the chamber and then
// failing on its history.
func TestUpdateValidatesKeysBeforeApplying(t *testing.T) {
	ctx := context.Background()
	chamber := "/" + strings.Repeat("a", 250) + "/"
	index := ReservedPrefix + "history/" + url.PathEscape(chamber) + "/"
	stores := map[string]func(t *testing.T) Storage{
		"file": newFileSource,
		"cacheable over file": func(t *testing.T) Storage {
			c, _ := newCacheableOver(t, newFileSource(t))
			return c
		},
	}
	for name, open := range stores {
		for _, read := range [][]string{{chamber}, {chamber, index}} {
			t.Run(name+" reading "+strconv.Itoa(len(read))+" keys", func(t *testing.T) {
				s := open(t)
				err := Update(ctx, s, read, func(map[string]*StorageEntry) ([]Op, error) {
					return []Op{
						{Key: chamber, Value: json.RawMessage(`{"rules":{}}`)},
						{Key: index + "1/", Value: json.RawMessage(`{}`)},
						{Key: index, Value: json.RawMessage(`{}`)},
					}, nil
				})
				if !errors.Is(err, ErrInvalidPath) {
					t.Fatalf("Update = %v, want an error wrapping ErrInvalidPath", err)
				}
				if _, err := s.Get(ctx, chamber); !isNotFound(err) {
					t.Errorf("Get(chamber) after the failed update = %v, want NotFoundError: it was half applied", err)
				}
			})
		}
	}
}

// staleReader is a Storage whose Get serves stale copies of some entries,
// while ReadForUpdate reads the stored ones, as cacheable does.
type staleReader struct {
	Storage
	stale map[string]*StorageEntry
}

func (s *staleReader) Get(ctx context.Context, key string) (*StorageEntry, error) {
	if e := s.stale[key]; e != nil {
		return e, nil
	}
	return s.Storage.Get(ctx, key)
}

func (s *staleReader) ReadForUpdate(ctx context.Context, key string) (*StorageEntry, error) {
	return s.Storage.Get(ctx, key)
}

func TestUpdateReadsThroughUpdateReader(t *testing.T) {
	ctx := context.Background()
	s := &staleReader{Storage: testBigCache(t), stale: map[string]*StorageEntry{"/n/": {Key: "/n/", Value: json.RawMessage(`1`)}}}
	if err := s.Put(ctx, StorageEntry{Key: "/n/", Value: json.RawMessage(`5`)}); err != nil {
		t.Fatal(err)
	}
	got, err := UpdateJSON(ctx, s, "/n/", func(n *int) error {
		*n++
		return nil
	})
	if err != nil || got != 6 {
		t.Errorf("UpdateJSON = %d, %v; want 6, read from the stored entry rather than the stale copy", got, err)
	}
}

func TestValidatePathWrapsErrInvalidPath(t *testing.T) {
	for _, p := range []string{"/a/../b/", "..", "/a/..b/"} {
		if err := ValidatePath(p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ValidatePath(%q) = %v, want an error wrapping ErrInvalidPath", p, err)
		}
	}
	if err := ValidatePath("/a/b/"); err != nil {
		t.Errorf("ValidatePath(/a/b/) = %v", err)
	}
}

func TestValidateChamberPath(t *testing.T) {
	for _, p := range []string{"", "/", "/a/b/", "a", "/a%20b/", "/t:1/a@b.c/", "/café/"} {
		if err := ValidateChamberPath(p); err != nil {
			t.Errorf("ValidateChamberPath(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{"/a/../b/", " ", "/ /", "/a /", "/ a/", "/a b/", "/a\tb/", "/a\n", "/a\u00a0b/", "/a\u3000/", "/a\x00b/", "/a\x1bb/", "/a\x7fb/", "/a\u0080b/", "/a\xffb/", "/caf\xc3/"} {
		if err := ValidateChamberPath(p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ValidateChamberPath(%q) = %v, want an error wrapping ErrInvalidPath", p, err)
		}
	}
}

// TestChamberPathLimits checks that a path is measured in its canonical form,
// however the caller wrote it.
func TestChamberPathLimits(t *testing.T) {
	// "/", the name, and "/" make 512 bytes
	longest := strings.Repeat("a", 510)
	for _, tt := range []struct {
		name, path, want string
	}{
		{"10 levels, with empty and dot segments", "//1/./2//3/4/5/6/7/8/9/10//", ""},
		{"11 levels, without outer slashes", "1/2/3/4/5/6/7/8/9/10/11", "invalid path: it has 11 levels, more than the 10 allowed"},
		{"512 bytes with the slashes it lacks", longest, ""},
		{"513 bytes with the slashes it lacks", "a" + longest, "invalid path: it is 513 bytes long, more than the 512 allowed"},
		{"fewer characters than bytes", strings.Repeat("é", 256), "invalid path: it is 514 bytes long, more than the 512 allowed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateChamberPath(tt.path)
			if tt.want == "" {
				if err != nil {
					t.Errorf("= %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidPath) || err.Error() != tt.want {
				t.Errorf("= %v, want %q wrapping ErrInvalidPath", err, tt.want)
			}
		})
	}
}

// TestUpdateWithinOneProcess checks that Update serializes concurrent
// read-modify-writes within one process on every backend: none is lost, and,
// since writers in one process take turns, none gives up after conflicts on a
// Transactional backend either.
func TestUpdateWithinOneProcess(t *testing.T) {
	ctx := context.Background()
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			const n = 200
			var wg sync.WaitGroup
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := UpdateJSON(ctx, s, "/counter/", func(v *int) error {
						*v++
						return nil
					})
					if err != nil {
						t.Errorf("UpdateJSON: %v", err)
					}
				}()
			}
			wg.Wait()

			e, err := s.Get(ctx, "/counter/")
			if err != nil {
				t.Fatal(err)
			}
			// some backends store JSON with a trailing newline
			if got := strings.TrimSpace(string(e.Value)); got != strconv.Itoa(n) {
				t.Errorf("counter = %s, want %d", got, n)
			}
		})
	}
}

func TestUpdateAbortsOnError(t *testing.T) {
	ctx := context.Background()
	s := testBigCache(t)
	stop := errors.New("stop")
	err := Update(ctx, s, []string{"/a/"}, func(map[string]*StorageEntry) ([]Op, error) {
		return []Op{{Key: "/a/", Value: json.RawMessage(`1`)}}, stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("Update = %v, want fn's error", err)
	}
	if _, err := s.Get(ctx, "/a/"); !isNotFound(err) {
		t.Errorf("expected nothing written, got %v", err)
	}
}

// oneByOneBackends returns a fresh instance of every locally testable
// backend that Update applies ops to one at a time, and of cacheable over
// one.
func oneByOneBackends(t *testing.T) map[string]Storage {
	t.Helper()
	out := map[string]Storage{}
	for name, s := range backends(t) {
		if _, ok := s.(Transactional); !ok {
			out[name] = s
		}
	}
	out["cacheable over file"] = mustCacheable(t, newFileSource(t))
	return out
}

// prepareSeveral stores the entries below path that updateSeveral changes.
func prepareSeveral(t *testing.T, s Storage, path string) {
	t.Helper()
	mustPut(t, s, path+"replaced/", `"old"`)
	mustPut(t, s, path+"deleted/", `"old"`)
}

// updateSeveral creates two entries below path, replaces one, and deletes
// one, in one Update.
func updateSeveral(ctx context.Context, s Storage, path string) error {
	ops := []Op{
		{Key: path + "created/", Value: json.RawMessage(`"new"`)},
		{Key: path + "replaced/", Value: json.RawMessage(`"new"`)},
		{Key: path + "deleted/"},
		{Key: path + "last/", Value: json.RawMessage(`"new"`)},
	}
	keys := make([]string, len(ops))
	for i, op := range ops {
		keys[i] = op.Key
	}
	return Update(ctx, s, keys, func(map[string]*StorageEntry) ([]Op, error) { return ops, nil })
}

// checkSeveral fails the test unless s holds every change of updateSeveral
// when saved is true, and none when it is false.
func checkSeveral(t *testing.T, s Storage, path string, saved bool) {
	t.Helper()
	want := map[string]string{"replaced/": `"old"`, "deleted/": `"old"`}
	if saved {
		want = map[string]string{"created/": `"new"`, "replaced/": `"new"`, "last/": `"new"`}
	}
	for _, name := range []string{"created/", "replaced/", "deleted/", "last/"} {
		got := ""
		e, err := GetOptional(context.Background(), s, path+name)
		if err != nil {
			t.Fatal(err)
		}
		if e != nil {
			got = string(e.Value)
		}
		if got != want[name] {
			t.Errorf("%s%s = %s, want %s", path, name, got, want[name])
		}
	}
}

// checkedContext is a context cancelled the nth time something asks whether
// it is done.
type checkedContext struct {
	context.Context
	cancel context.CancelFunc
	left   atomic.Int64
}

func newCheckedContext(t *testing.T, n int) *checkedContext {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &checkedContext{Context: ctx, cancel: cancel}
	c.left.Store(int64(n))
	return c
}

func (c *checkedContext) checked() {
	if c.left.Add(-1) == 0 {
		c.cancel()
	}
}

func (c *checkedContext) Done() <-chan struct{} {
	c.checked()
	return c.Context.Done()
}

func (c *checkedContext) Err() error {
	c.checked()
	return c.Context.Err()
}

// TestUpdateCancelledAnywhere cancels an update at each point where it, or
// the backend, looks at its context. It must save every change and succeed,
// or save none and fail.
func TestUpdateCancelledAnywhere(t *testing.T) {
	for name, s := range oneByOneBackends(t) {
		t.Run(name, func(t *testing.T) {
			for n := 1; ; n++ {
				path := "/" + strconv.Itoa(n) + "/"
				prepareSeveral(t, s, path)
				ctx := newCheckedContext(t, n)
				err := updateSeveral(ctx, s, path)
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled at check %d: Update = %v, want nil or context.Canceled", n, err)
				}
				checkSeveral(t, s, path, err == nil)
				if t.Failed() {
					t.Fatalf("cancelled at check %d: Update = %v, with the entries above", n, err)
				}
				if ctx.Context.Err() == nil {
					return // it finished before the nth check
				}
			}
		})
	}
}

func TestUpdateFinishesOnceItHasBegunToWrite(t *testing.T) {
	for name, s := range oneByOneBackends(t) {
		t.Run(name, func(t *testing.T) {
			prepareSeveral(t, s, "/a/")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := updateSeveral(ctx, &landingSource{Storage: s, after: cancel}, "/a/"); err != nil {
				t.Errorf("Update = %v, want nil", err)
			}
			checkSeveral(t, s, "/a/", true)
		})
	}
}

// slowWrites is storage whose every write takes delay, unless its context is
// done first, and stores nothing.
type slowWrites struct {
	Storage
	delay time.Duration
}

func (s *slowWrites) Put(ctx context.Context, _ StorageEntry) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.delay):
		return nil
	}
}

func (s *slowWrites) Delete(ctx context.Context, key string) error {
	return s.Put(ctx, StorageEntry{Key: key})
}

// TestUpdateGrace checks how long an update that has begun to write goes on
// once its context is done.
func TestUpdateGrace(t *testing.T) {
	const timeout = 10 * time.Second
	for _, tt := range []struct {
		name string
		// delay is how long the storage takes for each of the four changes
		delay time.Duration
		// took is how long the update takes
		took time.Duration
		err  error
	}{
		{"it finishes within the grace period", (timeout + UpdateGrace/2) / 4, timeout + UpdateGrace/2, nil},
		{"the storage hangs", time.Hour, timeout + UpdateGrace, context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				start := time.Now()
				if err := updateSeveral(ctx, &slowWrites{Storage: &mapStorage{}, delay: tt.delay}, "/a/"); !errors.Is(err, tt.err) || errors.Is(err, context.Canceled) {
					t.Errorf("Update = %v, want %v, and no sign of a caller that left", err, tt.err)
				}
				if took := time.Since(start); took != tt.took {
					t.Errorf("Update took %v, want %v", took, tt.took)
				}
			})
		})
	}
}

// TestUpdateGivesUpWaiting checks that an update waiting for another of the
// same key ends when its context does, and leaves no lock behind.
func TestUpdateGivesUpWaiting(t *testing.T) {
	const held = "/held/"
	// the locks of some of these are taken before held's, and must be released
	keys := []string{held}
	for i := range 20 {
		keys = append(keys, "/"+strconv.Itoa(i)+"/")
	}
	change := func(map[string]*StorageEntry) ([]Op, error) {
		return []Op{put(held, `1`)}, nil
	}
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			err := Update(context.Background(), s, []string{held}, func(map[string]*StorageEntry) ([]Op, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
				defer cancel()
				if err := Update(ctx, s, keys, change); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Update while another holds its key = %v, want context.DeadlineExceeded", err)
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := Update(context.Background(), s, keys, change); err != nil {
				t.Errorf("Update of the same keys afterwards = %v", err)
			}
		})
	}
}

// TestUpdateReadsSeveralKeysAtOnce checks that an Update of many keys, such as
// a recursive delete's, does not wait for each read in turn.
func TestUpdateReadsSeveralKeysAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := make([]string, 2*scanFetchWindow)
		for i := range keys {
			keys[i] = fmt.Sprintf("/k%d/", i)
		}
		s := newMemBucket("")
		if err := s.Put(t.Context(), StorageEntry{Key: keys[1], Value: json.RawMessage(`1`)}); err != nil {
			t.Fatal(err)
		}
		s.delay = time.Second
		start := time.Now()
		err := Update(t.Context(), s, keys, func(cur map[string]*StorageEntry) ([]Op, error) {
			if len(cur) != len(keys) {
				t.Errorf("read %d keys, want %d", len(cur), len(keys))
			}
			for k, e := range cur {
				if (e != nil) != (k == keys[1]) {
					t.Errorf("read %v at %s", e, k)
				}
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 2*s.delay {
			t.Errorf("reading %d keys took %v, want %v", len(keys), took, 2*s.delay)
		}
	})
}

// panicOnce is storage whose first read panics.
type panicOnce struct {
	Storage
	panicked atomic.Bool
}

func (p *panicOnce) Get(ctx context.Context, key string) (*StorageEntry, error) {
	if p.panicked.CompareAndSwap(false, true) {
		panic("boom")
	}
	return p.Storage.Get(ctx, key)
}

// TestUpdateRaisesAReadsPanic checks that a panic in a read, which runs in a
// goroutine of its own, reaches Update's caller, which can recover it, with
// the stack it left, and leaves the keys unlocked.
func TestUpdateRaisesAReadsPanic(t *testing.T) {
	s := &panicOnce{Storage: newMemBucket("")}
	keys := []string{"/a/", "/b/"}
	nothing := func(map[string]*StorageEntry) ([]Op, error) { return nil, nil }
	func() {
		defer func() {
			if got := fmt.Sprint(recover()); !strings.Contains(got, "boom") || !strings.Contains(got, "panicOnce") {
				t.Errorf("recovered %q, want the read's panic and where it was", got)
			}
		}()
		err := Update(t.Context(), s, keys, nothing)
		t.Errorf("Update = %v, want the read's panic", err)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := Update(ctx, s, keys, nothing); err != nil {
		t.Errorf("the next Update = %v", err)
	}
}
