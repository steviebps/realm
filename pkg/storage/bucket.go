package storage

import (
	"context"
	"iter"
	"path"
	"slices"
	"strings"

	"github.com/steviebps/realm/helper/logging"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// objectEntryKey names the object holding the entry at a logical path in
// bucket-backed stores (GCS, S3), which share one object layout.
const objectEntryKey string = "entry"

// bucketLayout maps logical paths to object keys in bucket-backed stores
// (GCSStorage, S3Storage), and their listings back to the names List
// returns. Keys may sit under a prefix so several realms can share a bucket:
// the entry at "/a/b/" is the object "<prefix>/a/b/_entry".
type bucketLayout struct {
	// prefix is the key prefix with a trailing slash and no leading one
	// ("realm/"), or empty for the bucket's root.
	prefix string
}

// newBucketLayout returns the layout for a configured prefix, which may have
// leading or trailing slashes.
func newBucketLayout(prefix string) bucketLayout {
	return bucketLayout{prefix: withSlash(strings.Trim(prefix, "/"))}
}

// objectKey returns the object key for a logical path under the prefix.
func (l bucketLayout) objectKey(logicalPath string) string {
	return l.prefix + objectKeyFor(logicalPath)
}

// listing starts the listing of the children of the logical path prefix.
// The caller lists the objects under its Prefix with the delimiter "/" and
// adds each common prefix and object to it.
func (l bucketLayout) listing(prefix string) *bucketListing {
	p := withSlash(l.prefix + strings.TrimPrefix(prefix, "/"))
	return &bucketListing{Prefix: p, entry: p + "_" + objectEntryKey, names: make([]string, 0)}
}

// bucketListing collects the names List returns from one delimited listing:
// "child/" for each common prefix, and "." for the entry at the listed path.
type bucketListing struct {
	// Prefix is the object key prefix to list: it ends in "/" unless it is
	// the bucket's root.
	Prefix string
	entry  string
	names  []string
}

// addPrefix adds a common prefix of the listing, a child of the listed path.
func (b *bucketListing) addPrefix(commonPrefix string) {
	b.names = append(b.names, strings.TrimPrefix(commonPrefix, b.Prefix))
}

// addObject adds an object of the listing, which is the entry at the listed
// path or an unrelated object.
func (b *bucketListing) addObject(key string) {
	if key == b.entry {
		b.names = append(b.names, ".")
	}
}

// result returns the names added, sorted.
func (b *bucketListing) result() []string {
	slices.Sort(b.names)
	return b.names
}

// bucketLister lists the object keys under prefix from start, in key order,
// calling add with each until add returns false. Whether it lists start
// itself does not matter: no entry's key is a range's start.
type bucketLister func(ctx context.Context, prefix, start string, add func(key string) bool) error

// rangePrefix returns the longest prefix of every key from start to end,
// which narrows a listing of the range.
func rangePrefix(start, end string) string {
	if end == "" {
		return ""
	}
	n := 0
	for n < len(start) && n < len(end) && start[n] == end[n] {
		n++
	}
	return start[:n]
}

// scan yields the entries at and below prefix (see Scanner), in a span named
// name: one listing of the objects under it, then a get of each entry,
// scanFetchWindow at a time. With get nil it yields the listed keys alone,
// without values, as ScanKeys does.
func (l bucketLayout) scan(ctx context.Context, tracer trace.Tracer, name, prefix string, list bucketLister, get func(context.Context, string) (*StorageEntry, error)) iter.Seq2[*StorageEntry, error] {
	return func(yield func(*StorageEntry, error) bool) {
		ctx, span := tracer.Start(ctx, name, trace.WithAttributes(attribute.String("realm.bucket.prefix", prefix)))
		defer span.End()

		logging.Ctx(ctx).DebugCtx(ctx).Str("prefix", prefix).Msg("scan operation")

		keys, err := l.listKeys(ctx, prefix, list)
		if err != nil {
			recordError(span, err)
			yield(nil, err)
			return
		}
		span.SetAttributes(attribute.Int("realm.bucket.entries", len(keys)))
		if get == nil {
			for _, key := range keys {
				if !yield(&StorageEntry{Key: key}, nil) {
					return
				}
			}
			return
		}
		for e, err := range getInOrder(ctx, keys, get) {
			if err != nil {
				recordError(span, err)
			}
			if !yield(e, err) {
				return
			}
		}
	}
}

// listKeys returns the logical paths of the entries at and below prefix,
// sorted, listing the object keys of each of its scanRanges.
func (l bucketLayout) listKeys(ctx context.Context, prefix string, list bucketLister) ([]string, error) {
	// rooted and cleaned, as Get cleans the paths it reads
	prefix, err := cleanChamberPath(scanPrefix(prefix))
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, r := range scanRanges(prefix) {
		start, end := l.objectRange(r)
		err := list(ctx, rangePrefix(start, end), start, func(key string) bool {
			if end != "" && key >= end {
				return false
			}
			if p, ok := l.entryPath(key); ok && !scanSkips(prefix, p) {
				keys = append(keys, p)
			}
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	// object keys sort differently: "a/B/_entry" before "a/_entry"
	slices.Sort(keys)
	return keys, nil
}

// objectRange maps a range of logical paths from scanRanges to the range of
// object keys that holds their entries; an empty end is the bucket's end.
func (l bucketLayout) objectRange(r [2]string) (start, end string) {
	start = l.prefix + strings.TrimPrefix(r[0], "/")
	switch {
	case strings.HasPrefix(r[1], "/"):
		end = l.prefix + r[1][1:]
	case l.prefix != "":
		// r[1] is "0", the end of every rooted path
		end = strings.TrimSuffix(l.prefix, "/") + "0"
	}
	return start, end
}

// entryPath returns the logical path whose entry the object at key is, if it
// is one Get reads.
func (l bucketLayout) entryPath(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, l.prefix)
	if !ok {
		return "", false
	}
	dir, ok := strings.CutSuffix(rest, "_"+objectEntryKey)
	if !ok {
		return "", false
	}
	p := "/" + dir
	if ValidatePath(p) != nil || l.objectKey(p) != key {
		return "", false
	}
	return p, true
}

// withSlash adds a trailing slash to a non-empty key prefix that lacks one.
// Unlike utils.EnsureTrailingSlash it keeps surrounding spaces, which are
// part of object keys.
func withSlash(p string) string {
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// objectKeyFor maps a logical path such as "/a/b/" to its object key "a/b/_entry".
func objectKeyFor(logicalPath string) string {
	k := logicalPath + objectEntryKey
	return path.Join(strings.TrimPrefix(path.Dir(k), "/"), "_"+path.Base(k))
}
