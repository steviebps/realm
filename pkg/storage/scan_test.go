package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/pkg/storage/etcdtest"
	"github.com/steviebps/realm/pkg/storage/pgtest"
	"github.com/steviebps/realm/utils"
)

// unscanned hides every capability of the storage it holds but Storage's
// methods, so subtree reads list and read it one level and one path at a
// time.
type unscanned struct{ Storage }

// scanTreeEntries is what every Scanner's tests write: chambers whose names sort
// around "/" ("-", ".", "0"), paths that only lead to chambers, realm's
// metadata in several spellings, and a chamber that cannot be parsed.
var scanTreeEntries = map[string]string{
	"/":                  `{"rules":{"k":{"type":"number","value":0},"root":{"type":"boolean","value":true}}}`,
	"/prod/":             `{"rules":{"k":{"type":"number","value":1}}}`,
	"/prod/us/":          `{"rules":{"k":{"type":"number","value":2}}}`,
	"/prod/us/canary/":   `{"rules":{"k":{"type":"number","value":3},"sealed":{"type":"string","value":"x","sealed":true}}}`,
	"/prod/eu/west/":     `{"rules":{"k":{"type":"number","value":4}}}`,
	"/production/":       `{"rules":{"k":{"type":"number","value":5}}}`,
	"/prod-eu/":          `{"rules":{"k":{"type":"number","value":6}}}`,
	"/prod.x/":           `{"rules":{"k":{"type":"number","value":7}}}`,
	"/prod0/":            `{"rules":{"k":{"type":"number","value":8}}}`,
	"/a/b/c/":            `{"rules":{"k":{"type":"number","value":9}}}`,
	"/a-b/":              `{"rules":{"k":{"type":"number","value":10}}}`,
	"/a/b0/":             `{"rules":{"k":{"type":"number","value":11}}}`,
	"/app/_realm/":       `{"rules":{"k":{"type":"number","value":12}}}`,
	"/broken/":           `nope`,
	"/broken/child/":     `{"rules":{"k":{"type":"number","value":13}}}`,
	"/_realm/":           `{}`,
	"/_realm/catalog/":   `{"tenant":{}}`,
	"/_realm/history/x/": `[]`,
	"/_REALM/keys/k/":    `{}`,
}

// scanPrefixes are the prefixes the Scanner tests read.
var scanPrefixes = []string{"/", "/prod/", "/prod", "/a/", "/a/b/", "/prod/us/canary/", "/nope/", "/broken/", "/_realm/"}

func newScanTree(t *testing.T, open func(t *testing.T) Scanner) Scanner {
	t.Helper()
	s := open(t)
	for _, key := range slices.Sorted(maps.Keys(scanTreeEntries)) {
		mustPut(t, s, key, scanTreeEntries[key])
	}
	return s
}

// collectScan returns what seq yields, failing the test on an error.
func collectScan[T any](t *testing.T, seq iter.Seq2[T, error]) []T {
	t.Helper()
	var out []T
	for v, err := range seq {
		if err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, v)
	}
	return out
}

// listAndGet returns what a Scan of prefix must yield: the entry at each path
// a level-by-level listing finds, as Get returns it.
func listAndGet(t *testing.T, s Storage, prefix string) []*StorageEntry {
	t.Helper()
	ctx := context.Background()
	paths, err := ListTree(ctx, unscanned{s}, canonicalChamberPath(prefix), 0)
	if err != nil {
		t.Fatalf("ListTree(%s): %v", prefix, err)
	}
	var out []*StorageEntry
	for _, p := range paths {
		e, err := s.Get(ctx, p)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			t.Fatalf("Get %s: %v", p, err)
		}
		out = append(out, &StorageEntry{Key: p, Value: e.Value, Version: e.Version})
	}
	return out
}

// TestScanMatchesListAndGet holds every Scanner to its contract: a Scan
// yields exactly the entries that listing each level and reading each path
// finds, in order, with the same values and versions, and ListTree and
// ReadTree answer the same with and without it.
func TestScanMatchesListAndGet(t *testing.T) {
	// several pages of etcd's and of postgres's, even for small prefixes
	oldScan, oldList := etcdScanPage, etcdListPage
	etcdScanPage, etcdListPage = 2, 3
	t.Cleanup(func() { etcdScanPage, etcdListPage = oldScan, oldList })
	oldPage, oldKeys := postgresScanPage, postgresScanKeysPage
	postgresScanPage, postgresScanKeysPage = 2, 3
	t.Cleanup(func() { postgresScanPage, postgresScanKeysPage = oldPage, oldKeys })

	for name, open := range scannerBackends() {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newScanTree(t, open)
			for _, prefix := range scanPrefixes {
				t.Run(prefix, func(t *testing.T) {
					want := listAndGet(t, s, prefix)
					got := collectScan(t, s.Scan(ctx, prefix))
					if len(got) != len(want) {
						t.Fatalf("Scan(%s) yielded %v, want %v", prefix, keysOf(got), keysOf(want))
					}
					for i := range got {
						if got[i].Key != want[i].Key || !bytes.Equal(got[i].Value, want[i].Value) || got[i].Version != want[i].Version {
							t.Errorf("Scan(%s) entry %d = %s %s v%d, want %s %s v%d", prefix, i, got[i].Key, got[i].Value, got[i].Version, want[i].Key, want[i].Value, want[i].Version)
						}
						if readsVersions(s) && got[i].Version == 0 {
							t.Errorf("Scan(%s) entry %s has no version", prefix, got[i].Key)
						}
					}
					if keys := collectScan(t, s.ScanKeys(ctx, prefix)); !slices.Equal(keys, keysOf(want)) {
						t.Errorf("ScanKeys(%s) = %v, want %v", prefix, keys, keysOf(want))
					}

					root := canonicalChamberPath(prefix)
					scanned, err := ListTree(ctx, s, root, 0)
					if err != nil {
						t.Fatal(err)
					}
					listed, err := ListTree(ctx, unscanned{s}, root, 0)
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(scanned, listed) {
						t.Fatalf("ListTree(%s) scanning = %v, listing = %v", root, scanned, listed)
					}
					testReadTreeMatches(t, s, root, scanned)
				})
			}
		})
	}
}

// testReadTreeMatches checks that ReadTree over s, which scans, yields the
// views it yields over s read one path at a time, which are those
// Chambers.View returns.
func testReadTreeMatches(t *testing.T, s Storage, root string, paths []string) {
	t.Helper()
	ctx := context.Background()
	scanning := NewChambers(s, true)
	reading := NewChambers(unscanned{s}, true)
	got := collectViews(t, scanning.ReadTree(ctx, paths))
	want := collectViews(t, reading.ReadTree(ctx, paths))
	if !slices.Equal(got, want) {
		t.Errorf("ReadTree(%s) scanning =\n  %q\nreading each path =\n  %q", root, got, want)
	}
	// and each view is what Get returns
	for v, err := range scanning.ReadTree(ctx, paths) {
		if err != nil {
			t.Fatalf("walk: %v", err)
		}
		if v.Path == root && !v.Stored {
			continue
		}
		e, err := scanning.View(ctx, v.Path)
		if err != nil {
			if v.Err == nil || v.Err.Error() != err.Error() {
				t.Errorf("%s: view error %v, Get error %v", v.Path, v.Err, err)
			}
			continue
		}
		if v.Revision != e.Version || readsVersions(s) && v.Revision == 0 {
			t.Errorf("%s: view revision %d, Get %d", v.Path, v.Revision, e.Version)
		}
	}
}

// collectViews describes each view a walk yields, failing the test on an
// error.
func collectViews(t *testing.T, views iter.Seq2[View, error]) []string {
	t.Helper()
	var out []string
	for v, err := range views {
		if err != nil {
			t.Fatalf("walk: %v", err)
		}
		desc := fmt.Sprintf("%s stored=%t rev=%d", v.Path, v.Stored, v.Revision)
		if v.Err != nil {
			desc += " error=" + v.Err.Error()
		} else {
			var buf bytes.Buffer
			if err := utils.WriteInterfaceWith(&buf, v.Chamber, false); err != nil {
				t.Fatal(err)
			}
			desc += " " + buf.String()
		}
		out = append(out, desc)
	}
	return out
}

// readsVersions reports whether s's reads carry versions: a Transactional
// backend's do, unless they may come from a copy (UpdateReader), as
// cacheable's do.
func readsVersions(s Storage) bool {
	_, txn := s.(Transactional)
	_, copied := s.(UpdateReader)
	return txn && !copied
}

func keysOf(entries []*StorageEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Key
	}
	return out
}

// TestScanContract holds every Scanner to the rest of its contract.
func TestScanContract(t *testing.T) {
	for name, open := range scannerBackends() {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newScanTree(t, open)

			t.Run("refuses invalid paths", func(t *testing.T) {
				for _, err := range s.Scan(ctx, "/a/../b/") {
					if !errors.Is(err, ErrInvalidPath) {
						t.Errorf("Scan(/a/../b/) = %v, want ErrInvalidPath", err)
					}
				}
				for _, err := range s.ScanKeys(ctx, "/a/../b/") {
					if !errors.Is(err, ErrInvalidPath) {
						t.Errorf("ScanKeys(/a/../b/) = %v, want ErrInvalidPath", err)
					}
				}
			})

			t.Run("an empty prefix yields nothing", func(t *testing.T) {
				if got := collectScan(t, s.Scan(ctx, "/nope/")); len(got) != 0 {
					t.Errorf("Scan(/nope/) = %v, want nothing", keysOf(got))
				}
			})

			t.Run("stopping early releases the scan", func(t *testing.T) {
				// more stopped scans than any pool has connections
				for range 50 {
					for _, err := range s.Scan(ctx, "/") {
						if err != nil {
							t.Fatalf("Scan(/): %v", err)
						}
						break
					}
					for _, err := range s.ScanKeys(ctx, "/") {
						if err != nil {
							t.Fatalf("ScanKeys(/): %v", err)
						}
						break
					}
				}
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if _, err := s.Get(rctx, "/prod/"); err != nil {
					t.Errorf("Get after stopped scans: %v", err)
				}
			})

			t.Run("the limit counts paths that lead to chambers", func(t *testing.T) {
				// /prod/ has /prod/eu/ (no chamber), /prod/eu/west/,
				// /prod/us/ and /prod/us/canary/ below it
				if _, err := ListTree(ctx, s, "/prod/", 4); err != nil {
					t.Errorf("four paths below /prod/ with a limit of four: %v", err)
				}
				if _, err := ListTree(ctx, s, "/prod/", 3); !errors.Is(err, ErrSubtreeTooLarge) {
					t.Errorf("four paths below /prod/ with a limit of three: %v, want ErrSubtreeTooLarge", err)
				}
			})
		})
	}
}

// TestGetInOrder holds the reads behind bucket scans to their contract.
func TestGetInOrder(t *testing.T) {
	keys := make([]string, 2*scanFetchWindow+5)
	for i := range keys {
		keys[i] = fmt.Sprintf("/k%03d/", i)
	}
	ctx := context.Background()

	t.Run("yields in key order, scanFetchWindow reads at a time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			cur, peak := 0, 0
			get := func(ctx context.Context, key string) (*StorageEntry, error) {
				mu.Lock()
				cur++
				peak = max(peak, cur)
				mu.Unlock()
				defer func() {
					mu.Lock()
					cur--
					mu.Unlock()
				}()
				// later keys finish first
				time.Sleep(time.Duration(len(keys)-slices.Index(keys, key)) * time.Millisecond)
				return &StorageEntry{Key: key}, nil
			}
			if got := keysOf(collectScan(t, getInOrder(ctx, keys, get))); !slices.Equal(got, keys) {
				t.Errorf("yielded %v, want %v", got, keys)
			}
			if peak != scanFetchWindow {
				t.Errorf("%d reads at once, want %d", peak, scanFetchWindow)
			}
		})
	})

	t.Run("skips keys not found, and ends at the first failure in key order", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			first, later := errors.New("first"), errors.New("later")
			get := func(ctx context.Context, key string) (*StorageEntry, error) {
				switch key {
				case keys[1]:
					return nil, &NotFoundError{key}
				case keys[3]:
					time.Sleep(time.Second)
					return nil, first
				case keys[5]:
					return nil, later
				}
				return &StorageEntry{Key: key}, nil
			}
			var got []string
			var err error
			for e, e2 := range getInOrder(ctx, keys, get) {
				if err = e2; err != nil {
					break
				}
				got = append(got, e.Key)
			}
			if want := []string{keys[0], keys[2]}; !slices.Equal(got, want) || !errors.Is(err, first) {
				t.Errorf("yielded %v, then %v; want %v, then %v", got, err, want, first)
			}
		})
	})

	t.Run("a slow read holds up none of the scanReadAhead keys after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			keys := make([]string, 2*scanReadAhead)
			for i := range keys {
				keys[i] = fmt.Sprintf("/k%03d/", i)
			}
			var mu sync.Mutex
			started := 0
			get := func(ctx context.Context, key string) (*StorageEntry, error) {
				mu.Lock()
				started++
				mu.Unlock()
				if key == keys[0] {
					time.Sleep(time.Second)
					mu.Lock()
					n := started
					mu.Unlock()
					if n != scanReadAhead {
						t.Errorf("%d reads started while the first was slow, want %d", n, scanReadAhead)
					}
				}
				return &StorageEntry{Key: key}, nil
			}
			if got := keysOf(collectScan(t, getInOrder(ctx, keys, get))); !slices.Equal(got, keys) {
				t.Errorf("yielded %v, want %v", got, keys)
			}
		})
	})

	t.Run("stopping early cancels the reads in flight and waits for them", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var started, canceled atomic.Int64
			get := func(ctx context.Context, key string) (*StorageEntry, error) {
				started.Add(1)
				if key == keys[0] {
					return &StorageEntry{Key: key}, nil
				}
				<-ctx.Done()
				canceled.Add(1)
				return nil, ctx.Err()
			}
			for _, err := range getInOrder(ctx, keys, get) {
				if err != nil {
					t.Fatalf("read of %s: %v", keys[0], err)
				}
				synctest.Wait() // until as many reads are in flight as may be
				break
			}
			if s, c := started.Load(), canceled.Load(); c < scanFetchWindow || s != c+1 {
				t.Errorf("%d reads started, %d canceled; want every one after the first, at least %d, canceled before getInOrder returns", s, c, scanFetchWindow)
			}
		})
	})

	t.Run("a context that ends while reads are ahead of the caller ends it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			get := func(_ context.Context, key string) (*StorageEntry, error) { return &StorageEntry{Key: key}, nil }
			var last error
			for _, err := range getInOrder(ctx, slices.Repeat(keys, 10), get) {
				if err == nil {
					synctest.Wait() // until it has read as far ahead as it does
					cancel()
				}
				last = err
			}
			if !errors.Is(last, context.Canceled) {
				t.Errorf("ended with %v, want %v", last, context.Canceled)
			}
		})
	})

	panics := []struct {
		name  string
		stops bool // whether the caller stops after the first key
		// get reads any key but the first, which is read at once
		get func(ctx context.Context, key string) (*StorageEntry, error)
	}{
		{"raises a read's panic in the caller, without yielding it", false, func(ctx context.Context, key string) (*StorageEntry, error) {
			if key == keys[1] {
				panic("boom")
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}},
		{"raises the panic of a read that outlives the caller's interest", true, func(ctx context.Context, key string) (*StorageEntry, error) {
			<-ctx.Done()
			if key == keys[1] {
				panic("boom")
			}
			return nil, ctx.Err()
		}},
	}
	for _, tt := range panics {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				get := func(ctx context.Context, key string) (*StorageEntry, error) {
					if key == keys[0] {
						return &StorageEntry{Key: key}, nil
					}
					return tt.get(ctx, key)
				}
				defer func() {
					if got := fmt.Sprint(recover()); !strings.Contains(got, "boom") || !strings.Contains(got, "scan_test.go") {
						t.Errorf("recovered %q, want the read's panic and where it was", got)
					}
				}()
				for _, err := range getInOrder(ctx, keys, get) {
					if err != nil {
						t.Errorf("yielded %v", err)
					}
					synctest.Wait() // until as many reads are in flight as may be
					if tt.stops {
						break
					}
				}
				t.Error("getInOrder returned, want the read's panic")
			})
		})
	}
}

// TestCacheableScansThroughItsCache verifies that cacheable is a Scanner
// exactly when its source is, and that its scans read through the cache, as
// every other read does: a scan of the source would bypass the cache and
// carry the versions it hides.
func TestCacheableScansThroughItsCache(t *testing.T) {
	sources := []struct {
		name string
		open func(t *testing.T) Storage
	}{
		{"boltdb", func(t *testing.T) Storage { return newBolt(t, t.TempDir()) }},
		{"memory bucket", func(t *testing.T) Storage { return newMemBucket("realm") }},
		{"file", newFileSource},
	}
	for _, src := range sources {
		t.Run(src.name, func(t *testing.T) {
			ctx := context.Background()
			source := src.open(t)
			c, cache := newCacheableOver(t, source)
			_, scans := source.(Scanner)
			_, txn := source.(Transactional)
			if _, ok := c.(Scanner); ok != scans {
				t.Fatalf("cacheable over %s: Scanner %t, want %t", src.name, ok, scans)
			}
			if _, ok := c.(Transactional); ok != txn {
				t.Fatalf("cacheable over %s: Transactional %t, want %t", src.name, ok, txn)
			}

			mustPut(t, c, "/a/", `{"rules":{}}`)
			mustPut(t, c, "/a/b/", `{"rules":{}}`)
			// /a/ is cached; a write that bypasses cacheable is not seen
			// until it drops the key
			_ = valueOf(t, c, "/a/")
			mustPut(t, source, "/a/", `{"rules":{"x":{"type":"boolean","value":true}}}`)

			inh := NewChambers(c, true)
			paths, err := ListTree(ctx, inh.Store(), "/a/", 0)
			if err != nil {
				t.Fatal(err)
			}
			for v, err := range inh.ReadTree(ctx, paths) {
				if err != nil || v.Revision != 0 {
					t.Errorf("%s: revision %d, error %v; want 0, nil (cacheable reads carry no version)", v.Path, v.Revision, err)
				}
				if v.Path == "/a/" && len(v.Chamber.Rules) != 0 {
					t.Errorf("/a/ = %v, want the cached chamber without rules", v.Chamber.Rules)
				}
			}
			sc, ok := c.(Scanner)
			if !ok {
				return
			}
			for e, err := range sc.Scan(ctx, "/a/") {
				if err != nil {
					t.Fatal(err)
				}
				if want := valueOf(t, c, e.Key); string(e.Value) != want || e.Version != 0 {
					t.Errorf("Scan yielded %s = %s v%d, want %s v0, as Get reads it", e.Key, e.Value, e.Version, want)
				}
			}
			// the scan filled the cache
			if _, err := cache.Get(ctx, "/a/b/"); err != nil {
				t.Errorf("/a/b/ is not cached after a scan: %v", err)
			}
		})
	}
}

// countingStorage counts the calls made of the storage it wraps, which it
// hides every capability of.
type countingStorage struct {
	Storage
	calls *atomic.Int64
}

func (c countingStorage) Get(ctx context.Context, key string) (*StorageEntry, error) {
	c.calls.Add(1)
	return c.Storage.Get(ctx, key)
}

func (c countingStorage) List(ctx context.Context, prefix string) ([]string, error) {
	c.calls.Add(1)
	return c.Storage.List(ctx, prefix)
}

// countingScanner is a countingStorage that scans, counting each scan as one
// call.
type countingScanner struct {
	countingStorage
	sc Scanner
}

func (c countingScanner) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	c.calls.Add(1)
	return c.sc.Scan(ctx, prefix)
}

func (c countingScanner) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	c.calls.Add(1)
	return c.sc.ScanKeys(ctx, prefix)
}

// BenchmarkSubtreeRead reads a subtree of 500 chambers (50 tenants with 9
// locations each, and their tenant chambers) below two ancestors, as a
// subtree read does: ListTree, then ReadTree. It reports the storage calls
// (round trips, on a network backend) each read makes, with and without
// Scan, and for the memory buckets, the requests a bucket would get.
func BenchmarkSubtreeRead(b *testing.B) {
	newBolt := func(b *testing.B) Storage {
		s, err := NewBoltStorage(map[string]string{"path": b.TempDir()})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = s.Close(context.Background()) })
		return s
	}
	// buckets 1ms away, by benchmark: what their scans save is round trips
	buckets := map[string]*memBucket{}
	newBucket := func(name string) *memBucket {
		buckets[name] = newMemBucket("realm")
		return buckets[name]
	}
	open := map[string]func(b *testing.B) Scanner{
		"bigcache":              func(b *testing.B) Scanner { return mustScanner(b, testBigCache(b)) },
		"memory bucket":         func(b *testing.B) Scanner { return newBucket("memory bucket") },
		"boltdb":                func(b *testing.B) Scanner { return mustScanner(b, newBolt(b)) },
		"cacheable over boltdb": func(b *testing.B) Scanner { return mustScanner(b, mustCacheable(b, newBolt(b))) },
		"cacheable over memory bucket": func(b *testing.B) Scanner {
			return mustScanner(b, mustCacheable(b, newBucket("cacheable over memory bucket")))
		},
	}
	if os.Getenv(pgtest.EnvURL) != "" {
		open["postgres"] = func(b *testing.B) Scanner {
			s, err := NewPostgresStorage(map[string]string{"url": pgtest.URL(b)})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = s.Close(context.Background()) })
			return s.(Scanner)
		}
	}
	if os.Getenv(etcdtest.EnvEndpoints) != "" {
		open["etcd"] = func(b *testing.B) Scanner {
			s, err := NewEtcdStorage(etcdtest.Options(b))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = s.Close(context.Background()) })
			return s.(Scanner)
		}
	}
	for _, name := range []string{"gcs", "s3"} {
		if s := openTestBucket(b, name); s != nil {
			open[name] = func(b *testing.B) Scanner { return mustScanner(b, s) }
		}
	}
	for name, open := range open {
		b.Run(name, func(b *testing.B) {
			ctx := context.Background()
			sc := open(b)
			chamber := `{"rules":{"checkout.newFlow":{"type":"boolean","value":true,"targeting":[{"clauses":[{"attribute":"tenant","op":"in","values":["a","b"]}],"value":false}]},"rate.limit":{"type":"number","value":500}}}`
			var ops []Op
			for _, p := range []string{"/", "/prod/", "/prod/tenants/"} {
				ops = append(ops, put(p, chamber))
			}
			for tenant := range 50 {
				ops = append(ops, put(fmt.Sprintf("/prod/tenants/t-%02d/", tenant), chamber))
				for loc := range 9 {
					ops = append(ops, put(fmt.Sprintf("/prod/tenants/t-%02d/loc-%d/", tenant, loc), chamber))
				}
			}
			for chunk := range slices.Chunk(ops, 100) {
				if err := Update(ctx, sc, nil, func(map[string]*StorageEntry) ([]Op, error) { return chunk, nil }); err != nil {
					b.Fatal(err)
				}
			}
			bucket := buckets[name]
			if bucket != nil {
				bucket.delay = time.Millisecond
			}
			calls := &atomic.Int64{}
			counted := countingStorage{Storage: sc, calls: calls}
			for _, way := range []struct {
				name string
				s    Storage
			}{{"scan", countingScanner{countingStorage: counted, sc: sc}}, {"levels", counted}} {
				b.Run(way.name, func(b *testing.B) {
					inh := NewChambers(way.s, true)
					calls.Store(0)
					if bucket != nil {
						bucket.calls.Store(0)
					}
					views, reads := 0, 0
					for b.Loop() {
						reads++
						paths, err := ListTree(ctx, inh.Store(), "/prod/tenants/", 0)
						if err != nil {
							b.Fatal(err)
						}
						for _, err := range inh.ReadTree(ctx, paths) {
							if err != nil {
								b.Fatal(err)
							}
							views++
						}
					}
					if views != 501*reads {
						b.Fatalf("%d views in %d reads, want 501 each", views, reads)
					}
					b.ReportMetric(float64(calls.Load())/float64(reads), "calls/op")
					if bucket != nil {
						b.ReportMetric(float64(bucket.calls.Load())/float64(reads), "requests/op")
					}
				})
			}
		})
	}
}
