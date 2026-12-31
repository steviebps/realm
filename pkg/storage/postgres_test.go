package storage

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/steviebps/realm/pkg/storage/pgtest"
)

// newPostgres opens the database at url, with the options of each of more,
// and closes it when the test ends.
func newPostgres(t *testing.T, url string, more ...map[string]string) *PostgresStorage {
	t.Helper()
	conf := map[string]string{"url": url}
	for _, m := range more {
		maps.Copy(conf, m)
	}
	s, err := NewPostgresStorage(conf)
	if err != nil {
		t.Fatalf("NewPostgresStorage: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s.(*PostgresStorage)
}

func TestPostgresConfig(t *testing.T) {
	const url = "postgres://realm@db/realm"
	defaultConns := int32(max(4, runtime.NumCPU()))
	tests := []struct {
		name    string
		conf    map[string]string
		env     string
		timeout time.Duration
		conns   int32
	}{
		{"by default", map[string]string{"url": url}, "", 5 * time.Second, defaultConns},
		{"connect_timeout", map[string]string{"url": url + "?connect_timeout=20"}, "", 20 * time.Second, defaultConns},
		{"PGCONNECT_TIMEOUT", map[string]string{"url": url}, "3", 3 * time.Second, defaultConns},
		{"connect_timeout of 0", map[string]string{"url": url + "?connect_timeout=0"}, "", 5 * time.Second, defaultConns},
		{"pool_max_conns", map[string]string{"url": url + "?pool_max_conns=7"}, "", 5 * time.Second, 7},
		{"max_conns over pool_max_conns", map[string]string{"url": url + "?pool_max_conns=7", "max_conns": "2"}, "", 5 * time.Second, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PGCONNECT_TIMEOUT", tt.env)
			cfg, err := postgresConfig(tt.conf)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.ConnConfig.ConnectTimeout; got != tt.timeout {
				t.Errorf("ConnectTimeout = %v, want %v", got, tt.timeout)
			}
			if cfg.MaxConns != tt.conns {
				t.Errorf("MaxConns = %d, want %d", cfg.MaxConns, tt.conns)
			}
		})
	}
}

// TestPostgresStorage covers what the shared backend tests (which include
// postgres when it is configured) do not: versions, exact bytes, and listing.
func TestPostgresStorage(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t))

	for _, k := range []string{"/", "/a/", "/a/b/", "/a/b/c/", "/a/d/", "/x/"} {
		if err := s.Put(ctx, StorageEntry{Key: k, Value: json.RawMessage(`{"k":"` + k + `"}`)}); err != nil {
			t.Fatalf("Put %s: %v", k, err)
		}
	}

	// values are stored byte for byte (ETags hash them)
	raw := json.RawMessage(`{ "spaced":  true ,"b":1}`)
	if err := s.Put(ctx, StorageEntry{Key: "/a/", Value: raw}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "/a")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Value) != string(raw) {
		t.Errorf("Get = %s, want %s", got.Value, raw)
	}
	if got.Version != 7 {
		t.Errorf("Version = %d, want 7 (the seventh write)", got.Version)
	}

	for prefix, want := range map[string][]string{
		"/":   {".", "a/", "x/"},
		"/q/": {},
	} {
		names, err := s.List(ctx, prefix)
		if err != nil {
			t.Fatalf("List %s: %v", prefix, err)
		}
		if !slices.Equal(names, want) {
			t.Errorf("List(%s) = %v, want %v", prefix, names, want)
		}
	}
}

// TestPostgresRevisionsAreContiguous checks that every committed write takes
// the next revision and nothing else takes one, which the change feed relies
// on to notice pruned change records (the shared contract only requires
// revisions to increase).
func TestPostgresRevisionsAreContiguous(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t))

	if err := s.Txn(ctx, []Check{{Key: "/a/"}}, []Op{put("/a/", `1`), put("/b/", `2`)}); err != nil {
		t.Fatalf("Txn create: %v", err)
	}
	if v := versionOf(t, s, "/b/"); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
	// neither a failed check nor checks alone take a revision
	if err := s.Txn(ctx, []Check{{Key: "/a/"}}, []Op{put("/a/", `3`)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("Txn with stale check: expected ErrConflict, got %v", err)
	}
	if err := s.Txn(ctx, []Check{{Key: "/b/", Version: 1}}, nil); err != nil {
		t.Fatalf("check-only Txn: %v", err)
	}
	if err := s.Delete(ctx, "/a/"); err != nil {
		t.Fatal(err)
	}
	mustPut(t, s, "/c/", `4`)
	if v := versionOf(t, s, "/c/"); v != 3 {
		t.Errorf("version after a delete and a put = %d, want 3", v)
	}
}

// TestPostgresWatchReportsPrunedGap checks that a watcher that fell behind
// further than the retained change records reports a change to "/".
func TestPostgresWatchReportsPrunedGap(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t))

	out := make(chan Change, 8)
	w := &watcher{p: s, fw: &feedWatch{send: sendTo(out, changesOf)}}
	for i := range 3 {
		if err := s.Put(ctx, StorageEntry{Key: "/k" + strconv.Itoa(i) + "/", Value: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM realm_changes WHERE rev <= 2"); err != nil {
		t.Fatal(err)
	}

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := w.catchUp(ctx, conn.Conn()); err != nil {
		t.Fatal(err)
	}
	if c := <-out; c != (Change{Rev: 3, Key: "/"}) {
		t.Errorf("change = %+v, want a change to / at revision 3", c)
	}
	if w.last != 3 {
		t.Errorf("last = %d, want 3", w.last)
	}
}

// TestPostgresChangedSinceWithoutHistory checks that ChangedSince says it
// cannot tell what changed once the records it needs were pruned, or removed
// with the step docs/design/subtree.md gives for a restored database.
func TestPostgresChangedSinceWithoutHistory(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t))
	exec := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	unknown := func(since, head uint64) {
		t.Helper()
		if got := mustChangedSince(t, s, since, "/", 10); !got.Unknown || got.Head != head || len(got.Keys) != 0 {
			t.Errorf("ChangedSince %d = %+v, want unknown up to %d", since, got, head)
		}
	}
	for i := range 4 {
		mustPut(t, s, "/k"+strconv.Itoa(i)+"/", `{}`)
	}

	exec("DELETE FROM realm_changes WHERE rev <= 2")
	unknown(1, 4)
	if got := mustChangedSince(t, s, 2, "/", 10); got.Unknown || len(got.Keys) != 2 {
		t.Errorf("ChangedSince the last pruned revision = %+v, want the two after it", got)
	}

	exec("UPDATE realm_revision SET rev = rev + 1000000000")
	exec("DELETE FROM realm_changes")
	for since := range uint64(6) {
		unknown(since, 1000000004)
	}
	mustPut(t, s, "/new/", `{}`)
	for since := range uint64(6) {
		unknown(since, 1000000005)
	}
	if got := mustChangedSince(t, s, 1000000004, "/", 10); got.Unknown || !slices.Equal(got.Keys, []string{"/new/"}) {
		t.Errorf("ChangedSince the restored revision = %+v, want /new/", got)
	}
}

func isNotFound(err error) bool {
	var nf *NotFoundError
	return errors.As(err, &nf)
}

// TestPostgresScanHoldsNoConnection: a scan its caller has paused holds none
// of the pool's connections. The server writes a subtree to its client as it
// scans, so a client that stops reading would otherwise keep every other
// request from the database.
func TestPostgresScanHoldsNoConnection(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t), map[string]string{"max_conns": "1"})
	keys := []string{"/a/", "/a/b/", "/a/c/"}
	for _, k := range keys {
		if err := s.Put(ctx, StorageEntry{Key: k, Value: json.RawMessage(`{}`)}); err != nil {
			t.Fatalf("Put %s: %v", k, err)
		}
	}

	next, stop := iter.Pull2(s.Scan(ctx, "/a/"))
	defer stop()
	for i, k := range keys {
		if e, err, ok := next(); !ok || err != nil || e.Key != k {
			t.Fatalf("Scan entry %d = %v, %v, %v, want %s", i, e, err, ok, k)
		}
		// only ends a test that would otherwise wait for the scan's connection
		getCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := s.Get(getCtx, k)
		cancel()
		if err != nil {
			t.Fatalf("Get %s while the scan is paused after it: %v", k, err)
		}
	}
}

// TestPostgresScanPages: a scan yields every entry once, in order, however
// its pages are cut: by count, by size, or by both.
func TestPostgresScanPages(t *testing.T) {
	ctx := context.Background()
	s := newPostgres(t, pgtest.URL(t))
	var want []string
	for i := range 7 {
		k := "/a/" + strconv.Itoa(i) + "/"
		want = append(want, k)
		// 10 bytes each
		if err := s.Put(ctx, StorageEntry{Key: k, Value: json.RawMessage(`{"n":1234}`)}); err != nil {
			t.Fatalf("Put %s: %v", k, err)
		}
	}
	for _, tc := range []struct {
		name           string
		entries, bytes int
	}{
		{"one page", 256, 1 << 20},
		{"by count", 3, 1 << 20},
		{"by count, the last page full", 7, 1 << 20},
		{"by size", 256, 25},
		{"an entry larger than a page", 256, 1},
		{"by count and by size", 4, 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldEntries, oldBytes := postgresScanPage, postgresScanPageBytes
			postgresScanPage, postgresScanPageBytes = tc.entries, tc.bytes
			t.Cleanup(func() { postgresScanPage, postgresScanPageBytes = oldEntries, oldBytes })
			if got := keysOf(collectScan(t, s.Scan(ctx, "/a/"))); !slices.Equal(got, want) {
				t.Errorf("Scan = %v, want %v", got, want)
			}
		})
	}
}

// TestPostgresLockError checks what a change is refused with that needs more
// locks than the database holds. It does not fill the lock table of a real
// one, whose other clients would fail too.
func TestPostgresLockError(t *testing.T) {
	full := &pgconn.PgError{Code: "53200", Message: "out of shared memory"}
	if err := lockError(full, 15000); !errors.Is(err, ErrTooLarge) || !errors.Is(err, full) || !strings.Contains(err.Error(), "15000") || !strings.Contains(err.Error(), "max_locks_per_transaction") {
		t.Errorf("a full lock table: %v, want ErrTooLarge naming the locks and max_locks_per_transaction", err)
	}
	for _, tt := range []struct {
		err   error
		locks int
	}{
		{full, 3}, // others hold the locks, so trying again may work
		{&pgconn.PgError{Code: "40P01"}, 15000},
		{context.Canceled, 15000},
	} {
		if err := lockError(tt.err, tt.locks); err != tt.err {
			t.Errorf("lockError(%v, %d) = %v, want it as it was", tt.err, tt.locks, err)
		}
	}
}
