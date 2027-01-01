package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

// ErrConflict is returned when a transaction's version check fails because
// another writer changed a key first.
var ErrConflict = errors.New("the entry was changed concurrently")

// Op is one change in a transaction: a put, or a delete when Value is nil.
type Op struct {
	Key   string
	Value json.RawMessage
}

// Check requires the entry at Key to be at Version when a transaction
// commits; 0 means the entry must not exist.
type Check struct {
	Key     string
	Version uint64
}

// Transactional is implemented by backends that apply several changes
// atomically and version every entry. Servers sharing such a backend stay
// consistent with each other, because Update checks versions in the backend
// rather than holding a lock in one process.
type Transactional interface {
	Storage
	// Txn applies ops atomically if every check holds, or returns
	// ErrConflict and applies nothing. Deleting a key that does not exist is
	// not an error.
	Txn(ctx context.Context, checks []Check, ops []Op) error
}

// Change reports that the entry at Key was written or deleted at revision
// Rev. A change to "/" may also mean that changes were missed, so anything
// may have changed.
type Change struct {
	Rev uint64
	Key string
}

// Watchable is implemented by backends that report every change, including
// those made by other servers sharing the backend.
type Watchable interface {
	Storage
	// Watch returns the changes committed after it is called, in revision
	// order, until ctx is done or the storage is closed.
	Watch(ctx context.Context) <-chan Change
}

// Revision is what one revision of the storage changed, as WatchRevisions
// reports it.
type Revision struct {
	// Rev is the revision. Once it is reported, so is every change up to it.
	Rev uint64
	// Keys are the keys it wrote or deleted. Without any, the revision says
	// only how far the feed has heard.
	Keys []string
	// Missed is set when changes up to Rev may have gone unreported, so that
	// anything may have changed. Keys is then empty.
	Missed bool
}

// Changes is what changed after a revision, as ChangedSince reports it.
type Changes struct {
	// Head is the revision the storage was at. It is below the revision asked
	// about when the storage went back to an earlier one: it was restored
	// from a backup, say.
	Head uint64
	// Keys are the keys written or deleted up to Head, each once, in no
	// particular order.
	Keys []string
	// TooMany is set when more keys changed than the limit asked for, and
	// Unknown when the storage no longer keeps the history of what changed.
	// Either leaves Keys empty.
	TooMany, Unknown bool
}

// Resumable is implemented by Watchable backends that keep a history of their
// changes, so that a reader who was away can ask what it missed, of any
// server sharing the backend.
type Resumable interface {
	Watchable
	// WatchRevisions returns the changes that Watch does, a whole revision
	// at a time, so that a reader knows up to where it has heard everything.
	// It first reports the revision it starts from, without keys: every
	// change after that one follows. Revisions that change nothing of the
	// storage's own may be left out, or be reported without keys.
	WatchRevisions(ctx context.Context) <-chan Revision
	// Head returns the revision the storage is at. The storage's running
	// WatchRevisions then report their way to it without delay, even when
	// the changes up to it are none of the storage's own.
	Head(ctx context.Context) (uint64, error)
	// ChangedSince returns the keys changed after rev, up to limit of them,
	// that are at the canonical path root, above it, or below it. Reserved
	// ones (see IsReservedPath) are left out. Clients choose rev, so it may
	// be any number; no key changed after one the storage has yet to reach.
	// The storage's WatchRevisions then report their way to Changes.Head as
	// they do for Head.
	ChangedSince(ctx context.Context, rev uint64, root string, limit int) (Changes, error)
}

// Locker is implemented by backends that are not Transactional but can
// serialize Updates across every process sharing them, such as the file
// backend's lock file.
type Locker interface {
	Storage
	// LockUpdate blocks until the caller alone may update keys, or ctx is
	// done, and returns a function that releases the lock.
	LockUpdate(ctx context.Context, keys []string) (unlock func(), err error)
}

// UpdateReader is implemented by storage whose reads may be served from a
// copy that lags the stored entries, such as cacheable's cache. Update reads
// the keys it changes through ReadForUpdate, so a read-modify-write never
// starts from a stale copy and writes it back.
type UpdateReader interface {
	Storage
	// ReadForUpdate returns the entry at key as stored, bypassing any copy.
	ReadForUpdate(ctx context.Context, key string) (*StorageEntry, error)
}

// KeyValidator is implemented by backends that cannot store every key, such
// as the file backend, whose file system limits the length of names. Update
// validates the key of every op before applying any, so a key the backend
// refuses fails the whole update rather than leaving earlier ops applied.
type KeyValidator interface {
	Storage
	// ValidateKey returns an error wrapping ErrInvalidPath when key cannot be
	// stored.
	ValidateKey(key string) error
}

// validateKeys checks the key of every op, when s is a KeyValidator.
func validateKeys(s Storage, ops []Op) error {
	for _, op := range ops {
		if err := validateKey(s, op.Key); err != nil {
			return err
		}
	}
	return nil
}

// validateKey checks key when s is a KeyValidator; any other storage can hold
// every key.
func validateKey(s Storage, key string) error {
	if v, ok := s.(KeyValidator); ok {
		return v.ValidateKey(key)
	}
	return nil
}

// UpdateGrace is how long an Update may go on applying its ops once its
// context is done, on a backend that is not Transactional.
const UpdateGrace = 5 * time.Second

// maxUpdateAttempts bounds the retries of an Update that keeps conflicting.
const maxUpdateAttempts = 10

// Update reads the entries at keys, passes them to fn (a missing entry is
// nil), and applies the ops fn returns, with no other Update of those keys in
// between. fn may run more than once, so it must not have side effects; an
// error from fn aborts the update and is returned as is.
//
// Update works on the entries as stored (see Chambers.Store). It holds a process-wide lock on the keys, so Updates in
// one process take turns rather than conflict. On a Transactional backend each
// read key is also version-checked when the ops are applied, and fn is
// retried when a writer in another process got there first; after repeated
// conflicts Update returns ErrConflict. On other backends Update also takes
// the backend's own lock when it is a Locker (which extends the guarantee to
// other processes on the same machine).
//
// On a Transactional backend the ops land together or not at all. On other
// backends they are applied one at a time, in order. When ctx is done before
// the first, none is; after that they have UpdateGrace to finish. When that
// runs out, the storage fails an op, or the process stops, the ops before it
// stay applied: order them so that this does the least harm.
//
// On every backend Update reads through UpdateReader when the storage implements it,
// and checks every op's key with KeyValidator before applying any.
func Update(ctx context.Context, s Storage, keys []string, fn func(map[string]*StorageEntry) ([]Op, error)) error {
	unlock, err := localLocks.lock(ctx, keys)
	if err != nil {
		return err
	}
	defer unlock()
	if t, ok := s.(Transactional); ok {
		return updateTransactional(ctx, t, keys, fn)
	}
	if l, ok := s.(Locker); ok {
		release, err := l.LockUpdate(ctx, keys)
		if err != nil {
			return err
		}
		defer release()
	}
	current, err := readEntries(ctx, s, keys)
	if err != nil {
		return err
	}
	ops, err := fn(current)
	if err != nil {
		return err
	}
	if err := validateKeys(s, ops); err != nil {
		return err
	}
	return applyOps(ctx, s, ops)
}

// applyOps applies ops one at a time, as Update describes. Stopping as soon as
// ctx is done would leave a change half applied whenever a client disconnects.
func applyOps(ctx context.Context, s Storage, ops []Op) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := outlive(ctx, UpdateGrace)
	defer cancel()
	for _, op := range ops {
		var err error
		if op.Value == nil {
			if err = s.Delete(ctx, op.Key); isNotFoundErr(err) {
				err = nil
			}
		} else {
			err = s.Put(ctx, StorageEntry{Key: op.Key, Value: op.Value})
		}
		if err != nil {
			if ctx.Err() != nil {
				// the grace ran out, which err calls canceled, as if the caller had left
				return fmt.Errorf("%w: the storage did not finish the change: %v", context.DeadlineExceeded, err)
			}
			return err
		}
	}
	return nil
}

// outlive returns a context with ctx's values that is done grace after ctx
// is, or once the returned function is called, which the caller must do.
func outlive(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
	return longer, func() {
		stop()
		cancel()
	}
}

func updateTransactional(ctx context.Context, t Transactional, keys []string, fn func(map[string]*StorageEntry) ([]Op, error)) error {
	for attempt := range maxUpdateAttempts {
		if attempt > 0 {
			// back off with jitter, so contending writers spread out
			wait := time.Duration(rand.Int64N(int64(time.Millisecond << attempt)))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		current, err := readEntries(ctx, t, keys)
		if err != nil {
			return err
		}
		ops, err := fn(current)
		if err != nil || len(ops) == 0 {
			return err
		}
		if err := validateKeys(t, ops); err != nil {
			return err
		}
		// version-check every key that was read, so fn's view still holds
		checks := make([]Check, 0, len(keys))
		for _, k := range keys {
			var v uint64
			if e := current[k]; e != nil {
				v = e.Version
			}
			checks = append(checks, Check{Key: k, Version: v})
		}
		if err = t.Txn(ctx, checks, ops); !errors.Is(err, ErrConflict) {
			return err
		}
	}
	return ErrConflict
}

// readForUpdate returns the entry at key as Update reads it (see
// UpdateReader), or nil when it does not exist.
func readForUpdate(ctx context.Context, s Storage, key string) (*StorageEntry, error) {
	if r, ok := s.(UpdateReader); ok {
		return optional(r.ReadForUpdate(ctx, key))
	}
	return GetOptional(ctx, s, key)
}

// readEntries returns the entry at each of keys, nil when it does not exist.
// A read's panic is raised here, with the stack it left: in the read's own
// goroutine the caller could not recover it, and it would end the process.
func readEntries(ctx context.Context, s Storage, keys []string) (map[string]*StorageEntry, error) {
	entries := make([]*StorageEntry, len(keys))
	var (
		once     sync.Once
		panicked error // the first read's to panic
	)
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(scanFetchWindow)
	for i, k := range keys {
		g.Go(func() (err error) {
			defer func() {
				if v := recover(); v != nil {
					err = fmt.Errorf("%v\n\n%s", v, debug.Stack())
					once.Do(func() { panicked = err })
				}
			}()
			entries[i], err = readForUpdate(ctx, s, k)
			return err
		})
	}
	err := g.Wait()
	if panicked != nil {
		panic(panicked)
	}
	if err != nil {
		return nil, err
	}
	out := make(map[string]*StorageEntry, len(keys))
	for i, k := range keys {
		out[k] = entries[i]
	}
	return out, nil
}

// lockOrder returns a 32-bit hash of each key, sorted and without
// duplicates: the order in which locks on the keys are taken, so that
// transactions locking overlapping keys cannot deadlock.
func lockOrder(keys []string) []uint32 {
	ids := make([]uint32, 0, len(keys))
	for _, k := range keys {
		h := fnv.New32a()
		_, _ = h.Write([]byte(k))
		ids = append(ids, h.Sum32())
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// localLocks serializes Updates of the same keys within this process. Locks
// are striped to bound memory.
var localLocks = newStripedLocks()

type stripedLocks [64]*semaphore.Weighted

func newStripedLocks() *stripedLocks {
	var l stripedLocks
	for i := range l {
		l[i] = semaphore.NewWeighted(1)
	}
	return &l
}

// lock takes the stripes of keys in a fixed order, so updates of overlapping
// keys cannot deadlock, and returns a function that releases them. When ctx
// is done first, it holds none and returns ctx's error.
func (l *stripedLocks) lock(ctx context.Context, keys []string) (unlock func(), err error) {
	idx := make([]int, 0, len(keys))
	for _, id := range lockOrder(keys) {
		idx = append(idx, int(id%uint32(len(l))))
	}
	// sorting again keeps the stripes ordered after the modulo
	slices.Sort(idx)
	idx = slices.Compact(idx)
	held := 0
	unlock = func() {
		for _, i := range slices.Backward(idx[:held]) {
			l[i].Release(1)
		}
	}
	for _, i := range idx {
		if err := l[i].Acquire(ctx, 1); err != nil {
			unlock()
			return nil, fmt.Errorf("could not wait for another update: %w", err)
		}
		held++
	}
	return unlock, nil
}

// UpdateJSON applies fn to the JSON value stored at key (the zero value when
// it does not exist), stores the result, and returns it, in one Update. Like
// Update's, fn may run more than once and must not have side effects.
func UpdateJSON[T any](ctx context.Context, s Storage, key string, fn func(*T) error) (T, error) {
	var out T
	err := Update(ctx, s, []string{key}, func(cur map[string]*StorageEntry) ([]Op, error) {
		var v T
		if e := cur[key]; e != nil {
			if err := json.Unmarshal(e.Value, &v); err != nil {
				return nil, err
			}
		}
		if err := fn(&v); err != nil {
			return nil, err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out = v
		return []Op{{Key: key, Value: b}}, nil
	})
	return out, err
}
