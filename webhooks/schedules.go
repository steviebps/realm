package webhooks

import (
	"context"
	"encoding/json"
	"iter"
	"slices"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/retry"
	realm "github.com/steviebps/realm/pkg"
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
	// through is progress.Through, or later: it is stored only once a bound
	// has passed. It is zero until it has been read.
	through time.Time
	// upcoming holds the chambers that some webhook hears and that have a
	// bound after through, by path. They may be shared, so must not be
	// modified (see storage.Chambers.Layer).
	upcoming map[string]*realm.Chamber

	failures retry.FailureLog
}

func (s *schedules) run(ctx context.Context) {
	// no chamber has been read yet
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
		for _, c := range s.upcoming {
			if bound := c.NextScheduleChange(s.through); !bound.IsZero() {
				wait = min(wait, time.Until(bound))
			}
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
		// The clock was set back, and will pass again the bounds since now.
		// Chambers with none after through are not in upcoming.
		s.through = now
		s.chamberChanges.wakeAll()
	}
	if err := s.refresh(ctx); err != nil {
		return err
	}
	var passed []string
	for p, c := range s.upcoming {
		if bound := c.NextScheduleChange(s.through); !bound.IsZero() && !bound.After(now) {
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
	for _, p := range passed {
		if s.upcoming[p].NextScheduleChange(now).IsZero() {
			delete(s.upcoming, p)
		}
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
	var stored progress
	found, err := storage.ReadJSON(readCtx, s.chambers.Store(), schedulesKey, &stored)
	if err != nil && !found {
		return time.Time{}, err
	}
	now := wallClock()
	// an entry that is not progress (found, with an error) is replaced
	if err == nil && !stored.Through.IsZero() && !stored.Through.After(now) {
		return stored.Through, nil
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
	return s.chambers.Store().Put(ctx, storage.StorageEntry{Key: schedulesKey, Value: value})
}

// refresh reads the chambers that changed since it last did.
func (s *schedules) refresh(ctx context.Context) error {
	return s.chamberChanges.drain(func(path string) error {
		ctx, cancel := context.WithTimeout(ctx, storageTimeout)
		defer cancel()
		layer, err := s.chambers.Layer(ctx, path)
		if err == nil {
			s.see(layer)
		}
		return err
	}, func() error {
		var paths []string
		for _, h := range s.hooks {
			paths = append(paths, h.paths...)
		}
		s.upcoming = map[string]*realm.Chamber{}
		for layer, err := range withIdleTimeout(ctx, func(ctx context.Context) iter.Seq2[storage.Layer, error] {
			return s.chambers.Affecting(ctx, paths)
		}) {
			if err != nil {
				return err
			}
			s.see(layer)
		}
		return nil
	})
}

// see takes in the chamber stored at the layer's path.
func (s *schedules) see(layer storage.Layer) {
	// without a Chamber, none is stored, or it cannot be parsed, and so is
	// not served
	if layer.Chamber != nil && !layer.Chamber.NextScheduleChange(s.through).IsZero() {
		s.upcoming[layer.Path] = layer.Chamber
	} else {
		delete(s.upcoming, layer.Path)
	}
}

// leaveNotes leaves a note of each chamber in paths for the webhooks that
// hear it, saying that it changed at t.
func (s *schedules) leaveNotes(ctx context.Context, paths []string, t time.Time) error {
	var keys []string
	for _, p := range paths {
		keys = append(keys, s.Notes(p, false).Keys()...)
	}
	for chunk := range slices.Chunk(keys, batchSize(s.chambers.Store())) {
		notes := Notes{keys: chunk}
		updateCtx, cancel := context.WithTimeout(ctx, storageTimeout)
		err := storage.Update(updateCtx, s.chambers.Store(), chunk, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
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
