// Package storage keeps what a realm server stores. [Storage] is the
// key-value interface its backends implement, and [StorageOptions] names
// them. [Update] is the read-modify-write of entries, atomic on a
// [Transactional] backend. [Chambers], which [Open] returns for a server,
// reads the chambers a backend holds, each as written or merged with those
// it inherits from.
package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/steviebps/realm/utils"
)

// StorageEntry is the value a [Storage] holds at a key.
type StorageEntry struct {
	Key   string
	Value json.RawMessage
	// Version is the storage-wide revision that last wrote the entry, on
	// backends that track one (see Transactional); it is 0 otherwise.
	Version uint64
}

// Storage is the interface every storage backend implements.
type Storage interface {
	// Get returns the entry at key, or a [*NotFoundError] when there is
	// none.
	Get(ctx context.Context, key string) (*StorageEntry, error)
	// Put stores the entry at its key, replacing any entry there.
	Put(ctx context.Context, e StorageEntry) error
	// Delete removes the entry at key, or returns a [*NotFoundError] when
	// there is none.
	Delete(ctx context.Context, key string) error
	// List returns the names directly beneath prefix, sorted: "." when an
	// entry exists at prefix itself, and "<child>/" for each child that has
	// entries at or beneath it.
	List(ctx context.Context, prefix string) ([]string, error)
	// Close releases what the backend holds.
	Close(ctx context.Context) error
}

// HealthReporter is implemented by storage that can tell whether it works as
// it should beyond answering reads: for example, whether the change feed that
// keeps this server's streams current is keeping up with the database. See
// Health.
type HealthReporter interface {
	// Health returns nil when the storage is healthy, or an error saying
	// what is wrong.
	Health() error
}

// StorageCreator is a factory function to be used for all storage types
type StorageCreator func(conf map[string]string) (Storage, error)

// StorageOptions is a map of available storage options specified at the server.storage config path
var StorageOptions = map[string]StorageCreator{
	"file":     NewFileStorage,
	"bigcache": NewBigCacheStorage,
	"gcs":      NewGCSStorage,
	"s3":       NewS3Storage,
	"boltdb":   NewBoltStorage,
	"postgres": NewPostgresStorage,
	"etcd":     NewEtcdStorage,
}

func init() {
	// registered here because cacheable itself looks up StorageOptions
	StorageOptions["cacheable"] = NewCacheableStorageWithConf
}

// SourcableStorageOptions maps the storage types that cacheable takes as its
// source or its cache (server.options.source and server.options.cache) to
// their creators.
var SourcableStorageOptions = map[string]StorageCreator{
	"file":     NewFileStorage,
	"bigcache": NewBigCacheStorage,
	"gcs":      NewGCSStorage,
	"s3":       NewS3Storage,
	"boltdb":   NewBoltStorage,
}

// optionNames are the options each storage type reads; Open refuses any other.
// cacheable also reads those of its cache and its source (see knownOptions).
var optionNames = map[string][]string{
	"file":      {"path"},
	"bigcache":  {"shards", "life_window", "clean_window"},
	"gcs":       {"bucket", "prefix", "endpoint"},
	"s3":        {"bucket", "region", "prefix", "endpoint", "force_path_style"},
	"boltdb":    {"path"},
	"postgres":  {"url", "max_conns"},
	"etcd":      {"endpoints", "prefix", "username", "password", "ca_file", "cert_file", "key_file"},
	"cacheable": {"cache", "source"},
}

// ValidatePath ensures the provided path is valid: no parent references are
// allowed. Its error wraps ErrInvalidPath.
func ValidatePath(path string) error {
	if strings.Contains(path, "..") {
		return fmt.Errorf("%w: it cannot reference parents (\"..\")", ErrInvalidPath)
	}

	return nil
}

const (
	// MaxChamberLevels is the most levels a chamber path may have: the root
	// has none, and "/prod/web/" two. Reading a chamber reads one entry for
	// each, and reading a subtree lists every level, stored or not.
	MaxChamberLevels = 10
	// MaxChamberPathBytes is the longest a chamber path may be in its
	// canonical form (see utils.CanonicalPath), slashes included. It is well
	// within what an index of the postgres backend holds.
	MaxChamberPathBytes = 512
)

// ValidateChamberPath ensures path, a chamber's as a caller names it, is one
// ValidatePath allows, is valid UTF-8, holds no whitespace, as Unicode defines
// it (names that differ only in spaces read alike), nor control characters, and
// is within MaxChamberLevels and MaxChamberPathBytes. Its error wraps
// ErrInvalidPath.
func ValidateChamberPath(path string) error {
	if err := ValidatePath(path); err != nil {
		return err
	}
	if strings.ContainsFunc(path, unicode.IsSpace) {
		return fmt.Errorf("%w: it cannot contain whitespace", ErrInvalidPath)
	}
	if strings.ContainsFunc(path, unicode.IsControl) {
		return fmt.Errorf("%w: it cannot contain control characters", ErrInvalidPath)
	}
	if !utf8.ValidString(path) {
		return fmt.Errorf("%w: it is not valid UTF-8", ErrInvalidPath)
	}
	canonical := utils.CanonicalPath(path)
	if n := strings.Count(canonical, "/") - 1; n > MaxChamberLevels {
		return fmt.Errorf("%w: it has %d levels, more than the %d allowed", ErrInvalidPath, n, MaxChamberLevels)
	}
	if n := len(canonical); n > MaxChamberPathBytes {
		return fmt.Errorf("%w: it is %d bytes long, more than the %d allowed", ErrInvalidPath, n, MaxChamberPathBytes)
	}
	return nil
}

// ReservedPrefix is the storage prefix under which realm keeps its own
// metadata (history, catalog, API keys). Chamber APIs reject paths beneath it.
const ReservedPrefix = "/_realm/"

// IsReservedPath reports whether p falls under ReservedPrefix. Empty and "."
// segments are ignored, so "//_realm/" and "/./_realm" are reserved too: some
// backends clean paths and would otherwise map them onto realm's metadata.
// Case is ignored as well, so "/_REALM/" is reserved: on a case-insensitive
// filesystem (the default on macOS and Windows) the file backend maps it onto
// the same directory as "/_realm/".
func IsReservedPath(p string) bool {
	var b strings.Builder
	b.WriteByte('/')
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." {
			continue
		}
		b.WriteString(seg)
		b.WriteByte('/')
		if b.Len() >= len(ReservedPrefix) {
			break
		}
	}
	s := b.String()
	return len(s) >= len(ReservedPrefix) && strings.EqualFold(s[:len(ReservedPrefix)], ReservedPrefix)
}

// ReadJSON loads the entry at key into v. found is false when it does not exist.
func ReadJSON(ctx context.Context, s Storage, key string, v any) (found bool, err error) {
	entry, err := GetOptional(ctx, s, key)
	if entry == nil || err != nil {
		return false, err
	}
	return true, json.Unmarshal(entry.Value, v)
}

// GetOptional returns the entry at key, or nil when it does not exist.
func GetOptional(ctx context.Context, s Storage, key string) (*StorageEntry, error) {
	return optional(s.Get(ctx, key))
}

// optional passes on the result of a read, with a missing entry as nil.
func optional(entry *StorageEntry, err error) (*StorageEntry, error) {
	if isNotFoundErr(err) {
		return nil, nil
	}
	return entry, err
}

// CanScan reports whether s reads a prefix without listing each level (see
// Scanner), which ListTree, ReadLayers, and Chambers.ReadTree use when it
// can.
func CanScan(s Storage) bool {
	_, ok := s.(Scanner)
	return ok
}

// ChangeFeed returns s as storage that reports every change, including other
// servers' (see Watchable), if it is one.
func ChangeFeed(s Storage) (Watchable, bool) {
	w, ok := s.(Watchable)
	return w, ok
}

// History returns s as storage that can say what changed since an earlier
// revision (see Resumable), if it is one.
func History(s Storage) (Resumable, bool) {
	r, ok := s.(Resumable)
	return r, ok
}

// Health returns why s does not work as it should beyond answering reads
// (see HealthReporter), or nil when it does or cannot tell.
func Health(s Storage) error {
	if hr, ok := s.(HealthReporter); ok {
		return hr.Health()
	}
	return nil
}
