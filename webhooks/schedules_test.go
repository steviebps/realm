package webhooks

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// scheduled is a chamber with a rule in effect from start until end, either
// of which may be zero.
func scheduled(start, end time.Time) string {
	window := ""
	for name, t := range map[string]time.Time{"start": start, "end": end} {
		if !t.IsZero() {
			if window != "" {
				window += ","
			}
			window += fmt.Sprintf("%q:%q", name, t.UTC().Format(time.RFC3339Nano))
		}
	}
	return `{"rules":{"banner":{"type":"boolean","value":false,"targeting":[
		{"clauses":[{"attribute":"location","op":"in","values":["a"]}],"value":true,"schedule":{` + window + `}}]}}}`
}

// checkCallTimes checks when the website was called, each time for /prod/a/
// alone.
func checkCallTimes(t *testing.T, calls []call, want ...time.Time) {
	t.Helper()
	var paths [][]string
	for range want {
		paths = append(paths, []string{"/prod/a/"})
	}
	checkCalls(t, calls, paths...)
	for i := range min(len(calls), len(want)) {
		if !calls[i].at.Equal(want[i]) {
			t.Errorf("call %d came at %v, want %v", i+1, calls[i].at, want[i])
		}
	}
}

// TestSchedules checks that a rule that starts, and one that ends, cause a
// call, when they are what the chamber last said, and heard as a write of it
// is.
func TestSchedules(t *testing.T) {
	const settle = 2 * time.Second
	for _, tt := range []struct {
		name string
		// run changes chambers, from now on
		run func(s *server, now time.Time)
		// want is how long from now each call comes
		want []time.Duration
	}{
		{"a start and an end", func(s *server, now time.Time) {
			s.write("/prod/a/", scheduled(now.Add(time.Hour), now.Add(48*time.Hour)), now)
		}, []time.Duration{settle, time.Hour + settle, 48*time.Hour + settle}},
		{"above the webhook's path", func(s *server, now time.Time) {
			s.write("/", scheduled(now.Add(time.Hour), time.Time{}), now)
		}, []time.Duration{settle, time.Hour + settle}},
		{"beside the webhook's path", func(s *server, now time.Time) {
			s.write("/prod/b/", scheduled(now.Add(time.Hour), time.Time{}), now)
		}, nil},
		{"one that has passed", func(s *server, now time.Time) {
			s.write("/prod/a/", scheduled(now.Add(-time.Hour), time.Time{}), now)
		}, []time.Duration{settle}},
		{"moved", func(s *server, now time.Time) {
			s.write("/prod/a/", scheduled(now.Add(time.Hour), time.Time{}), now)
			time.Sleep(30 * time.Minute)
			s.write("/prod/a/", scheduled(now.Add(2*time.Hour), time.Time{}), now)
		}, []time.Duration{settle, 30*time.Minute + settle, 2*time.Hour + settle}},
		{"removed", func(s *server, now time.Time) {
			s.write("/prod/a/", scheduled(now.Add(time.Hour), time.Time{}), now)
			time.Sleep(30 * time.Minute)
			s.change("/prod/a/")
		}, []time.Duration{settle, 30*time.Minute + settle}},
		{"a chamber that cannot be read", func(s *server, now time.Time) {
			if err := s.store.Put(context.Background(), storage.StorageEntry{Key: "/prod/a/x/", Value: []byte(`{"rules":3}`)}); err != nil {
				s.t.Error(err)
			}
			s.write("/prod/a/", scheduled(now.Add(time.Hour), time.Time{}), now)
		}, []time.Duration{settle, time.Hour + settle}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site := &website{}
				s := newServer(t, newMemory(), site.as("a"), "/prod/a/").start()
				synctest.Wait()
				now := time.Now()
				tt.run(s, now)
				time.Sleep(100 * time.Hour)
				var want []time.Time
				for _, d := range tt.want {
					want = append(want, now.Add(d))
				}
				checkCallTimes(t, site.received(), want...)
				checkNotes(t, s)
			})
		})
	}
}

// TestSchedulesShareACall checks that rules of many chambers that start
// together cause one call, and more of them than fit one transaction.
func TestSchedulesShareACall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
		paths := manyPaths(3 * maxBatch)
		for _, p := range paths {
			s.write(p, scheduled(time.Now().Add(time.Hour), time.Time{}), time.Now())
		}
		time.Sleep(2 * time.Hour)
		checkCalls(t, site.received(), paths, paths)
		checkNotes(t, s)
	})
}

// TestSchedulePassesWithoutServer checks that a rule that starts while no
// server is running causes a call once one is, and only once.
func TestSchedulePassesWithoutServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		start := func() *server { return newServer(t, store, site.as("a"), "/prod/a/").start() }
		began := time.Now()
		s := start()
		s.write("/prod/a/", scheduled(began.Add(time.Hour), time.Time{}), began)
		time.Sleep(time.Minute)
		s.halt()
		time.Sleep(24 * time.Hour)
		back := time.Now()
		s = start()
		time.Sleep(time.Minute)
		s.halt()
		s = start()
		time.Sleep(time.Minute)
		checkCallTimes(t, site.received(), began.Add(2*time.Second), back.Add(2*time.Second))
		checkNotes(t, s)
	})
}

// TestScheduleTakenOver checks that when the sender dies as a rule starts,
// before or after it leaves the note, the next one makes the call.
func TestScheduleTakenOver(t *testing.T) {
	for _, tt := range []struct {
		name string
		// died is when the sender died, after the rule started
		died time.Duration
	}{
		{"before the note", -time.Second},
		{"before the call", time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site := newMemory(), &website{}
				conn := &mortal{sharedStorage: store}
				a := newServer(t, conn, site.as("a"), "/prod/a/").start()
				time.Sleep(time.Second)
				b := newServer(t, store, site.as("b"), "/prod/a/").start()
				starts := time.Now().Add(time.Hour)
				b.write("/prod/a/", scheduled(starts, time.Time{}), time.Now())
				time.Sleep(time.Until(starts.Add(tt.died)))
				conn.kill()
				a.halt()
				time.Sleep(time.Hour)
				calls := site.received()
				checkCalls(t, calls, []string{"/prod/a/"}, []string{"/prod/a/"})
				if last := calls[len(calls)-1]; last.server != "b" || last.at.Before(starts) {
					t.Errorf("the last call was made by %s, %v after the rule started", last.server, last.at.Sub(starts))
				}
				checkNotes(t, b)
			})
		})
	}
}

// TestSchedulesWithStorageDown checks that a rule that starts while the
// storage fails, or hangs, causes a call once it is back.
func TestSchedulesWithStorageDown(t *testing.T) {
	for name, set := range map[string]func(m *memory, broken bool){
		"down": (*memory).setDown,
		"hung": (*memory).setHung,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site := newMemory(), &website{}
				s := newServer(t, store, site.as("a"), "/prod/a/")
				s.hooks.lease = nil // as storage without replicas has none to lose
				s.start()
				starts := time.Now().Add(time.Hour)
				s.write("/prod/a/", scheduled(starts, time.Time{}), time.Now())
				time.Sleep(time.Until(starts.Add(-time.Minute)))
				set(store, true)
				time.Sleep(10 * time.Minute)
				set(store, false)
				back := time.Now()
				time.Sleep(time.Hour)
				calls := site.received()
				checkCalls(t, calls, []string{"/prod/a/"}, []string{"/prod/a/"})
				if d := calls[len(calls)-1].at.Sub(back); d < 0 || d > 2*time.Minute {
					t.Errorf("the call came %v after the storage was back", d)
				}
				checkNotes(t, s)
			})
		})
	}
}

// TestScheduleProgress checks where a new sender starts from: where the last
// one got to, but never from later than now, as it may read when the last
// one's clock was ahead, or someone else wrote it.
func TestScheduleProgress(t *testing.T) {
	for _, tt := range []struct {
		name string
		// stored is the progress stored, given the time now
		stored func(now time.Time) string
		// calls are how many are made: the rules of /prod/a/ start an hour
		// ago and in an hour.
		calls int
	}{
		{"none", nil, 1},
		{"before the last start", func(now time.Time) string {
			return fmt.Sprintf(`{"through":%q}`, now.Add(-2*time.Hour).Format(time.RFC3339))
		}, 2},
		{"after it", func(now time.Time) string {
			return fmt.Sprintf(`{"through":%q}`, now.Add(-time.Minute).Format(time.RFC3339))
		}, 1},
		{"in the future", func(now time.Time) string {
			return fmt.Sprintf(`{"through":%q}`, now.Add(1000*time.Hour).Format(time.RFC3339))
		}, 1},
		{"not progress", func(time.Time) string { return `"what is this"` }, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site, now := newMemory(), &website{}, time.Now()
				put := func(key, value string) {
					if err := store.Put(context.Background(), storage.StorageEntry{Key: key, Value: []byte(value)}); err != nil {
						t.Fatal(err)
					}
				}
				put("/prod/a/", scheduled(now.Add(-time.Hour), now.Add(time.Hour)))
				if tt.stored != nil {
					put(schedulesKey, tt.stored(now))
				}
				// a restart in between: what was stored must not matter again
				s := newServer(t, store, site.as("a"), "/prod/a/").start()
				time.Sleep(30 * time.Minute)
				s.halt()
				time.Sleep(time.Hour)
				newServer(t, store, site.as("a"), "/prod/a/").start()
				time.Sleep(time.Hour)
				if calls := site.received(); len(calls) != tt.calls {
					t.Errorf("%d calls, want %d", len(calls), tt.calls)
				}
			})
		})
	}
}

// TestSchedulesAfterClockSetBack checks that a rule that starts between the
// time a sender's clock is set back to and the time it had got to leaves a
// note, though the chamber was read before.
func TestSchedulesAfterClockSetBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newServer(t, newMemory(), (&website{}).as("a"), "/prod/a/")
		s := &schedules{Webhooks: srv.hooks, store: srv.store, through: time.Now().Add(time.Hour)}
		pass := func() {
			t.Helper()
			if err := s.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		chamber := storage.StorageEntry{Key: "/prod/a/", Value: []byte(scheduled(time.Now().Add(30*time.Minute), time.Time{}))}
		if err := srv.store.Put(t.Context(), chamber); err != nil {
			t.Fatal(err)
		}
		pass()
		if notes := srv.notes(); len(notes) != 0 {
			t.Fatalf("notes of %v before the rule started", notes)
		}
		time.Sleep(30 * time.Minute)
		pass()
		if notes := srv.notes(); !slices.Equal(notes, []string{"/prod/a/"}) {
			t.Errorf("notes of %v once the rule started, want one of /prod/a/", notes)
		}
	})
}
