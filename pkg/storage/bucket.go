package storage

import (
	"path"
	"strings"
)

// objectEntryKey names the object holding the entry at a logical path in
// bucket-backed stores (GCS, S3), which share one object layout.
const objectEntryKey string = "entry"

// bucketLayout maps logical paths to object keys in bucket-backed stores
// (GCSStorage, S3Storage), optionally under a key prefix so several realms
// can share a bucket. The entry at "/a/b/" is the object "<prefix>/a/b/_entry".
type bucketLayout struct {
	// prefix is the key prefix without leading or trailing slashes; empty
	// for the bucket's root.
	prefix string
}

// newBucketLayout returns the layout for a configured prefix, which may have
// leading or trailing slashes.
func newBucketLayout(prefix string) bucketLayout {
	return bucketLayout{prefix: strings.Trim(prefix, "/")}
}

// objectKey returns the object key for a logical path under the prefix.
func (l bucketLayout) objectKey(logicalPath string) string {
	return l.withPrefix(objectKeyFor(logicalPath))
}

// listPrefix returns the object key prefix under which the children of the
// logical path prefix are listed: it ends in "/" unless it is the bucket's
// root.
func (l bucketLayout) listPrefix(prefix string) string {
	p := l.withPrefix(strings.TrimPrefix(prefix, "/"))
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// withPrefix places a relative object key under the prefix.
func (l bucketLayout) withPrefix(key string) string {
	if l.prefix == "" {
		return key
	}
	return l.prefix + "/" + key
}

// entryIn returns the key of the entry object directly under a list prefix
// (from listPrefix), which a listing reports as ".".
func entryIn(listPrefix string) string {
	return listPrefix + "_" + objectEntryKey
}

// objectKeyFor maps a logical path such as "/a/b/" to its object key "a/b/_entry".
func objectKeyFor(logicalPath string) string {
	k := logicalPath + objectEntryKey
	return path.Join(strings.TrimPrefix(path.Dir(k), "/"), "_"+path.Base(k))
}
