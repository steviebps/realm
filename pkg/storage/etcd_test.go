package storage

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newEtcd(t *testing.T, conf map[string]string) *EtcdStorage {
	t.Helper()
	s, err := NewEtcdStorage(conf)
	if err != nil {
		t.Fatalf("NewEtcdStorage: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s.(*EtcdStorage)
}

func TestEtcdOptions(t *testing.T) {
	for name, conf := range map[string]map[string]string{
		"no endpoints":              {},
		"blank endpoints":           {"endpoints": " , "},
		"parent reference":          {"endpoints": "127.0.0.1:1", "prefix": "/a/../b"},
		"certificate without a key": {"endpoints": "127.0.0.1:1", "cert_file": "client.pem"},
		"missing CA file":           {"endpoints": "127.0.0.1:1", "ca_file": "/nonexistent/ca.pem"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewEtcdStorage(conf); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestEtcdUnreachable(t *testing.T) {
	old := etcdTimeout
	etcdTimeout = 500 * time.Millisecond
	t.Cleanup(func() { etcdTimeout = old })
	// nothing listens on port 1
	_, err := NewEtcdStorage(map[string]string{"endpoints": "127.0.0.1:1"})
	if err == nil || !strings.Contains(err.Error(), "could not reach etcd") {
		t.Errorf("NewEtcdStorage = %v, want an error saying etcd is unreachable", err)
	}
}

func TestEtcdMinVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		etcd fakeEtcd
		want string // in the error, "" for none
	}{
		{"older", fakeEtcd{version: "3.5.17"}, "etcd runs version 3.5.17, and realm needs 3.5.18 or later"},
		{"of an older minor version", fakeEtcd{version: "3.4.42"}, "etcd runs version 3.4.42"},
		{"the oldest that will do", fakeEtcd{version: "3.5.18"}, ""},
		{"newer", fakeEtcd{version: "3.10.0"}, ""},
		{"tells only root", fakeEtcd{statusErr: rpctypes.ErrGRPCPermissionDenied}, ""},
		{"fails to say", fakeEtcd{statusErr: rpctypes.ErrGRPCCorrupt}, "could not ask etcd for its version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == "" {
				tc.etcd.open(t)
				return
			}
			_, err := NewEtcdStorage(map[string]string{"endpoints": tc.etcd.serve(t)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("NewEtcdStorage = %v, want an error that says %q", err, tc.want)
			}
		})
	}
}

// TestEtcdListPages lists more children than fit in one page, each with
// entries beneath it, and keys just outside the listed prefix.
func TestEtcdListPages(t *testing.T) {
	old := etcdListPage
	etcdListPage = 3
	t.Cleanup(func() { etcdListPage = old })

	ctx := context.Background()
	s := newEtcd(t, etcdtest.Options(t))
	want := []string{"."}
	mustPut(t, s, "/p/", `{}`)
	for i := range 7 {
		child := "c" + strconv.Itoa(i)
		want = append(want, child+"/")
		for _, k := range []string{"/p/" + child + "/", "/p/" + child + "/x/", "/p/" + child + "/x/y/", "/p/" + child + "/z/"} {
			mustPut(t, s, k, `{}`)
		}
	}
	// a sibling whose name extends the prefix's, and a child's name with a
	// byte below "/"
	mustPut(t, s, "/p0/", `{}`)
	mustPut(t, s, "/p/c-/", `{}`)
	want = append(want, "c-/")
	slices.Sort(want)

	got, err := s.List(ctx, "/p/")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("List(/p/) = %v, want %v", got, want)
	}
	if got, err := s.List(ctx, "/missing/"); err != nil || len(got) != 0 {
		t.Errorf("List(/missing/) = %v, %v; want nothing", got, err)
	}
}

// TestEtcdPrefixesAreSeparate checks that two installations sharing a
// cluster under different prefixes, one extending the other's name, see only
// their own entries and changes.
func TestEtcdPrefixesAreSeparate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conf := etcdtest.Options(t)
	a := newEtcd(t, conf)
	other := map[string]string{"endpoints": conf["endpoints"], "prefix": conf["prefix"] + "x"}
	b := newEtcd(t, other)
	t.Cleanup(func() {
		_, _ = b.client.Delete(context.Background(), other["prefix"]+"/", clientv3.WithPrefix())
	})

	changes := a.Watch(ctx)
	mustPut(t, b, "/shared/", `"b"`)
	mustPut(t, a, "/shared/", `"a"`)
	if got := valueOf(t, a, "/shared/"); got != `"a"` {
		t.Errorf("a's /shared/ = %s", got)
	}
	if got := valueOf(t, b, "/shared/"); got != `"b"` {
		t.Errorf("b's /shared/ = %s", got)
	}
	if names, err := a.List(ctx, "/"); err != nil || !slices.Equal(names, []string{"shared/"}) {
		t.Errorf("a's List(/) = %v, %v", names, err)
	}
	if c := receive(t, changes, 1)[0]; c.Key != "/shared/" || c.Rev != versionOf(t, a, "/shared/") {
		t.Errorf("a's change = %+v, want only its own write", c)
	}
}

func TestEtcdTxnTooLarge(t *testing.T) {
	s := newEtcd(t, etcdtest.Options(t))
	ops := make([]Op, 0, 1000)
	for i := range cap(ops) {
		ops = append(ops, put("/k"+strconv.Itoa(i)+"/", `{}`))
	}
	err := s.Txn(context.Background(), nil, ops)
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, rpctypes.ErrTooManyOps) || !strings.Contains(err.Error(), "--max-txn-ops") {
		t.Fatalf("Txn with 1000 ops = %v, want ErrTooLarge naming --max-txn-ops", err)
	}
	if _, err := s.Get(context.Background(), "/k0/"); !isNotFound(err) {
		t.Errorf("Get(/k0/) = %v, want NotFoundError", err)
	}
}

// TestEtcdRequestTooLarge checks that a change over what the client may send
// is refused as one over the cluster's own limit is.
func TestEtcdRequestTooLarge(t *testing.T) {
	s := newEtcd(t, etcdtest.Options(t))
	for _, size := range []int{1600 << 10, 2100 << 10} {
		e := StorageEntry{Key: "/a/", Value: []byte(`"` + strings.Repeat("x", size) + `"`)}
		for name, err := range map[string]error{
			"Put": s.Put(t.Context(), e),
			"Txn": s.Txn(t.Context(), nil, []Op{put(e.Key, string(e.Value))}),
		} {
			if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "--max-request-bytes") {
				t.Errorf("%s of %d KiB = %v, want ErrTooLarge naming --max-request-bytes", name, size>>10, err)
			}
		}
	}
}

// TestEtcdLimitError checks which errors of etcd's say that a change is too
// large: a full database has the same gRPC code as a request over the limit.
func TestEtcdLimitError(t *testing.T) {
	for _, tt := range []struct {
		err      error
		tooLarge bool
	}{
		{status.Error(codes.ResourceExhausted, "trying to send message larger than max (2150436 vs. 2097152)"), true},
		{rpctypes.ErrRequestTooLarge, true},
		{rpctypes.ErrNoSpace, false},
		{rpctypes.ErrTooManyRequests, false},
		{context.DeadlineExceeded, false},
	} {
		if err := etcdLimitError(tt.err, 1); errors.Is(err, ErrTooLarge) != tt.tooLarge || !errors.Is(err, tt.err) {
			t.Errorf("etcdLimitError(%v) = %v, want ErrTooLarge: %v", tt.err, err, tt.tooLarge)
		}
	}
}

// compactOldest has the cluster, which holds a write, forget its first
// revision and no later one: compaction reaches every prefix, and the tests
// that other packages run beside these need the recent history.
func compactOldest(t *testing.T, s *EtcdStorage) {
	t.Helper()
	if _, err := s.client.Compact(context.Background(), 2); err != nil && !errors.Is(err, rpctypes.ErrCompacted) {
		t.Fatal(err)
	}
}

// TestEtcdWatchAfterCompaction checks that a watch whose next revision was
// compacted away reports a change to "/", then carries on.
func TestEtcdWatchAfterCompaction(t *testing.T) {
	ctx := context.Background()
	s := newEtcd(t, etcdtest.Options(t))

	out := make(chan Change, 8)
	// it has yet to see the cluster's first revision
	w := &etcdWatcher{s: s, fw: &feedWatch{send: sendTo(out, changesOf)}}
	mustPut(t, s, "/a/", `1`)
	mustPut(t, s, "/a/", `2`)
	head := versionOf(t, s, "/a/")
	compactOldest(t, s)

	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := w.run(wctx); !errors.Is(err, rpctypes.ErrCompacted) || !w.lost {
		t.Fatalf("watch = %v (lost %v), want ErrCompacted with changes lost", err, w.lost)
	}
	done := make(chan error, 1)
	go func() { done <- w.run(wctx) }()
	if c := <-out; c.Key != "/" || c.Rev < head {
		t.Errorf("change = %+v, want a change to / at revision %d or later", c, head)
	}
	mustPut(t, s, "/b/", `1`)
	if c := receive(t, out, 1)[0]; c.Key != "/b/" {
		t.Errorf("change after recovering = %+v, want /b/", c)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("watch after cancel = %v, want context.Canceled", err)
	}
}

// TestEtcdHeadHastensFeed checks that asking for the head, or for what
// changed, has the feed report that it has everything up to there at once,
// when only another prefix's writes moved the cluster on: etcd sends the
// feed nothing for those.
func TestEtcdHeadHastensFeed(t *testing.T) {
	old := etcdProgressInterval
	etcdProgressInterval = time.Hour // so that only the question can prompt the feed
	t.Cleanup(func() { etcdProgressInterval = old })

	s, other := newEtcd(t, etcdtest.Options(t)), newEtcd(t, etcdtest.Options(t))
	feed := newRevisionFeed(t, s)
	for range 3 {
		mustPut(t, other, "/elsewhere/", `{}`)
		feed.reach(mustHead(t, s))
		mustPut(t, other, "/elsewhere/", `{}`)
		feed.reach(mustChangedSince(t, s, feed.at, "/", 10).Head)
	}
}

// TestEtcdChangedSinceWithoutHistory checks that ChangedSince says it cannot
// tell what changed once etcd has compacted the history it needs.
func TestEtcdChangedSinceWithoutHistory(t *testing.T) {
	s := newEtcd(t, etcdtest.Options(t))
	mustPut(t, s, "/a/", `1`)
	since := versionOf(t, s, "/a/")
	mustPut(t, s, "/b/", `1`)
	head := versionOf(t, s, "/b/")

	compactOldest(t, s)
	if got := mustChangedSince(t, s, 0, "/", 10); !got.Unknown || got.Head < head || len(got.Keys) != 0 {
		t.Errorf("ChangedSince a revision before the history = %+v, want unknown up to %d", got, head)
	}
	if got := mustChangedSince(t, s, since, "/", 10); got.Unknown || !slices.Equal(got.Keys, []string{"/b/"}) {
		t.Errorf("ChangedSince a revision within the history = %+v, want /b/", got)
	}
}

// TestEtcdChangedSinceLargeWrites checks that ChangedSince names what changed
// when the chambers written since hold more, together, than a message of
// gRPC's may by default (4 MiB).
func TestEtcdChangedSinceLargeWrites(t *testing.T) {
	s := newEtcd(t, etcdtest.Options(t))
	since := mustHead(t, s)
	want := []string{"/a/", "/b/", "/c/", "/d/", "/e/"}
	for _, p := range want {
		mustPut(t, s, p, `"`+strings.Repeat("x", 1<<20)+`"`)
	}
	got := mustChangedSince(t, s, since, "/", 10)
	if slices.Sort(got.Keys); !slices.Equal(got.Keys, want) {
		t.Errorf("ChangedSince = %+v, want %q", got, want)
	}
}

// TestEtcdWatchAfterRewind checks that a watch that finds the cluster's
// revision below the one it confirmed, as after a restore from an older
// backup, reports a change to "/" and watches from the cluster's revision.
func TestEtcdWatchAfterRewind(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldInterval, oldRetry := etcdProgressInterval, etcdRetryInterval
	etcdProgressInterval, etcdRetryInterval = 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { etcdProgressInterval, etcdRetryInterval = oldInterval, oldRetry })

	s := newEtcd(t, etcdtest.Options(t))
	changes := s.Watch(ctx)
	for _, w := range etcdWatchers(s) {
		// as if the watch had seen revisions the cluster no longer has
		w.confirmed.Store(1 << 40)
	}

	if c := receive(t, changes, 1)[0]; c.Key != "/" || c.Rev >= 1<<40 {
		t.Fatalf("change = %+v, want a change to / at the cluster's revision", c)
	}
	mustPut(t, s, "/after/", `{}`)
	if c := receive(t, changes, 1)[0]; c.Key != "/after/" {
		t.Errorf("change after the rewind = %+v, want /after/", c)
	}
}

// TestEtcdWatchUnderWritesSeesNoRewind probes often while another server
// writes: the cluster's revision moving past the one read must never look
// like it went back, and every change must be reported once.
func TestEtcdWatchUnderWritesSeesNoRewind(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldInterval := etcdProgressInterval
	etcdProgressInterval = 2 * time.Millisecond
	t.Cleanup(func() { etcdProgressInterval = oldInterval })

	conf := etcdtest.Options(t)
	watcher, writer := newEtcd(t, conf), newEtcd(t, conf)
	changes := watcher.Watch(ctx)
	const n = 300
	wrote := make(chan error, 1)
	go func() {
		for i := range n {
			if err := writer.Put(ctx, StorageEntry{Key: "/k" + strconv.Itoa(i) + "/", Value: []byte(`{}`)}); err != nil {
				wrote <- err
				return
			}
		}
		wrote <- nil
	}()
	for i, c := range receive(t, changes, n) {
		if want := "/k" + strconv.Itoa(i) + "/"; c.Key != want {
			t.Fatalf("change %d = %+v, want %s", i, c, want)
		}
	}
	// The watch can report the last write before its Put returns, and
	// returning cancels ctx: wait for the writer first.
	if err := <-wrote; err != nil {
		t.Fatalf("Put: %v", err)
	}
}

// TestEtcdHealth checks that Health stays good while the cluster is quiet or
// busy with other keys, fails once the feed cannot reach the cluster, and
// recovers when it can again.
func TestEtcdHealth(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldInterval, oldStale, oldTimeout := etcdProgressInterval, etcdFeedStaleAfter, etcdTimeout
	etcdProgressInterval, etcdFeedStaleAfter, etcdTimeout = 50*time.Millisecond, time.Second, 500*time.Millisecond
	t.Cleanup(func() { etcdProgressInterval, etcdFeedStaleAfter, etcdTimeout = oldInterval, oldStale, oldTimeout })

	conf := etcdtest.Options(t)
	px := newStallProxy(t, hostOf(t, strings.Split(conf["endpoints"], ",")[0]))
	conf["endpoints"] = "http://" + px.ln.Addr().String()
	s := newEtcd(t, conf)
	_ = s.Watch(ctx)
	w := etcdWatchers(s)[0]

	// quiet: nothing was committed past what the feed has
	time.Sleep(2 * etcdFeedStaleAfter) //sleepcheck:allow a real etcd is on the real clock: this lets the staleness window pass, and waits for nothing
	if err := s.Health(); err != nil {
		t.Fatalf("Health of a quiet feed = %v", err)
	}

	// a write under another prefix advances the cluster's revision but sends
	// this feed no change: etcd must confirm the feed has it all
	other := newEtcd(t, etcdtest.Options(t))
	mustPut(t, other, "/elsewhere/", `{}`)
	rev, wrote := versionOf(t, other, "/elsewhere/"), time.Now()
	//sleepcheck:allow a real etcd reports no event: the deadline decides, not the pause between polls
	eventually(t, 2*time.Second, "the feed confirmed past another prefix's write", func() bool {
		return w.confirmed.Load() >= rev && w.fw.caughtUpAt.Load() > wrote.UnixNano()
	})

	px.stall(true)
	//sleepcheck:allow a real etcd reports no event: the deadline decides, not the pause between polls
	eventually(t, 5*time.Second, "Health failing while etcd is unreachable", func() bool { return s.Health() != nil })
	px.resume()
	//sleepcheck:allow a real etcd reports no event: the deadline decides, not the pause between polls
	eventually(t, 20*time.Second, "Health recovering", func() bool { return s.Health() == nil })

	// and the feed still reports changes
	changes := s.Watch(ctx)
	mustPut(t, s, "/after/", `{}`)
	if c := receive(t, changes, 1)[0]; c.Key != "/after/" {
		t.Errorf("change after recovering = %+v, want /after/", c)
	}
}

// etcdWatchers returns the sessions of s's running Watches.
func etcdWatchers(s *EtcdStorage) []*etcdWatcher {
	s.feed.mu.Lock()
	defer s.feed.mu.Unlock()
	var ws []*etcdWatcher
	for fw := range s.feed.watches {
		ws = append(ws, fw.session.(*etcdWatcher))
	}
	return ws
}
