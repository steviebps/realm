package storage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"github.com/steviebps/realm/pkg/storage/pgtest"
)

// The tests in this file hold every Transactional, every Watchable, and every
// Resumable backend to the contracts that storage.Update, the server's change
// feed, and resumed streams rely on. A Transactional backend joins them by
// adding itself to transactionalBackends; a backend that several servers can
// share (which must be both Transactional and Watchable, and may be
// Resumable) adds itself to sharedBackends instead, and is tested as
// Transactional too.

// sharedBackends maps every locally testable backend that several servers can
// share to a function that prepares fresh, empty data for a test and returns
// a function opening one more server's storage over that data.
func sharedBackends() map[string]func(t *testing.T) func() Storage {
	out := map[string]func(t *testing.T) func() Storage{}
	if os.Getenv(pgtest.EnvURL) != "" {
		out["postgres"] = func(t *testing.T) func() Storage {
			url := pgtest.URL(t)
			return func() Storage { return newPostgres(t, url) }
		}
	}
	if os.Getenv(etcdtest.EnvEndpoints) != "" {
		out["etcd"] = func(t *testing.T) func() Storage {
			conf := etcdtest.Options(t)
			return func() Storage { return newEtcd(t, conf) }
		}
	}
	return out
}

// transactionalBackends maps every locally testable Transactional backend to
// a function opening a fresh, empty instance of it.
func transactionalBackends() map[string]func(t *testing.T) Transactional {
	out := map[string]func(t *testing.T) Transactional{
		"boltdb": func(t *testing.T) Transactional { return newBolt(t, t.TempDir()) },
	}
	for name, prepare := range sharedBackends() {
		out[name] = func(t *testing.T) Transactional {
			s, ok := prepare(t)().(Transactional)
			if !ok {
				t.Fatalf("%s is shared but not Transactional", name)
			}
			return s
		}
	}
	return out
}

// scannerBackends maps every locally testable Scanner to a function opening
// a fresh, empty instance of it: bigcache, an in-memory bucket in the layout
// GCS and S3 share (at the bucket's root and under a prefix), cacheable over
// a Transactional and a plain Scanner, GCS and S3 when the environment names
// buckets (see buckettest.Options), and every Transactional backend, skipping
// the test for one that is not a Scanner.
func scannerBackends() map[string]func(t *testing.T) Scanner {
	out := map[string]func(t *testing.T) Scanner{
		"bigcache":                  func(t *testing.T) Scanner { return mustScanner(t, testBigCache(t)) },
		"memory bucket":             func(t *testing.T) Scanner { return newMemBucket("realm") },
		"memory bucket at its root": func(t *testing.T) Scanner { return newMemBucket("") },
		"cacheable over boltdb": func(t *testing.T) Scanner {
			return mustScanner(t, mustCacheable(t, newBolt(t, t.TempDir())))
		},
		"cacheable over a memory bucket": func(t *testing.T) Scanner {
			return mustScanner(t, mustCacheable(t, newMemBucket("realm")))
		},
	}
	for _, name := range []string{"gcs", "s3"} {
		out[name] = func(t *testing.T) Scanner {
			s := openTestBucket(t, name)
			if s == nil {
				t.Skipf("no %s bucket to test against", name)
			}
			return mustScanner(t, s)
		}
	}
	for name, open := range transactionalBackends() {
		out[name] = func(t *testing.T) Scanner {
			s, ok := open(t).(Scanner)
			if !ok {
				t.Skipf("%s is not a Scanner", name)
			}
			return s
		}
	}
	return out
}

// mustCacheable returns source behind a bigcache cache.
func mustCacheable(t testing.TB, source Storage) Storage {
	t.Helper()
	c, err := NewCacheableStorage(testBigCache(t), source)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustScanner(t testing.TB, s Storage) Scanner {
	t.Helper()
	sc, ok := s.(Scanner)
	if !ok {
		t.Fatalf("%T is not a Scanner", s)
	}
	return sc
}

// txnContract is what every Transactional backend must do.
var txnContract = []struct {
	name string
	run  func(t *testing.T, s Transactional)
}{
	{"creating requires the key to be absent", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		if err := s.Txn(ctx, []Check{{Key: "/a/"}}, []Op{put("/a/", `1`)}); err != nil {
			t.Fatalf("Txn creating /a/: %v", err)
		}
		if err := s.Txn(ctx, []Check{{Key: "/a/"}}, []Op{put("/a/", `2`)}); !errors.Is(err, ErrConflict) {
			t.Fatalf("Txn creating /a/ again = %v, want ErrConflict", err)
		}
		if got := valueOf(t, s, "/a/"); got != "1" {
			t.Errorf("/a/ = %q after the conflict, want 1", got)
		}
		if err := s.Txn(ctx, []Check{{Key: "/missing/", Version: 1}}, nil); !errors.Is(err, ErrConflict) {
			t.Errorf("Txn expecting a missing key at version 1 = %v, want ErrConflict", err)
		}
	}},
	{"a transaction writes at one new revision", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		if err := s.Txn(ctx, nil, []Op{put("/a/", `1`), put("/b/", `1`)}); err != nil {
			t.Fatal(err)
		}
		va, vb := versionOf(t, s, "/a/"), versionOf(t, s, "/b/")
		if va == 0 || va != vb {
			t.Fatalf("versions of /a/, /b/ = %d, %d; want one nonzero revision", va, vb)
		}
		// Put, Txn, and Delete followed by Put each write at a later revision
		mustPut(t, s, "/c/", `1`)
		vc := versionOf(t, s, "/c/")
		if err := s.Txn(ctx, nil, []Op{put("/a/", `2`)}); err != nil {
			t.Fatal(err)
		}
		va2 := versionOf(t, s, "/a/")
		if err := s.Delete(ctx, "/c/"); err != nil {
			t.Fatal(err)
		}
		mustPut(t, s, "/c/", `2`)
		vc2 := versionOf(t, s, "/c/")
		if va >= vc || vc >= va2 || va2 >= vc2 {
			t.Errorf("revisions %d, %d, %d, %d of successive writes do not increase", va, vc, va2, vc2)
		}
		if got := versionOf(t, s, "/b/"); got != vb {
			t.Errorf("/b/ version = %d after other keys changed, want %d", got, vb)
		}
	}},
	{"a failed check applies nothing", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		mustPut(t, s, "/a/", `1`)
		mustPut(t, s, "/b/", `1`)
		va, staleB := versionOf(t, s, "/a/"), versionOf(t, s, "/b/")
		mustPut(t, s, "/b/", `2`)
		vb := versionOf(t, s, "/b/")

		err := s.Txn(ctx, []Check{{Key: "/a/", Version: va}, {Key: "/b/", Version: staleB}},
			[]Op{put("/a/", `9`), {Key: "/b/"}, put("/c/", `9`)})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("Txn with a stale check = %v, want ErrConflict", err)
		}
		if got, v := valueOf(t, s, "/a/"), versionOf(t, s, "/a/"); got != "1" || v != va {
			t.Errorf("/a/ = %s@%d, want 1@%d", got, v, va)
		}
		if got, v := valueOf(t, s, "/b/"), versionOf(t, s, "/b/"); got != "2" || v != vb {
			t.Errorf("/b/ = %s@%d, want 2@%d", got, v, vb)
		}
		if _, err := s.Get(ctx, "/c/"); !isNotFound(err) {
			t.Errorf("Get(/c/) = %v, want NotFoundError", err)
		}
	}},
	{"a check holds for a key that is only read", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		mustPut(t, s, "/read/", `1`)
		vr := versionOf(t, s, "/read/")
		if err := s.Txn(ctx, []Check{{Key: "/read/", Version: vr}}, []Op{put("/write/", `1`)}); err != nil {
			t.Fatalf("Txn with a current check: %v", err)
		}
		mustPut(t, s, "/read/", `2`)
		if err := s.Txn(ctx, []Check{{Key: "/read/", Version: vr}}, []Op{put("/write/", `2`)}); !errors.Is(err, ErrConflict) {
			t.Fatalf("Txn after the read key changed = %v, want ErrConflict", err)
		}
		if got := valueOf(t, s, "/write/"); got != "1" {
			t.Errorf("/write/ = %s, want 1", got)
		}
	}},
	{"checks alone change nothing", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		mustPut(t, s, "/a/", `1`)
		va := versionOf(t, s, "/a/")
		if err := s.Txn(ctx, []Check{{Key: "/a/", Version: va}}, nil); err != nil {
			t.Errorf("check-only Txn that holds = %v", err)
		}
		if err := s.Txn(ctx, []Check{{Key: "/a/", Version: va + 1}}, nil); !errors.Is(err, ErrConflict) {
			t.Errorf("check-only Txn that fails = %v, want ErrConflict", err)
		}
		if err := s.Txn(ctx, nil, nil); err != nil {
			t.Errorf("empty Txn = %v", err)
		}
		if got := versionOf(t, s, "/a/"); got != va {
			t.Errorf("/a/ version = %d, want %d", got, va)
		}
	}},
	{"deleting a missing key is not an error", func(t *testing.T, s Transactional) {
		if err := s.Txn(context.Background(), nil, []Op{{Key: "/missing/"}, put("/x/", `1`)}); err != nil {
			t.Fatalf("Txn: %v", err)
		}
		if got := valueOf(t, s, "/x/"); got != "1" {
			t.Errorf("/x/ = %q, want 1", got)
		}
	}},
	{"a later op on a key wins", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		for _, tc := range []struct {
			ops  []Op
			want string // "" for deleted
		}{
			{[]Op{put("/k/", `1`), put("/k/", `2`)}, "2"},
			{[]Op{put("/k/", `3`), {Key: "/k/"}}, ""},
			{[]Op{{Key: "/k/"}, put("/k/", `4`)}, "4"},
		} {
			if err := s.Txn(ctx, nil, tc.ops); err != nil {
				t.Fatalf("Txn %v: %v", tc.ops, err)
			}
			e, err := s.Get(ctx, "/k/")
			switch {
			case tc.want == "" && !isNotFound(err):
				t.Errorf("after %v, Get = %v, want NotFoundError", tc.ops, err)
			case tc.want != "" && (err != nil || string(e.Value) != tc.want):
				t.Errorf("after %v, Get = %v, %v; want %s", tc.ops, e, err, tc.want)
			}
		}
	}},
	{"invalid keys fail the whole transaction", func(t *testing.T, s Transactional) {
		ctx := context.Background()
		err := s.Txn(ctx, nil, []Op{put("/ok/", `1`), put("/a/../b/", `1`)})
		if !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Txn with a parent reference in an op = %v, want ErrInvalidPath", err)
		}
		if err := s.Txn(ctx, []Check{{Key: "/../x/"}}, []Op{put("/ok/", `1`)}); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Txn with a parent reference in a check = %v, want ErrInvalidPath", err)
		}
		if _, err := s.Get(ctx, "/ok/"); !isNotFound(err) {
			t.Errorf("Get(/ok/) = %v, want NotFoundError: an invalid transaction was applied", err)
		}
	}},
	{"Update serializes concurrent writers in one process", func(t *testing.T, s Transactional) {
		const n = 100
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// writers in one process take turns, so none conflicts
				if _, err := UpdateJSON(context.Background(), s, "/counter/", func(v *int) error {
					*v++
					return nil
				}); err != nil {
					t.Errorf("UpdateJSON: %v", err)
				}
			}()
		}
		wg.Wait()
		if got, want := valueOf(t, s, "/counter/"), strconv.Itoa(n); got != want {
			t.Errorf("counter = %s, want %s", got, want)
		}
	}},
}

func TestTxnContract(t *testing.T) {
	for name, open := range transactionalBackends() {
		t.Run(name, func(t *testing.T) {
			for _, c := range txnContract {
				t.Run(c.name, func(t *testing.T) { c.run(t, open(t)) })
			}
		})
	}
}

// TestUpdateAcrossServers increments one counter from two storages sharing
// their data, as two servers would; no increment may be lost.
func TestUpdateAcrossServers(t *testing.T) {
	for name, prepare := range sharedBackends() {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			open := prepare(t)
			servers := []Storage{open(), open()}

			const perServer = 25
			var wg sync.WaitGroup
			errs := make(chan error, 2*perServer)
			for _, s := range servers {
				for range perServer {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, err := UpdateJSON(ctx, s, "/counter/", func(v *int) error {
							*v++
							return nil
						})
						errs <- err
					}()
				}
			}
			wg.Wait()
			close(errs)
			conflicts := 0
			for err := range errs {
				if errors.Is(err, ErrConflict) {
					conflicts++
				} else if err != nil {
					t.Fatalf("Update: %v", err)
				}
			}

			t.Logf("%d of %d updates gave up after repeated conflicts", conflicts, 2*perServer)
			if got, want := valueOf(t, servers[0], "/counter/"), strconv.Itoa(2*perServer-conflicts); got != want {
				t.Errorf("counter = %s, want %s (%d updates gave up)", got, want, conflicts)
			}
		})
	}
}

// changeWithin is how long a Watch may take to report a change: well below
// any polling interval, as a backend reports changes as they commit.
const changeWithin = 2500 * time.Millisecond

// watchContract is what every backend that several servers can share must do
// as a Watchable. open opens another server's storage over the same data.
var watchContract = []struct {
	name string
	run  func(t *testing.T, open func() Storage)
}{
	{"reports later changes from another server, in order", func(t *testing.T, open func() Storage) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		writer, watcher := open().(Transactional), open().(Watchable)

		mustPut(t, writer, "/before/", `{}`)
		changes := watcher.Watch(ctx)
		if err := writer.Txn(ctx, nil, []Op{put("/a/", `{}`), put("/b/", `{}`)}); err != nil {
			t.Fatal(err)
		}
		rev := versionOf(t, writer, "/a/")
		if err := writer.Delete(ctx, "/before/"); err != nil {
			t.Fatal(err)
		}

		got := receive(t, changes, 3)
		// the changes of one revision may come in any order
		slices.SortStableFunc(got[:2], func(a, b Change) int { return cmp.Compare(a.Key, b.Key) })
		want := []Change{{Rev: rev, Key: "/a/"}, {Rev: rev, Key: "/b/"}}
		if !slices.Equal(got[:2], want) {
			t.Errorf("changes of the transaction = %+v, want %+v", got[:2], want)
		}
		if got[2].Key != "/before/" || got[2].Rev <= rev {
			t.Errorf("change of the delete = %+v, want /before/ after revision %d", got[2], rev)
		}
	}},
	{"every watcher hears every change", func(t *testing.T, open func() Storage) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		writer, other := open(), open().(Watchable)
		feeds := []<-chan Change{writer.(Watchable).Watch(ctx), writer.(Watchable).Watch(ctx), other.Watch(ctx)}
		mustPut(t, writer, "/a/", `{}`)
		for i, feed := range feeds {
			if c := receive(t, feed, 1)[0]; c.Key != "/a/" {
				t.Errorf("watcher %d: change = %+v, want /a/", i, c)
			}
		}
	}},
	{"is healthy while its feed keeps up", func(t *testing.T, open func() Storage) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := open()
		changes := s.(Watchable).Watch(ctx)
		mustPut(t, s, "/a/", `{}`)
		receive(t, changes, 1)
		if hr, ok := s.(HealthReporter); ok {
			if err := hr.Health(); err != nil {
				t.Errorf("Health = %v", err)
			}
		}
	}},
	{"stops when its context is canceled", func(t *testing.T, open func() Storage) {
		ctx, cancel := context.WithCancel(context.Background())
		changes := open().(Watchable).Watch(ctx)
		cancel()
		expectClosed(t, changes)
	}},
	{"stops when the storage is closed", func(t *testing.T, open func() Storage) {
		s := open()
		changes := s.(Watchable).Watch(context.Background())
		if err := s.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		expectClosed(t, changes)
	}},
}

func TestWatchContract(t *testing.T) {
	for name, prepare := range sharedBackends() {
		t.Run(name, func(t *testing.T) {
			for _, c := range watchContract {
				t.Run(c.name, func(t *testing.T) { c.run(t, prepare(t)) })
			}
		})
	}
}

// resumableContract is what every backend that several servers can share must
// do when it is Resumable. open opens another server's storage over the same
// data. Writes to other data may move the revision on at any time: etcd
// counts those of the whole cluster, which other tests share.
var resumableContract = []struct {
	name string
	run  func(t *testing.T, open func() Resumable)
}{
	{"feeds whole revisions, from where it starts", func(t *testing.T, open func() Resumable) {
		ctx := context.Background()
		writer, watcher := open(), open()
		mustPut(t, writer, "/before/", `{}`)
		began := versionOf(t, writer, "/before/")

		feed := newRevisionFeed(t, watcher)
		if feed.at < began {
			t.Errorf("the feed starts at %d, before the revision %d committed earlier", feed.at, began)
		}
		if err := writer.(Transactional).Txn(ctx, nil, []Op{put("/a/", `{}`), put("/b/", `{}`), put("/_realm/note/", `{}`)}); err != nil {
			t.Fatal(err)
		}
		mustPut(t, writer, "/a/", `{"rules":{}}`)
		if err := writer.Delete(ctx, "/before/"); err != nil {
			t.Fatal(err)
		}
		feed.expect("/_realm/note/", "/a/", "/b/")
		if want := versionOf(t, writer, "/b/"); feed.at != want {
			t.Errorf("the transaction was reported at revision %d, want %d", feed.at, want)
		}
		feed.expect("/a/")
		if want := versionOf(t, writer, "/a/"); feed.at != want {
			t.Errorf("the write was reported at revision %d, want %d", feed.at, want)
		}
		feed.expect("/before/")
	}},
	{"a write of the root is a change like any other", func(t *testing.T, open func() Resumable) {
		s := open()
		feed := newRevisionFeed(t, s)
		mustPut(t, s, "/", `{}`)
		feed.expect("/")
	}},
	{"its feed reaches the head another server reads", func(t *testing.T, open func() Resumable) {
		ctx := context.Background()
		writer, reader := open(), open()
		feed := newRevisionFeed(t, reader)
		for i := range 3 {
			mustPut(t, writer, "/a/", strconv.Itoa(i))
			head, err := reader.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v := versionOf(t, writer, "/a/"); head < v {
				t.Errorf("Head = %d after a write at %d", head, v)
			}
			feed.reach(head)
		}
	}},
	{"stops when its context is canceled", func(t *testing.T, open func() Resumable) {
		ctx, cancel := context.WithCancel(context.Background())
		revisions := open().WatchRevisions(ctx)
		cancel()
		expectDrained(t, revisions)
	}},
	{"stops when the storage is closed", func(t *testing.T, open func() Resumable) {
		s := open()
		revisions := s.WatchRevisions(context.Background())
		if err := s.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		expectDrained(t, revisions)
	}},
	{"names what changed at, above, and below a path", func(t *testing.T, open func() Resumable) {
		ctx := context.Background()
		s := open()
		for _, p := range []string{"/", "/prod/", "/prod/a/", "/prod/a/x/", "/prod/ab/", "/prod/b/", "/staging/"} {
			mustPut(t, s, p, `{}`)
		}
		since := mustHead(t, s)
		remove := func(key string) {
			t.Helper()
			if err := s.Delete(ctx, key); err != nil {
				t.Fatalf("Delete %s: %v", key, err)
			}
		}
		if got := mustChangedSince(t, s, since, "/", 10); len(got.Keys) != 0 || got.TooMany || got.Unknown || got.Head < since {
			t.Fatalf("ChangedSince the head %d = %+v, want nothing changed", since, got)
		}

		mustPut(t, s, "/prod/a/x/", `{"rules":{}}`) // written again
		mustPut(t, s, "/prod/a/x/", `{}`)           // and again
		mustPut(t, s, "/prod/a/new/", `{}`)         // created
		remove("/prod/a/")                          // deleted
		mustPut(t, s, "/prod/a/brief/", `{}`)       // created, then deleted
		remove("/prod/a/brief/")
		remove("/prod/b/") // deleted, then created again
		mustPut(t, s, "/prod/b/", `{}`)
		mustPut(t, s, "/prod/ab/", `{"rules":{}}`) // a name that begins like another
		mustPut(t, s, "/staging/", `{"rules":{}}`)
		if err := s.(Transactional).Txn(ctx, nil, []Op{put("/_realm/history/prod/", `{}`), put("/prod/a/_realm/", `{}`)}); err != nil {
			t.Fatal(err)
		}

		below := []string{"/prod/a/", "/prod/a/_realm/", "/prod/a/brief/", "/prod/a/new/", "/prod/a/x/"}
		for _, tc := range []struct {
			root string
			want []string
		}{
			{"/prod/a/", below},
			{"/prod/a/x/", []string{"/prod/a/", "/prod/a/x/"}},
			{"/prod/a/x/none/", []string{"/prod/a/", "/prod/a/x/"}},
			{"/prod/b/", []string{"/prod/b/"}},
			{"/prod/", append([]string{"/prod/ab/", "/prod/b/"}, below...)},
			{"/", append([]string{"/prod/ab/", "/prod/b/", "/staging/"}, below...)},
			{"/none/", nil},
			// one path holds the other, but not at its start
			{"/x/", nil},
			{"/none/prod/a/", nil},
		} {
			got := mustChangedSince(t, s, since, tc.root, 100)
			slices.Sort(got.Keys)
			slices.Sort(tc.want)
			if got.TooMany || got.Unknown || got.Head <= since || !slices.Equal(got.Keys, tc.want) {
				t.Errorf("changed at %s since %d = %+v, want %q", tc.root, since, got, tc.want)
			}
		}

		// deleted chambers above the path count too
		since = mustHead(t, s)
		remove("/")
		remove("/prod/")
		got := mustChangedSince(t, s, since, "/prod/ab/", 10)
		slices.Sort(got.Keys)
		if want := []string{"/", "/prod/"}; got.Unknown || !slices.Equal(got.Keys, want) {
			t.Errorf("changed at /prod/ab/ since %d = %+v, want %q", since, got, want)
		}
	}},
	{"names no changes when there are more than the limit", func(t *testing.T, open func() Resumable) {
		ctx := context.Background()
		s := open()
		mustPut(t, s, "/", `{}`)
		for i := range 5 {
			mustPut(t, s, "/gone/"+strconv.Itoa(i)+"/", `{}`)
		}
		since := mustHead(t, s)
		for i := range 5 {
			mustPut(t, s, "/new/"+strconv.Itoa(i)+"/", `{}`)
			if err := s.Delete(ctx, "/gone/"+strconv.Itoa(i)+"/"); err != nil {
				t.Fatal(err)
			}
		}
		head := mustHead(t, s)
		for _, tc := range []struct {
			root    string
			changed int
		}{{"/new/", 5}, {"/gone/", 5}, {"/", 10}} {
			if got := mustChangedSince(t, s, since, tc.root, tc.changed); got.TooMany || got.Unknown || len(got.Keys) != tc.changed {
				t.Errorf("%d changes at %s with a limit of as many = %+v", tc.changed, tc.root, got)
			}
			if got := mustChangedSince(t, s, since, tc.root, tc.changed-1); !got.TooMany || got.Unknown || len(got.Keys) != 0 || got.Head < head {
				t.Errorf("%d changes at %s with a limit of one less = %+v, want too many, up to %d", tc.changed, tc.root, got, head)
			}
		}
	}},
	{"tells a revision it has not reached", func(t *testing.T, open func() Resumable) {
		s := open()
		mustPut(t, s, "/a/", `{}`)
		head := mustHead(t, s)
		for _, since := range []uint64{head + 1_000_000, math.MaxInt64, math.MaxUint64} {
			if got := mustChangedSince(t, s, since, "/", 10); got.Head < head || got.Head >= since || len(got.Keys) != 0 {
				t.Errorf("ChangedSince %d, past the head %d = %+v, want the head and no keys", since, head, got)
			}
		}
	}},
	{"agrees with the feed on what changed since every revision", func(t *testing.T, open func() Resumable) {
		ctx := context.Background()
		s := open()
		mustPut(t, s, "/", `{}`)
		feed := newRevisionFeed(t, s)
		paths := []string{"/", "/r/", "/r/a/", "/r/a/x/", "/r/a/y/", "/r/b/", "/r/ab/", "/o/", "/_realm/n/"}
		rnd := rand.New(rand.NewPCG(1, 2))
		type revision struct {
			rev  uint64
			keys []string
		}
		// log holds the revision the feed starts at, and then those of the
		// writes below, with the keys each changed
		log := []revision{{rev: feed.at}}
		for range 40 {
			keys := map[string]Op{}
			for range 1 + rnd.IntN(3) {
				p := paths[rnd.IntN(len(paths))]
				keys[p] = put(p, `{}`)
				if versionOf(t, s, p) != 0 && rnd.IntN(2) == 0 {
					keys[p] = Op{Key: p}
				}
			}
			names := slices.Sorted(maps.Keys(keys))
			if err := s.(Transactional).Txn(ctx, nil, slices.Collect(maps.Values(keys))); err != nil {
				t.Fatal(err)
			}
			feed.expect(names...)
			log = append(log, revision{feed.at, names})
		}

		var wg sync.WaitGroup
		for i, from := range log {
			for _, root := range []string{"/r/", "/r/a/", "/"} {
				wg.Go(func() {
					want := map[string]bool{}
					for _, r := range log[i+1:] {
						for _, k := range r.keys {
							if !IsReservedPath(k) && (strings.HasPrefix(k, root) || strings.HasPrefix(root, k)) {
								want[k] = true
							}
						}
					}
					got, err := s.ChangedSince(ctx, from.rev, root, 100)
					slices.Sort(got.Keys)
					if keys := slices.Sorted(maps.Keys(want)); err != nil || got.TooMany || got.Unknown || got.Head < log[len(log)-1].rev || !slices.Equal(got.Keys, keys) {
						t.Errorf("changed at %s since %d = %+v, %v; want %q", root, from.rev, got, err, keys)
					}
				})
			}
		}
		wg.Wait()
	}},
	{"refuses an invalid path", func(t *testing.T, open func() Resumable) {
		if _, err := open().ChangedSince(context.Background(), 0, "/a/../b/", 10); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ChangedSince of a parent reference = %v, want ErrInvalidPath", err)
		}
	}},
}

func TestResumableContract(t *testing.T) {
	for name, prepare := range sharedBackends() {
		t.Run(name, func(t *testing.T) {
			for _, c := range resumableContract {
				t.Run(c.name, func(t *testing.T) {
					open := prepare(t)
					c.run(t, func() Resumable {
						s, ok := History(open())
						if !ok {
							t.Skipf("%s is not Resumable", name)
						}
						return s
					})
				})
			}
		})
	}
}

// revisionFeed reads what a WatchRevisions reports, holding it to revisions
// that never go back.
type revisionFeed struct {
	t         *testing.T
	revisions <-chan Revision
	// at is the latest revision reported.
	at uint64
}

// newRevisionFeed starts a WatchRevisions of s, until the test ends, and
// reads where it starts.
func newRevisionFeed(t *testing.T, s Resumable) *revisionFeed {
	t.Helper()
	f := &revisionFeed{t: t, revisions: s.WatchRevisions(t.Context())}
	if r := f.next(); len(r.Keys) != 0 {
		t.Fatalf("the feed starts with %+v, want a revision without keys", r)
	}
	return f
}

func (f *revisionFeed) next() Revision {
	f.t.Helper()
	select {
	case r, ok := <-f.revisions:
		if !ok {
			f.t.Fatal("the feed closed")
		}
		if r.Missed {
			f.t.Fatalf("the feed says it missed changes: %+v", r)
		}
		if r.Rev < f.at || (r.Rev == f.at && len(r.Keys) != 0) {
			f.t.Fatalf("the feed reports %+v after revision %d", r, f.at)
		}
		f.at = r.Rev
		return r
	case <-time.After(changeWithin):
		f.t.Fatalf("nothing within %v, after revision %d", changeWithin, f.at)
		return Revision{}
	}
}

// expect fails the test unless the next revision with changes holds keys,
// given sorted.
func (f *revisionFeed) expect(keys ...string) {
	f.t.Helper()
	for {
		r := f.next()
		if len(r.Keys) == 0 {
			continue // it only says how far the feed has heard
		}
		got := slices.Sorted(slices.Values(r.Keys))
		if !slices.Equal(got, keys) {
			f.t.Fatalf("revision %d changed %q, want %q", r.Rev, got, keys)
		}
		return
	}
}

// reach reads until the feed has reported rev.
func (f *revisionFeed) reach(rev uint64) {
	f.t.Helper()
	for f.at < rev {
		f.next()
	}
}

func mustHead(t *testing.T, s Resumable) uint64 {
	t.Helper()
	head, err := s.Head(context.Background())
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	return head
}

func mustChangedSince(t *testing.T, s Resumable, rev uint64, root string, limit int) Changes {
	t.Helper()
	c, err := s.ChangedSince(context.Background(), rev, root, limit)
	if err != nil {
		t.Fatalf("ChangedSince %d at %s: %v", rev, root, err)
	}
	return c
}

// expectDrained fails the test unless revisions closes promptly, once what
// it had buffered is read.
func expectDrained(t *testing.T, revisions <-chan Revision) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case r, ok := <-revisions:
			if !ok {
				return
			}
			if len(r.Keys) != 0 || r.Missed {
				t.Fatalf("unexpected %+v, want the feed closed", r)
			}
		case <-timeout:
			t.Fatal("the feed did not close")
		}
	}
}

func TestCacheableRefusesSharedBackends(t *testing.T) {
	for _, name := range []string{"postgres", "etcd"} {
		if _, ok := StorageOptions[name]; !ok {
			t.Fatalf("%s is not a storage type", name)
		}
		if _, err := NewCacheableStorageWithConf(map[string]string{"source": name}); err == nil {
			t.Errorf("expected an error for a %s cacheable source", name)
		}
	}
}

func put(key, value string) Op {
	return Op{Key: key, Value: json.RawMessage(value)}
}

func mustPut(t *testing.T, s Storage, key, value string) {
	t.Helper()
	if err := s.Put(context.Background(), StorageEntry{Key: key, Value: json.RawMessage(value)}); err != nil {
		t.Fatalf("Put %s: %v", key, err)
	}
}

// versionOf returns the version of the entry at key, or 0 when there is none.
func versionOf(t *testing.T, s Storage, key string) uint64 {
	t.Helper()
	e, err := s.Get(context.Background(), key)
	if isNotFound(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	return e.Version
}

// valueOf returns the value of the entry at key, failing the test when there
// is none.
func valueOf(t *testing.T, s Storage, key string) string {
	t.Helper()
	e, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	return string(e.Value)
}

// receive returns the next n changes, failing the test if any takes longer
// than changeWithin to arrive.
func receive(t *testing.T, changes <-chan Change, n int) []Change {
	t.Helper()
	out := make([]Change, 0, n)
	for len(out) < n {
		select {
		case c, ok := <-changes:
			if !ok {
				t.Fatalf("the feed closed after %d of %d changes: %+v", len(out), n, out)
			}
			out = append(out, c)
		case <-time.After(changeWithin):
			t.Fatalf("got %d of %d changes within %v: %+v", len(out), n, changeWithin, out)
		}
	}
	return out
}

// expectClosed fails the test unless changes closes promptly, reporting no
// further change.
func expectClosed(t *testing.T, changes <-chan Change) {
	t.Helper()
	select {
	case c, ok := <-changes:
		if ok {
			t.Fatalf("unexpected change %+v, want the feed closed", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the feed did not close")
	}
}
