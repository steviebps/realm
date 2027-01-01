package storage

import (
	"context"
	"iter"
	"strings"
	"sync"

	"github.com/steviebps/realm/internal/panics"
	"github.com/steviebps/realm/utils"
)

// Scanner is implemented by backends that can read every entry at or below a
// path without one List per level of the tree: in one range read (boltdb,
// postgres, etcd), or in one listing and then the entries' reads, several at
// a time (gcs, s3), or in one pass over memory (bigcache). Subtree reads (see
// ListTree and ReadTree) use it when the storage implements it, so a wrapper
// whose reads can differ from its source's must not pass its source's Scan
// on: cacheable lists with the source's ScanKeys and reads through its cache.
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
	// Backends read a page of entries at a time where they can. While the
	// caller has an entry, a scan holds nothing that another read or write
	// of the same storage waits for (a pooled connection, a lock, a
	// transaction): the server writes each entry to a client that may stop
	// reading. The entries need not be one snapshot of the storage.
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

// Entries yields the entry at prefix, a canonical path, and every entry below
// it, in byte order of their keys: with one Scan when s is a Scanner, and by
// listing the tree and reading the entries, several at a time, otherwise. It ends after a failed
// read, which it yields as an error.
func Entries(ctx context.Context, s Storage, prefix string) iter.Seq2[*StorageEntry, error] {
	if sc, ok := s.(Scanner); ok {
		return sc.Scan(ctx, prefix)
	}
	return func(yield func(*StorageEntry, error) bool) {
		paths, _, err := listTree(ctx, s, prefix, 0)
		if err != nil {
			yield(nil, err)
			return
		}
		getInOrder(ctx, paths, s.Get)(yield)
	}
}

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

// scanFetchWindow is how many reads getInOrder and Update keep in flight. It
// decides how large a subtree gcs and s3 can serve within a request's
// timeout, as they read each chamber on its own.
const scanFetchWindow = 50

// scanReadAhead is how far past the entry it yields next getInOrder reads.
// Reads that finish early wait for the caller to take them, so a slow read
// holds up the others only once they are this far ahead of it.
const scanReadAhead = 2 * scanFetchWindow

// getInOrder yields the entry get reads at each of keys, in order. It keeps
// scanFetchWindow reads in flight, starting each in key order as another
// ends, up to scanReadAhead keys past the one it yields next. A key get does
// not find is skipped (it was deleted after it was listed). The first other
// failure, in key order, ends it, and so does the end of ctx. When the caller
// stops early, it cancels the reads in flight and waits for them. A read's
// panic is raised here (see [panics.Catcher]), once the others have ended.
func getInOrder(ctx context.Context, keys []string, get func(context.Context, string) (*StorageEntry, error)) iter.Seq2[*StorageEntry, error] {
	return func(yield func(*StorageEntry, error) bool) {
		if len(keys) == 0 {
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		var caught panics.Catcher
		defer caught.Repanic()
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()

		type result struct {
			entry *StorageEntry
			err   error
		}
		// the read of keys[i] answers in slots[i%len(slots)], which holds one
		// result: it starts once the caller has taken the result before it
		// in that slot (a token in free) and a read in flight has ended (a
		// place in inFlight)
		slots := make([]chan result, min(scanReadAhead, len(keys)))
		free := make(chan struct{}, len(slots))
		for i := range slots {
			slots[i] = make(chan result, 1)
			free <- struct{}{}
		}
		inFlight := make(chan struct{}, scanFetchWindow)
		wg.Go(func() {
			for i, key := range keys {
				select {
				case <-free:
				case <-ctx.Done():
					return
				}
				select {
				case inFlight <- struct{}{}:
				case <-ctx.Done():
					return
				}
				wg.Go(func() {
					var r result
					defer func() {
						<-inFlight
						slots[i%len(slots)] <- r
					}()
					defer caught.Catch(&r.err)
					r.entry, r.err = optional(get(ctx, key))
				})
			}
		})
		for i := range keys {
			var r result
			select {
			case r = <-slots[i%len(slots)]:
			case <-ctx.Done(): // the read may never have started
				yield(nil, ctx.Err())
				return
			}
			free <- struct{}{}
			if r.err != nil {
				// a panic is raised rather than yielded, and is known only
				// once every read has ended
				cancel()
				wg.Wait()
				caught.Repanic()
				yield(nil, r.err)
				return
			}
			// no entry: it was deleted after it was listed
			if r.entry != nil && !yield(r.entry, nil) {
				return
			}
		}
	}
}
