package webhooks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/retry"
	"github.com/steviebps/realm/pkg/storage"
)

// schedulesKey is where the sender keeps its progress.
const schedulesKey = webhooksPrefix + "schedules/"

// maxScheduleWait is the longest the sender sleeps before it looks at the
// clock again, which a timer does not follow when it is set, or the machine
// sleeps.
const maxScheduleWait = time.Minute

// wallClock returns the time without its monotonic reading, by which a clock
// set back would not seem to be.
func wallClock() time.Time { return time.Now().Round(0) }

// progress is how far the sender has got, as stored: it has left the notes of
// every bound up to Through.
type progress struct {
	Through time.Time `json:"through"`
}

// schedules leaves the notes of the schedules' bounds, the times at which a
// rule starts or ends and values change with no write, while this server is
// the sender. The senders then find them as they find a write's.
type schedules struct {
	*Webhooks
	store storage.Storage
	// through is progress.Through, or later: it is stored only once a bound
	// has passed. It is zero until it has been read.
	through time.Time
	// next holds the first bound after through of each chamber that some
	// webhook hears and that has one.
	next map[string]time.Time

	failures retry.FailureLog
}

func (s *schedules) run(ctx context.Context) {
	// what changed while another server was the sender was not remembered
	s.chamberChanges.wakeAll()
	backoff := retry.NewBackoff(time.Second, time.Minute)
	for ctx.Err() == nil {
		if err := s.pass(ctx); err != nil {
			// a sender that was stopped is no failure of the storage
			if ctx.Err() == nil {
				if log, n := s.failures.Fail(time.Now()); log {
					logging.Ctx(ctx).ErrorCtx(ctx).Err(err).Int("failures", n).Msg("could not follow the schedules for the webhooks; trying again")
				}
			}
			retry.Sleep(ctx, backoff.Wait())
			continue
		}
		backoff.Reset()
		if n, reported := s.failures.OK(); reported {
			logging.Ctx(ctx).InfoCtx(ctx).Int("failures", n).Msg("follows the schedules for the webhooks after earlier failures")
		}

		wait := maxScheduleWait
		for _, bound := range s.next {
			wait = min(wait, time.Until(bound))
		}
		select {
		case <-ctx.Done():
		case <-s.chamberChanges.signal:
		case <-time.After(wait):
		}
	}
}

// pass leaves the notes of the bounds that have passed since the last pass.
// When it fails, the next one starts from the same time, so it leaves out
// none, though it may leave some again.
func (s *schedules) pass(ctx context.Context) error {
	if s.through.IsZero() {
		through, err := s.resume(ctx)
		if err != nil {
			return err
		}
		s.through = through
	}
	// Before the reads: a chamber written during them with a bound that
	// passes meanwhile leaves a note of its own, sent after the bound.
	now := wallClock()
	if s.through.After(now) {
		// The clock was set back, and will pass again the bounds since now,
		// which the chambers were read without.
		s.through = now
		s.chamberChanges.wakeAll()
	}
	if err := s.refresh(ctx); err != nil {
		return err
	}
	var passed []string
	for p, bound := range s.next {
		if !bound.After(now) {
			passed = append(passed, p)
		}
	}
	if len(passed) > 0 {
		if err := s.leaveNotes(ctx, passed, now); err != nil {
			return err
		}
		if err := s.save(ctx, now); err != nil {
			return err
		}
	}
	s.through = now
	if len(passed) > 0 {
		s.chamberChanges.wake(passed...) // to find each one's next bound
	}
	return nil
}

// resume returns the time to start from: the last sender's progress, or now,
// which it stores, when there is none to use. Progress later than now, by a
// clock ahead of this one's, is not used: it would leave out every bound
// until then.
func (s *schedules) resume(ctx context.Context) (time.Time, error) {
	readCtx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	entry, err := storage.GetOptional(readCtx, s.store, schedulesKey)
	if err != nil {
		return time.Time{}, err
	}
	now := wallClock()
	if entry != nil {
		var stored progress
		if json.Unmarshal(entry.Value, &stored) == nil && !stored.Through.IsZero() && !stored.Through.After(now) {
			return stored.Through, nil
		}
	}
	return now, s.save(ctx, now)
}

func (s *schedules) save(ctx context.Context, through time.Time) error {
	value, err := json.Marshal(progress{Through: through.UTC()})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	return s.store.Put(ctx, storage.StorageEntry{Key: schedulesKey, Value: value})
}

// refresh finds the next bound of each chamber that changed since it last
// did.
func (s *schedules) refresh(ctx context.Context) error {
	paths, all := s.chamberChanges.take()
	if all {
		if err := s.readAll(ctx); err != nil {
			s.chamberChanges.wakeAll()
			return err
		}
		return nil
	}
	for i, p := range paths {
		layer, err := s.read(ctx, p)
		if err != nil {
			s.chamberChanges.wake(paths[i:]...)
			return err
		}
		delete(s.next, p)
		s.see(s.next, layer)
	}
	return nil
}

func (s *schedules) read(ctx context.Context, path string) (storage.Layer, error) {
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	return s.chambers.Layer(ctx, path)
}

// storable reports whether the storage could hold a chamber at path. A
// webhook may name a path that it could not, whose values are then those of
// the chambers above.
func (s *schedules) storable(path string) bool {
	v, ok := s.store.(storage.KeyValidator)
	return !ok || v.ValidateKey(path) == nil
}

// readAll reads every chamber that some webhook hears.
func (s *schedules) readAll(ctx context.Context) error {
	next := map[string]time.Time{}
	above := map[string]storage.Layer{}
	for _, root := range s.roots() {
		// the chambers above, which the root's lineage reads, if any
		_, err := s.chambers.LineageFrom(ctx, func(ctx context.Context, p string) (storage.Layer, error) {
			if layer, ok := above[p]; ok {
				return layer, nil
			}
			if !s.storable(p) {
				return storage.Layer{Path: p}, nil
			}
			layer, err := s.read(ctx, p)
			if err == nil {
				above[p] = layer
				s.see(next, layer)
			}
			return layer, err
		}, root)
		if err != nil {
			return err
		}
		if !s.storable(root) {
			continue
		}
		for entry, err := range entries(ctx, s.store, root) {
			if err != nil {
				return err
			}
			s.see(next, storage.ParseLayer(entry.Key, entry))
		}
	}
	s.next = next
	return nil
}

// roots returns the webhooks' paths, less those below another.
func (s *schedules) roots() []string {
	var paths []string
	for _, h := range s.hooks {
		paths = append(paths, h.paths...)
	}
	slices.Sort(paths)
	var roots []string
	for _, p := range paths {
		if n := len(roots); n == 0 || !strings.HasPrefix(p, roots[n-1]) {
			roots = append(roots, p)
		}
	}
	return roots
}

// see adds the chamber's next bound, if it has one, to next.
func (s *schedules) see(next map[string]time.Time, layer storage.Layer) {
	if layer.Chamber == nil {
		return // none is stored, or it cannot be parsed, and so not served
	}
	if bound := layer.Chamber.NextScheduleChange(s.through); !bound.IsZero() {
		next[layer.Path] = bound
	}
}

// leaveNotes leaves a note of each chamber in paths for the webhooks that
// hear it, saying that it changed at t.
func (s *schedules) leaveNotes(ctx context.Context, paths []string, t time.Time) error {
	var keys []string
	for _, p := range paths {
		keys = append(keys, s.Notes(p, false).Keys()...)
	}
	for chunk := range slices.Chunk(keys, batchSize(s.store)) {
		notes := Notes{keys: chunk}
		updateCtx, cancel := context.WithTimeout(ctx, storageTimeout)
		err := storage.Update(updateCtx, s.store, chunk, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
			return notes.Ops(cur, t)
		})
		cancel()
		if err != nil {
			return err
		}
	}
	// storage that reports no changes does not wake the senders itself
	s.Wake(keys...)
	return nil
}
