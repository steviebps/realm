package storage

import (
	"context"
	"iter"
	"strings"
	"sync"

	"github.com/steviebps/realm/utils"
)

// Scanner is implemented by backends that can read every entry at or below a
// path without one List per level of the tree: in one range read (boltdb,
// postgres, etcd), or in one listing and then the entries' reads, several at
// a time (gcs, s3), or in one pass over memory (bigcache). Subtree reads (see
// ListTree and ReadTree) use it when the storage implements it, so a wrapper
// whose reads can differ from its source's, such as cacheable, must not pass
// it on.
type Scanner interface {
	Storage
	// Scan yields the entry at prefix and every entry below it, in byte order
	// of their keys, and ends after a failed read, which it yields as an
	// error. prefix is a rooted path; a trailing slash is implied, so "/prod"
	// and "/prod/" both yield "/prod/" and "/prod/a/" but never
	// "/production/". Each entry's Key is the path it is stored at, rooted
	// and (as every key realm writes is) with a trailing slash, and its Value
	// and Version are what Get returns for that path. At "/", entries under realm's reserved paths
	// (see IsReservedPath) are left out.
	//
	// Backends stream the entries where they can, so a scan may hold a
	// connection (or a page of entries) until the caller stops iterating. A
	// caller must not wait for other reads of the same storage while it
	// iterates: they may need the connection the scan holds.
	Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error]
	// ScanKeys yields the keys Scan would yield, without reading the
	// entries' values.
	ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error]
}

// scanPrefix returns the canonical form of a scanned prefix: rooted, with a
// trailing slash.
func scanPrefix(prefix string) string {
	prefix = utils.EnsureTrailingSlash(prefix)
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return prefix
}

// scanRanges returns the key ranges, each [lo, hi), that a scan of the
// canonical prefix reads, in order: every key that begins with prefix, less
// the range under ReservedPrefix when prefix is "/". A key begins with a
// prefix ending in "/" exactly when it sorts at or after the prefix and
// before the prefix with its final "/" replaced by "0", the next byte.
func scanRanges(prefix string) [][2]string {
	end := strings.TrimSuffix(prefix, "/") + "0"
	if prefix != "/" {
		return [][2]string{{prefix, end}}
	}
	return [][2]string{{prefix, ReservedPrefix}, {strings.TrimSuffix(ReservedPrefix, "/") + "0", end}}
}

// scanSkips reports whether a scan of prefix leaves out the entry at key:
// at "/", realm's reserved paths are not part of any subtree. Backends skip
// the range under ReservedPrefix itself without reading it; this catches the
// spellings IsReservedPath also treats as reserved ("/_REALM/", say).
func scanSkips(prefix, key string) bool {
	return prefix == "/" && IsReservedPath(key)
}

// scanKeysOf yields the key of each entry entries yields.
func scanKeysOf(entries iter.Seq2[*StorageEntry, error]) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for e, err := range entries {
			if err != nil {
				yield("", err)
				return
			}
			if !yield(e.Key, nil) {
				return
			}
		}
	}
}

// scanFetchWindow is how many reads getInOrder keeps in flight.
const scanFetchWindow = 10

// getInOrder yields the entry get reads at each of keys, in order, reading
// scanFetchWindow of them at a time. A key get does not find is skipped (it
// was deleted after it was listed), and the first other failure, in key
// order, ends it. When the caller stops early, it cancels the reads in flight
// and waits for them.
func getInOrder(ctx context.Context, keys []string, get func(context.Context, string) (*StorageEntry, error)) iter.Seq2[*StorageEntry, error] {
	return func(yield func(*StorageEntry, error) bool) {
		if len(keys) == 0 {
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()

		type result struct {
			entry *StorageEntry
			err   error
		}
		// the read of keys[i] answers in slots[i%len(slots)], which holds
		// one result: it starts once the read before it in that slot is taken
		slots := make([]chan result, min(scanFetchWindow, len(keys)))
		read := func(i int) {
			wg.Go(func() {
				e, err := get(ctx, keys[i])
				slots[i%len(slots)] <- result{e, err}
			})
		}
		for i := range slots {
			slots[i] = make(chan result, 1)
			read(i)
		}
		for i := range keys {
			r := <-slots[i%len(slots)]
			if r.err != nil && !isNotFoundErr(r.err) {
				yield(nil, r.err)
				return
			}
			if next := i + len(slots); next < len(keys) {
				read(next)
			}
			if r.err != nil {
				// not found: deleted after it was listed
				continue
			}
			if !yield(r.entry, nil) {
				return
			}
		}
	}
}
