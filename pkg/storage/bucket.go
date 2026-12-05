package storage

import (
	"path"
	"slices"
	"strings"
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
