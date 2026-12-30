package http

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/evaluations/evaluationstest"
	"github.com/steviebps/realm/pkg/storage"
)

// historyStore is storage that keeps a history of its changes, and can scan, as
// Postgres and etcd do, under a test's control. Each write through it is a
// revision; those a test makes to the Scanner inside are known to nobody.
type historyStore struct {
	storage.Scanner
	// failReads has every read of a chamber fail, and failLists every listing.
	failReads, failLists atomic.Bool
	// failHistory has the next ChangedSince fail.
	failHistory atomic.Bool
	// afterList runs once, when the next listing has ended.
	afterList atomic.Pointer[func()]

	mu  sync.Mutex
	rev uint64
	// log holds the revisions that changed something, the oldest first.
	log []storage.Revision
	// pruned is the revision up to which the history is gone.
	pruned uint64
	feeds  []chan storage.Revision
	// unheard holds what the feeds have yet to report while they are held.
	unheard []storage.Revision
	held    bool
	// lists counts the times each subtree was listed, by root.
	lists map[string]int
}

// newHistoryStore returns a historyStore that holds the chambers of
// subtreeTree, for the test of a synctest bubble.
func newHistoryStore(t *testing.T) *historyStore {
	t.Helper()
	s := &historyStore{Scanner: newBigCache(t).(storage.Scanner), lists: map[string]int{}}
	// the cache's cleanup goroutine must end before the bubble does
	t.Cleanup(func() { s.Close(context.Background()) })
	storeSubtree(t, s)
	return s
}

func (s *historyStore) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if s.failReads.Load() {
		return nil, errors.New("storage unavailable")
	}
	return s.Scanner.Get(ctx, key)
}

func (s *historyStore) Scan(ctx context.Context, prefix string) iter.Seq2[*storage.StorageEntry, error] {
	return func(yield func(*storage.StorageEntry, error) bool) {
		if s.failReads.Load() {
			yield(nil, errors.New("storage unavailable"))
			return
		}
		s.Scanner.Scan(ctx, prefix)(yield)
	}
}

func (s *historyStore) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		s.mu.Lock()
		s.lists[prefix]++
		s.mu.Unlock()
		if s.failLists.Load() {
			yield("", errors.New("storage unavailable"))
			return
		}
		s.Scanner.ScanKeys(ctx, prefix)(yield)
		if then := s.afterList.Swap(nil); then != nil {
			(*then)()
		}
	}
}

// listed returns how many times the subtree at root was listed since the last
// call.
func (s *historyStore) listed(root string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.lists[root]
	delete(s.lists, root)
	return n
}

func (s *historyStore) Put(ctx context.Context, e storage.StorageEntry) error {
	err := s.Scanner.Put(ctx, e)
	s.commit(e.Key)
	return err
}

func (s *historyStore) Delete(ctx context.Context, key string) error {
	err := s.Scanner.Delete(ctx, key)
	s.commit(key)
	return err
}

// commit makes a revision that changed keys.
func (s *historyStore) commit(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev++
	r := storage.Revision{Rev: s.rev, Keys: keys}
	s.log = append(s.log, r)
	s.report(r)
}

// report has the feeds report r. The caller holds s.mu.
func (s *historyStore) report(r storage.Revision) {
	if s.held {
		s.unheard = append(s.unheard, r)
		return
	}
	for _, feed := range s.feeds {
		feed <- r
	}
}

// hold keeps the feeds from reporting anything until release.
func (s *historyStore) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

// release has the feeds report what they were kept from or, when missed is
// set, that they missed it.
func (s *historyStore) release(missed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unheard := s.unheard
	s.held, s.unheard = false, nil
	if missed {
		unheard = []storage.Revision{{Rev: s.rev, Missed: true}}
	}
	for _, r := range unheard {
		s.report(r)
	}
}

// prune drops the history so far.
func (s *historyStore) prune() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruned, s.log = s.rev, nil
}

// goBack takes the storage back to the revision rev, as restoring a backup
// does, without telling the feeds. Its chambers are left to the test, so its
// history starts after rev.
func (s *historyStore) goBack(rev uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev, s.pruned, s.log = rev, rev+1, nil
}

// shaken holds the paths shake changes: chambers of the subtree at
// /prod/tenants/, those it inherits from, and one elsewhere.
var shaken = []string{"/", "/prod/", "/prod/tenants/", "/prod/tenants/a/", "/prod/tenants/a/x/", "/prod/tenants/a/x/1/", "/prod/tenants/a/y/", "/prod/tenants/b/", "/prod/tenants/b/x/", "/elsewhere/"}

// shake does one of the things, at random, that storage goes through while
// streams resume: a chamber is written or deleted, or metadata is, the feed
// falls behind, catches up, or misses changes, or the history is pruned.
func (s *historyStore) shake(t *testing.T, rnd *rand.Rand) {
	t.Helper()
	path := shaken[rnd.IntN(len(shaken))]
	switch n := rnd.IntN(60); {
	case n < 2:
		s.commit(storage.ReservedPrefix + "history/x")
	case n < 33:
		mustPutRaw(t, s, path, fmt.Sprintf(`{"rules":{"limit":{"type":"number","value":%d}}}`, rnd.IntN(3)))
	case n < 48:
		// deleting what is not there is a revision too
		if err := s.Delete(context.Background(), path); err != nil && !errors.As(err, new(*storage.NotFoundError)) {
			t.Fatal(err)
		}
	case n < 53:
		s.hold()
	case n < 58:
		s.release(rnd.IntN(2) == 0)
	default:
		s.prune()
	}
}

// restore takes the storage back by up to ten revisions, with some chamber
// changed, and has the feeds report that they missed changes.
func (s *historyStore) restore(t *testing.T, rnd *rand.Rand) {
	t.Helper()
	s.goBack(s.rev - min(s.rev-1, uint64(rnd.IntN(10))))
	mustPutRaw(t, s.Scanner, shaken[rnd.IntN(len(shaken))], `{"rules":{}}`)
	s.release(true)
}

func (s *historyStore) Watch(context.Context) <-chan storage.Change { return nil }

func (s *historyStore) WatchRevisions(ctx context.Context) <-chan storage.Revision {
	s.mu.Lock()
	defer s.mu.Unlock()
	// with room for all that a test changes while the server is busy
	feed := make(chan storage.Revision, 4096)
	s.feeds = append(s.feeds, feed)
	s.report(storage.Revision{Rev: s.rev})
	context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.feeds = slices.DeleteFunc(s.feeds, func(f chan storage.Revision) bool { return f == feed })
		close(feed)
	})
	return feed
}

func (s *historyStore) Head(context.Context) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rev, nil
}

func (s *historyStore) ChangedSince(_ context.Context, rev uint64, root string, limit int) (storage.Changes, error) {
	if s.failHistory.Swap(false) {
		return storage.Changes{}, errors.New("storage unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := storage.Changes{Head: s.rev}
	if rev > s.rev || rev < s.pruned {
		c.Unknown = true
		return c, nil
	}
	for _, r := range s.log {
		for _, key := range r.Keys {
			related := strings.HasPrefix(key, root) || strings.HasPrefix(root, key)
			if r.Rev > rev && related && !storage.IsReservedPath(key) && !slices.Contains(c.Keys, key) {
				c.Keys = append(c.Keys, key)
			}
		}
	}
	if len(c.Keys) > limit {
		c.Keys, c.TooMany = nil, true
	}
	return c, nil
}

// serveHistory starts a server of s, whose config configure may change, in the
// bubble of t, and returns a client of it once the server has heard which
// revision the storage is at, unless the feeds are held.
func serveHistory(t *testing.T, s *historyStore, configure func(*HandlerConfig)) *http.Client {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	config := HandlerConfig{Chambers: storage.NewChambers(s, true), Version: "v1"}
	if configure != nil {
		configure(&config)
	}
	h, err := NewHandler(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	c := httptest.NewTestServer(t, h).Client()
	synctest.Wait()
	return c
}

// tenants is the URL of a stream of the subtree at /prod/tenants/, which
// holds five views. The clients serveHistory returns reach their server
// whatever the host.
const tenants = "http://realm.test/v1/chambers/prod/tenants/?subtree=true&watch=true"

// since returns the URL of a stream that continues the one at stream from
// position.
func since(stream, position string) string {
	return stream + "&since=" + url.QueryEscape(position)
}

// eventsSoFar returns the events already received, once the server has nothing
// left to do before its next timer. Its caller is in a synctest bubble.
func eventsSoFar(events <-chan sseEvent) []sseEvent {
	synctest.Wait()
	var got []sseEvent
	for len(events) > 0 {
		got = append(got, <-events)
	}
	return got
}

// expectSoFar checks that eventsSoFar are want.
func expectSoFar(t *testing.T, events <-chan sseEvent, want ...string) {
	t.Helper()
	var got []string
	for _, ev := range eventsSoFar(events) {
		got = append(got, ev.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("events =\n  %q\nwant\n  %q", got, want)
	}
}

// resumes returns how many streams have come to each outcome in this process.
func resumes(t *testing.T) map[resumeOutcome]int64 {
	t.Helper()
	n := map[resumeOutcome]int64{}
	for _, dp := range evaluationstest.Points(t, "realm.server.streams.resumes") {
		outcome, _ := dp.Attributes.Value("outcome")
		n[resumeOutcome(outcome.AsString())] = dp.Value
	}
	return n
}

// expectResume checks that the only stream asked to resume since before was
// taken had the outcome want.
func expectResume(t *testing.T, before map[resumeOutcome]int64, want resumeOutcome) {
	t.Helper()
	got := resumes(t)
	for outcome, n := range before {
		got[outcome] -= n
	}
	maps.DeleteFunc(got, func(_ resumeOutcome, n int64) bool { return n == 0 })
	if !maps.Equal(got, map[resumeOutcome]int64{want: 1}) {
		t.Errorf("counted %v, want one %s", got, want)
	}
}

// expectOutcomes checks that streams have come, since before was taken, to each
// outcome that what happens to storage can lead to.
func expectOutcomes(t *testing.T, before map[resumeOutcome]int64) {
	t.Helper()
	after := resumes(t)
	for _, outcome := range []resumeOutcome{outcomeResumed, outcomeBehind, outcomeExpired, outcomeAhead, outcomeHistoryGone, outcomeTooManyChanges, outcomeRootChanged} {
		if after[outcome] == before[outcome] {
			t.Errorf("no stream had the outcome %s: the test does not reach it", outcome)
		}
	}
}

// TestResumeSubtreeStream checks what a client is sent that comes back with
// the position it was last given, after what happened while it was away: what
// changed meanwhile, or every view when the server cannot tell what did.
func TestResumeSubtreeStream(t *testing.T) {
	limitDirtyPaths(t, 3)
	put := func(paths ...string) func(*testing.T, *historyStore) {
		return func(t *testing.T, s *historyStore) {
			for _, p := range paths {
				mustPutRaw(t, s, p, `{"rules":{"limit":{"type":"number","value":7}}}`)
			}
		}
	}
	remove := func(t *testing.T, s *historyStore, path string) {
		t.Helper()
		if err := s.Delete(context.Background(), path); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		// away is what happens while the client is away.
		away func(*testing.T, *historyStore)
		// reconnect configures the server it comes back to, when that is
		// another one.
		reconnect func(*HandlerConfig)
		// stream is what it opens, tenants unless set.
		stream string
		// position returns what it sends, unless that is the position given.
		position func(given position) string
		outcome  resumeOutcome
		// want is what it is sent when it resumes. Otherwise it is sent what a
		// new client is.
		want []string
	}{
		{name: "nothing changed", outcome: outcomeResumed, want: []string{"resumed 5"}},
		{
			name: "changes elsewhere", away: put("/prod-eu/", "/dev/", "/dev/a/", "/dev/b/"),
			outcome: outcomeResumed, want: []string{"resumed 5"},
		},
		{
			name: "metadata changed", away: func(_ *testing.T, s *historyStore) { s.commit(storage.ReservedPrefix + "history/x") },
			outcome: outcomeResumed, want: []string{"resumed 5"},
		},
		{
			name: "a chamber changed", away: put("/prod/tenants/t-2/"),
			outcome: outcomeResumed,
			want:    []string{"chamber /prod/tenants/t-2/={beta:false limit:7 theme:classic}", "resumed 5"},
		},
		{
			name: "a chamber above others changed", away: put("/prod/tenants/t-1/"),
			outcome: outcomeResumed,
			want: []string{
				"chamber /prod/tenants/t-1/={beta:false limit:7 theme:classic}",
				"chamber /prod/tenants/t-1/loc-1/={beta:true limit:7 theme:classic}",
				"chamber /prod/tenants/t-1/loc-2/={beta:false limit:7 theme:classic}",
				"resumed 5",
			},
		},
		{
			name: "one chamber was created and one deleted",
			away: func(t *testing.T, s *historyStore) {
				put("/prod/tenants/t-3/loc-1/")(t, s)
				remove(t, s, "/prod/tenants/t-2/")
				remove(t, s, "/prod/tenants/t-1/loc-1/")
			},
			outcome: outcomeResumed,
			want: []string{
				"deleted /prod/tenants/t-1/loc-1/",
				"deleted /prod/tenants/t-2/",
				"chamber /prod/tenants/t-3/loc-1/={beta:false limit:7 theme:classic}",
				"resumed 4",
			},
		},
		{
			// what is below it may have been sent while it was there
			name: "a chamber was deleted and created again",
			away: func(t *testing.T, s *historyStore) {
				remove(t, s, "/prod/tenants/t-1/")
				mustPutRaw(t, s, "/prod/tenants/t-1/", `{"rules":{"limit":{"type":"number","value":1000}}}`)
			},
			outcome: outcomeResumed,
			want: []string{
				"chamber /prod/tenants/t-1/={beta:false limit:1000 theme:classic}",
				"chamber /prod/tenants/t-1/loc-1/={beta:true limit:1000 theme:classic}",
				"chamber /prod/tenants/t-1/loc-2/={beta:false limit:1000 theme:classic}",
				"resumed 5",
			},
		},
		{
			name: "a chamber was created and deleted again",
			away: func(t *testing.T, s *historyStore) {
				put("/prod/tenants/t-3/")(t, s)
				remove(t, s, "/prod/tenants/t-3/")
			},
			outcome: outcomeResumed,
			want:    []string{"deleted /prod/tenants/t-3/", "resumed 5"},
		},
		{name: "a chamber above the root changed", away: put("/prod/"), outcome: outcomeRootChanged},
		{name: "the root changed", away: put("/prod/tenants/"), outcome: outcomeRootChanged},
		{name: "too much changed", away: put("/prod/tenants/a/", "/prod/tenants/b/", "/prod/tenants/c/", "/prod/tenants/d/"), outcome: outcomeTooManyChanges},
		{
			name: "the history is gone",
			away: func(t *testing.T, s *historyStore) {
				put("/prod/tenants/t-2/")(t, s)
				s.prune()
			},
			outcome: outcomeHistoryGone,
		},
		{
			name:    "the storage fails to say what changed",
			away:    func(_ *testing.T, s *historyStore) { s.failHistory.Store(true) },
			outcome: outcomeHistoryFailed,
		},
		{
			name: "a backup was restored",
			away: func(t *testing.T, s *historyStore) {
				mustPutRaw(t, s.Scanner, "/prod/tenants/t-2/", `{"rules":{}}`)
				s.goBack(3)
				s.release(true)
				mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`)
			},
			outcome: outcomeAhead,
		},
		{
			name:    "its last whole snapshot is too old",
			away:    func(*testing.T, *historyStore) { time.Sleep(DefaultResumeStreamsFor + time.Second) },
			outcome: outcomeExpired,
		},
		{name: "another version", reconnect: func(c *HandlerConfig) { c.Version = "v2" }, outcome: outcomeMismatch},
		{
			name:      "chambers that do not inherit",
			reconnect: func(c *HandlerConfig) { c.Chambers = storage.NewChambers(c.Chambers.Store(), false) },
			outcome:   outcomeMismatch,
		},
		{name: "another root", stream: strings.Replace(tenants, "tenants/", "", 1), outcome: outcomeMismatch},
		{name: "a server that does not resume", reconnect: func(c *HandlerConfig) { c.ResumeStreamsFor = -1 }, outcome: outcomeOff},
		{name: "a made-up position", position: func(position) string { return "49" }, outcome: outcomeInvalid},
		{
			name: "a whole snapshot in the future, by another server's clock",
			position: func(p position) string {
				p.full += int64((2 * DefaultResumeStreamsFor).Seconds())
				return p.String()
			},
			outcome: outcomeExpired,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				_, synced := visit(t, c, tenants)
				position := synced.data.Position
				given, ok := parsePosition(position)
				if synced.data.Resumed || !ok {
					t.Fatalf("a new client's synced = %s", synced.raw)
				}

				if tt.away != nil {
					tt.away(t, s)
				}
				if tt.reconnect != nil {
					c = serveHistory(t, s, tt.reconnect)
				}
				stream := tenants
				if tt.stream != "" {
					stream = tt.stream
				}
				if tt.position != nil {
					position = tt.position(given)
				}
				want := tt.want
				if want == nil {
					synctest.Wait() // until the server has heard of the changes
					want, _ = visit(t, c, stream)
				}

				before := resumes(t)
				got, synced := visit(t, c, since(stream, position))
				if !slices.Equal(got, want) {
					t.Errorf("sent\n  %q\nwant\n  %q", got, want)
				}
				expectResume(t, before, tt.outcome)

				// whatever happened, the next stream continues from there
				if tt.outcome == outcomeOff {
					if synced.data.Position != "" {
						t.Errorf("a server that does not resume gives a position: %s", synced.raw)
					}
					return
				}
				events, _ := openStreamOf(t, c, since(stream, synced.data.Position))
				if ev := nextEvent(t, events); !ev.data.Resumed {
					t.Errorf("then sent %s first, want synced alone", ev)
				}
			})
		})
	}
}

// TestResumeAfterMissedChanges verifies that a server that finds out, as a
// stream resumes, that it missed changes itself sends the client every view.
func TestResumeAfterMissedChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)

		s.hold()
		mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`)
		time.AfterFunc(time.Second, func() { s.release(true) })
		before := resumes(t)
		events, _ := openStreamOf(t, c, since(tenants, synced.data.Position))
		got, _ := eventsUntil(t, events, "synced")
		if len(got) != 6 || got[5] != "synced 5" {
			t.Errorf("sent %q, want every view", got)
		}
		expectResume(t, before, outcomeMissedChanges)
		// the stream then goes on as any other
		mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`)
		time.Sleep(heartbeatInterval)
		expectSoFar(t, events, "position")
	})
}

// TestResumeAfterTooManyChanges verifies that a server that hears of more
// changes than it keeps track of, as a stream resumes, sends the client every
// view.
func TestResumeAfterTooManyChanges(t *testing.T) {
	limitDirtyPaths(t, 2)
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)

		// Another application's revision, which the feed reports with realm's
		// next. The stream learns of it as it opens, and waits.
		s.mu.Lock()
		s.rev++
		s.mu.Unlock()
		time.AfterFunc(time.Second, func() {
			created := []string{"/prod/tenants/new-1/", "/prod/tenants/new-2/", "/prod/tenants/new-3/"}
			for _, path := range created {
				// one that fails is missing from what is sent
				_ = s.Scanner.Put(context.Background(), storage.StorageEntry{Key: path, Value: []byte(`{"rules":{}}`)})
			}
			s.commit(created...)
		})
		before := resumes(t)
		if got, _ := visit(t, c, since(tenants, synced.data.Position)); len(got) != 9 || got[8] != "synced 8" {
			t.Errorf("sent %q, want every view", got)
		}
		expectResume(t, before, outcomeTooManyChanges)
	})
}

// TestResumeOnEmptiedStorage verifies that a client is sent every view, without
// a position, once the storage went back to no revision at all: an operator
// emptied it, say.
func TestResumeOnEmptiedStorage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)
		s.goBack(0)
		s.release(true)
		synctest.Wait()

		before := resumes(t)
		got, synced := visit(t, c, since(tenants, synced.data.Position))
		if len(got) != 6 || got[5] != "synced 5" || synced.data.Position != "" {
			t.Errorf("sent %q, then %s, want every view and no position", got, synced.raw)
		}
		expectResume(t, before, outcomeAhead)
	})
}

// TestResumeWaitsForTheFeed verifies that a server that has yet to hear of
// changes the storage holds never sends views older than those the client may
// have: it waits for its feed, and refuses the stream when that takes long.
func TestResumeWaitsForTheFeed(t *testing.T) {
	tests := []struct {
		name string
		// position is what the client sends, the last position it was given when
		// this is empty: whatever it is, the server waits.
		position string
		// behind takes the feed behind the storage.
		behind func(*testing.T, *historyStore)
		// after is when the feed catches up; never when 0.
		after time.Duration
		// takes is how long the server takes to answer.
		takes  time.Duration
		status int
		want   []string
	}{
		{
			name:   "the feed catches up",
			behind: func(t *testing.T, s *historyStore) { mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`) },
			after:  2 * time.Second, takes: 2 * time.Second,
			status: http.StatusOK,
			want:   []string{"chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}", "resumed 5"},
		},
		{
			name:   "the feed is stuck",
			behind: func(t *testing.T, s *historyStore) { mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`) },
			takes:  resumeWait, status: http.StatusServiceUnavailable,
		},
		{
			name:     "the feed is stuck, and the position cannot be used",
			position: "none",
			behind:   func(t *testing.T, s *historyStore) { mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`) },
			takes:    resumeWait, status: http.StatusServiceUnavailable,
		},
		{
			name:   "the storage went back, and the feed does not know yet",
			behind: func(_ *testing.T, s *historyStore) { s.goBack(3) },
			status: http.StatusServiceUnavailable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				_, synced := visit(t, c, tenants)
				position := cmp.Or(tt.position, synced.data.Position)

				s.hold()
				tt.behind(t, s)
				if tt.after != 0 {
					time.AfterFunc(tt.after, func() { s.release(false) })
				}
				before, start := resumes(t), time.Now()
				req, _ := http.NewRequest(http.MethodGet, since(tenants, position), nil)
				resp, _ := requestStream(t, c, req)
				if took := time.Since(start); took != tt.takes || resp.StatusCode != tt.status {
					t.Errorf("answered %d after %v, want %d after %v", resp.StatusCode, took, tt.status, tt.takes)
				}
				if tt.status == http.StatusOK {
					if got, _ := eventsUntil(t, sseEvents(resp.Body), "synced"); !slices.Equal(got, tt.want) {
						t.Errorf("sent %q, want %q", got, tt.want)
					}
					expectResume(t, before, outcomeResumed)
					return
				}
				expectResume(t, before, outcomeBehind)
				if after := resp.Header.Get("Retry-After"); after != "1" {
					t.Errorf("Retry-After = %q, want 1", after)
				}
				if !resp.Close {
					t.Error("the connection stays open, on which the client would try this server again")
				}
				body, _ := io.ReadAll(resp.Body)
				if !strings.Contains(string(body), errBehind.Error()) {
					t.Errorf("body = %s, want why", body)
				}

				// a new client has no views to go back from
				events, _ := openStreamOf(t, c, tenants)
				if got, _ := eventsUntil(t, events, "synced"); len(got) != 6 {
					t.Errorf("a new client is sent %q", got)
				}
			})
		})
	}
}

// TestLeavingWhileResumeWaits verifies that a client that leaves while the server
// catches up with the storage is not counted as refused.
func TestLeavingWhileResumeWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)
		s.hold()
		mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`)

		before := resumes(t)
		ctx, cancel := context.WithTimeout(t.Context(), resumeWait/2)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, since(tenants, synced.data.Position), nil)
		if _, err := c.Do(req); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the client had an answer before it left: %v", err)
		}
		synctest.Wait()
		if after := resumes(t); !maps.Equal(after, before) {
			t.Errorf("counted %v, want %v as before", after, before)
		}
	})
}

// TestResumingStreamsShareTheListing verifies that the clients of a server
// that went away, which all reconnect to another at once, do not each have it
// list the subtree, whether they resume or are sent every view.
func TestResumingStreamsShareTheListing(t *testing.T) {
	for name, tt := range map[string]struct {
		position func(string) string
		last     string
	}{
		"resuming":     {func(position string) string { return position }, "resumed 5"},
		"not resuming": {func(string) string { return "none" }, "synced 5"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				_, synced := visit(t, c, tenants)
				s.listed("/prod/tenants/")
				for range 10 {
					events, _ := openStreamOf(t, c, since(tenants, tt.position(synced.data.Position)))
					if got, _ := eventsUntil(t, events, "synced"); got[len(got)-1] != tt.last {
						t.Errorf("sent %q, want %q last", got, tt.last)
					}
				}
				if n := s.listed("/prod/tenants/"); n != 1 {
					t.Errorf("10 streams listed the subtree %d times, want 1", n)
				}
			})
		})
	}
}

// TestNotResumingListsAfresh verifies that a stream that does not wait until its
// server has heard of every change is sent the subtree as it is, whatever other
// streams have listed and read: one that has no position, and any on a server
// that does not resume streams.
func TestNotResumingListsAfresh(t *testing.T) {
	asking := since(tenants, "1.1.1798416000.5c1d9e02")
	for _, tt := range []struct {
		name, stream string
		off          bool
	}{
		{"no position", tenants, false},
		{"no position, and resuming is off", tenants, true},
		{"resuming is off", asking, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, func(c *HandlerConfig) {
					if tt.off {
						c.ResumeStreamsFor = -1
					}
				})
				visit(t, c, tt.stream)

				// made through another server, which this one has yet to hear of
				s.hold()
				mustPutRaw(t, s, "/prod/tenants/t-3/", `{"rules":{}}`)
				if err := s.Delete(context.Background(), "/prod/tenants/t-2/"); err != nil {
					t.Fatal(err)
				}
				want := []string{
					"chamber /prod/tenants/={beta:false limit:500 theme:classic}",
					"chamber /prod/tenants/t-1/={beta:false limit:1000 theme:classic}",
					"chamber /prod/tenants/t-1/loc-1/={beta:true limit:1000 theme:classic}",
					"chamber /prod/tenants/t-1/loc-2/={beta:false limit:1000 theme:classic}",
					"chamber /prod/tenants/t-3/={beta:false limit:500 theme:classic}",
					"synced 5",
				}
				if got, _ := visit(t, c, tt.stream); !slices.Equal(got, want) {
					t.Errorf("sent\n  %q\nwant\n  %q", got, want)
				}
			})
		})
	}
}

// TestResumeOnAServerThatLags verifies that a client is told of the chambers
// it should know of although the server, which has yet to hear of the last
// changes, listed them before: it waits until it has.
func TestResumeOnAServerThatLags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)
		position, _ := parsePosition(synced.data.Position)
		// another client's stream has the server list the subtree
		visit(t, c, since(tenants, synced.data.Position))

		s.hold()
		mustPutRaw(t, s, "/prod/tenants/t-3/", `{"rules":{}}`)
		mustPutRaw(t, s, "/prod/tenants/t-4/", `{"rules":{}}`)
		if err := s.Delete(context.Background(), "/prod/tenants/t-2/"); err != nil {
			t.Fatal(err)
		}
		// the client was sent all of it by a server that does not lag
		position.rev = s.rev
		time.AfterFunc(time.Second, func() { s.release(false) })
		want := []string{
			"deleted /prod/tenants/t-2/",
			"chamber /prod/tenants/t-3/={beta:false limit:500 theme:classic}",
			"chamber /prod/tenants/t-4/={beta:false limit:500 theme:classic}",
			"resumed 6",
		}
		if got, _ := visit(t, c, since(tenants, position.String())); !slices.Equal(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
	})
}

// scanAlways has every stream that resumes scan the subtree, however few of its
// views it needs, until t ends.
func scanAlways(t *testing.T) {
	old := scanOver
	scanOver = 0
	t.Cleanup(func() { scanOver = old })
}

// TestResumeScans verifies that a stream that resumes reads the subtree with one
// scan when it needs many of its views, and a large part of them. For fewer, as
// on an open stream, each chamber needed is read on its own.
func TestResumeScans(t *testing.T) {
	const stream = "http://realm.test/v1/chambers/r/?subtree=true&watch=true"
	for _, tt := range []struct {
		name string
		// changed is how many of the subtree's views the change affects, and
		// others how many it does not.
		changed, others int
		open, scanned   bool
	}{
		{"few", 2, 5, false, false},
		{"a large part, but not many", scanOver, 5, false, false},
		{"many, but a small part", scanOver + 1, scanShare * scanOver, false, false},
		{"many, and a large part", scanOver + 1, 5, false, true},
		{"many, and a large part, on an open stream", scanOver + 1, 5, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				counted := &countingScanner{Scanner: s.Scanner}
				s.Scanner = counted
				mustPutRaw(t, s, "/r/a/", `{"rules":{}}`)
				for i := range tt.changed - 1 {
					mustPutRaw(t, s, fmt.Sprintf("/r/a/%d/", i), `{"rules":{}}`)
				}
				for i := range tt.others {
					mustPutRaw(t, s, fmt.Sprintf("/r/%d/", i), `{"rules":{}}`)
				}
				c := serveHistory(t, s, nil)
				events, end := openStreamOf(t, c, stream)
				_, synced := eventsUntil(t, events, "synced")
				if !tt.open {
					end()
					synctest.Wait() // until that stream has ended: the next shares what it reads
				}
				counted.reset()

				mustPutRaw(t, s, "/r/a/", `{"rules":{"limit":{"type":"number","value":1}}}`)
				synctest.Wait()
				last := "position"
				if !tt.open {
					events, _ = openStreamOf(t, c, since(stream, synced.data.Position))
					last = "synced"
				}
				if got, _ := eventsUntil(t, events, last); len(got) != tt.changed+1 {
					t.Errorf("sent %d events, want %d views and %s", len(got), tt.changed, last)
				}
				scans, gets := 0, tt.changed+2 // with /r/ and /
				if tt.scanned {
					scans, gets = 1, 1 // only / is outside the scan
				}
				counted.mu.Lock()
				defer counted.mu.Unlock()
				if counted.scans != scans || len(counted.gets) != gets {
					t.Errorf("read with %d scans and %d gets, want %d and %d", counted.scans, len(counted.gets), scans, gets)
				}
			})
		})
	}
}

// TestLimitCountsWhatAChangeLeaves verifies that a subtree's limit applies to
// what a whole change leaves, for an open stream and for one that resumes from
// a listing made before the change: a chamber deleted makes room for one
// created, though its path sorts after it.
func TestLimitCountsWhatAChangeLeaves(t *testing.T) {
	tests := []struct {
		name             string
		created, deleted []string
		// want is empty when the change ends the streams
		want []string
	}{
		{
			name:    "a chamber moved",
			created: []string{"/prod/tenants/a/"},
			deleted: []string{"/prod/tenants/t-2/"},
			want: []string{
				"chamber /prod/tenants/a/={beta:false limit:500 theme:classic}",
				"deleted /prod/tenants/t-2/",
			},
		},
		{
			name:    "one whose parent holds none, for two",
			created: []string{"/prod/tenants/a/b/"},
			deleted: []string{"/prod/tenants/t-1/loc-2/", "/prod/tenants/t-2/"},
			want: []string{
				"chamber /prod/tenants/a/b/={beta:false limit:500 theme:classic}",
				"deleted /prod/tenants/t-1/loc-2/",
				"deleted /prod/tenants/t-2/",
			},
		},
		{
			name:    "one whose parent holds none, for one",
			created: []string{"/prod/tenants/a/b/"},
			deleted: []string{"/prod/tenants/t-2/"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				// below /prod/tenants/: t-1, t-1/loc-1, t-1/loc-2, t-2
				c := serveHistory(t, s, func(c *HandlerConfig) { c.MaxSubtreeChambers = 4 })
				_, synced := visit(t, c, tenants)
				resuming := since(tenants, synced.data.Position)
				open, _ := openStreamOf(t, c, resuming)
				expectSoFar(t, open, "resumed 5")

				s.hold()
				for _, p := range tt.created {
					mustPutRaw(t, s.Scanner, p, `{"rules":{}}`)
				}
				for _, p := range tt.deleted {
					if err := s.Scanner.Delete(context.Background(), p); err != nil {
						t.Fatal(err)
					}
				}
				s.commit(slices.Concat(tt.created, tt.deleted)...)
				time.AfterFunc(time.Second, func() { s.release(false) })
				resumed, _ := openStreamOf(t, c, resuming)

				if len(tt.want) == 0 {
					for name, events := range map[string]<-chan sseEvent{"open": open, "resumed": resumed} {
						if ev, more := <-events; more {
							t.Errorf("the %s stream is sent %s, want its end", name, ev)
						}
					}
					return
				}
				chambers := 5 + len(tt.created) - len(tt.deleted)
				expectSoFar(t, open, append(slices.Clone(tt.want), "position")...)
				expectSoFar(t, resumed, append(slices.Clone(tt.want), fmt.Sprintf("resumed %d", chambers))...)
			})
		})
	}
}

// TestPositionEvents verifies that a client is told of its position with each
// change it is sent and, when changes elsewhere move it on, with the next
// heartbeat, once however many there were.
func TestPositionEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		events, _ := openStreamOf(t, c, tenants)
		_, last := eventsUntil(t, events, "synced")
		// expect checks the events sent within d, and that the position they
		// give, if any, is a new one that is complete up to now.
		expect := func(d time.Duration, want ...string) {
			t.Helper()
			time.Sleep(d)
			var got []string
			for _, ev := range eventsSoFar(events) {
				got = append(got, ev.String())
				if ev.data.Position == "" {
					continue
				}
				if p, ok := parsePosition(ev.data.Position); !ok || p.rev != s.rev || ev.data.Position == last.data.Position {
					t.Errorf("position %q after %q, with the storage at %d", ev.data.Position, last.data.Position, s.rev)
				}
				last = ev
			}
			if !slices.Equal(got, want) {
				t.Errorf("events = %q, want %q", got, want)
			}
		}

		expect(10*heartbeatInterval + time.Second)

		mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`)
		expect(0, "chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}", "position")

		for range 3 {
			mustPutRaw(t, s, "/prod-eu/", `{"rules":{}}`)
		}
		s.commit(storage.ReservedPrefix + "history/x")
		expect(0)
		expect(heartbeatInterval, "position")
		expect(10 * heartbeatInterval)

		// the view does not change
		mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`)
		expect(0)
		expect(heartbeatInterval, "position")
	})
}

// TestNoPositionYet verifies that a server whose feed has yet to say where it
// starts gives clients no position, until it has.
func TestNoPositionYet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		s.hold()
		c := serveHistory(t, s, nil)
		events, _ := openStreamOf(t, c, tenants)
		if _, synced := eventsUntil(t, events, "synced"); synced.data.Position != "" {
			t.Errorf("synced = %s, want no position", synced.raw)
		}
		time.Sleep(heartbeatInterval)
		expectSoFar(t, events)
		s.release(false)
		time.Sleep(heartbeatInterval)
		expectSoFar(t, events, "position")
	})
}

// TestPositionWaitsForChanges verifies that a client is given no position past
// a change it has yet to be sent, however long that takes.
func TestPositionWaitsForChanges(t *testing.T) {
	limitDirtyPaths(t, 2)
	for name, tt := range map[string]struct {
		change func(*testing.T, *historyStore)
		// want is what the client is sent in the end: every view, when nil.
		want []string
	}{
		"a change": {
			change: func(t *testing.T, s *historyStore) { mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`) },
			want:   []string{"chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}", "position"},
		},
		"missed changes": {
			change: func(t *testing.T, s *historyStore) {
				s.hold()
				mustPutRaw(t, s, "/prod/tenants/t-3/", `{"rules":{}}`)
				s.release(true)
			},
			want: []string{"chamber /prod/tenants/t-3/={beta:false limit:500 theme:classic}", "position"},
		},
		"too many changes": {
			change: func(_ *testing.T, s *historyStore) {
				s.commit("/prod/tenants/t-3/", "/prod/tenants/t-4/", "/prod/tenants/t-5/")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				events, _ := openStreamOf(t, c, tenants)
				snapshot, _ := eventsUntil(t, events, "synced")

				s.failReads.Store(true)
				s.failLists.Store(true)
				tt.change(t, s)
				time.Sleep(5 * heartbeatInterval)
				expectSoFar(t, events)
				s.failReads.Store(false)
				s.failLists.Store(false)
				time.Sleep(time.Minute)
				if tt.want == nil {
					tt.want = snapshot
				}
				expectSoFar(t, events, tt.want...)
			})
		})
	}
}

// TestFailedListingIsLogged verifies that a failure to list the subtree again,
// which leaves the streams of it stale, is logged as a warning.
func TestFailedListingIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs lockedBuffer
		s := newHistoryStore(t)
		h, err := NewHandler(logging.New(&logs).WithContext(t.Context()), HandlerConfig{Chambers: storage.NewChambers(s, true)})
		if err != nil {
			t.Fatal(err)
		}
		events, _ := openStreamOf(t, httptest.NewTestServer(t, h).Client(), tenants)
		eventsUntil(t, events, "synced")

		s.failLists.Store(true)
		s.release(true)
		synctest.Wait()
		var warnings []string
		for _, line := range logs.lines(t) {
			if line["level"] == "warn" {
				warnings = append(warnings, fmt.Sprint(line["root"], " ", line["error"]))
			}
		}
		if want := []string{"/prod/tenants/ storage unavailable"}; !slices.Equal(warnings, want) {
			t.Errorf("warned of %q, want %q", warnings, want)
		}
	})
}

// TestResumedStreamGoesOn verifies that a stream that resumed goes on as any
// other, but for a view it never sent, which it may send although it is as
// the client has it: once.
func TestResumedStreamGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		_, synced := visit(t, c, tenants)
		events, _ := openStreamOf(t, c, since(tenants, synced.data.Position))
		expectSoFar(t, events, "resumed 5")

		const path, body = "/prod/tenants/t-2/", `{"rules":{"limit":{"type":"number","value":10}}}`
		mustPutRaw(t, s, path, body) // as it is
		expectSoFar(t, events, "chamber /prod/tenants/t-2/={beta:false limit:10 theme:classic}", "position")
		mustPutRaw(t, s, path, body)
		expectSoFar(t, events)
		if err := s.Delete(context.Background(), path); err != nil {
			t.Fatal(err)
		}
		expectSoFar(t, events, "deleted /prod/tenants/t-2/", "position")
		mustPutRaw(t, s, "/prod/", `{"rules":{}}`)
		expectSoFar(t, events,
			"chamber /prod/tenants/={theme:classic}",
			"chamber /prod/tenants/t-1/={limit:1000 theme:classic}",
			"chamber /prod/tenants/t-1/loc-1/={beta:true limit:1000 theme:classic}",
			"chamber /prod/tenants/t-1/loc-2/={limit:1000 theme:classic}",
			"position",
		)
	})
}

// TestResumeRetries verifies that a stream whose storage fails while it
// resumes sends what changed once it can, and every view, said to be so, when
// it has lost track of the changes by then.
func TestResumeRetries(t *testing.T) {
	limitDirtyPaths(t, 3)
	changed := []string{"deleted /prod/tenants/t-1/loc-1/", "chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}", "chamber /prod/tenants/t-3/={beta:false limit:500 theme:classic}", "resumed 5"}
	for name, tt := range map[string]struct {
		// during are created, by one revision, while the storage fails.
		during []string
		// scans has the stream read what changed with one scan.
		scans bool
		want  []string
	}{
		"the storage is back": {
			during: []string{"/prod/tenants/t-3/"},
			want:   changed,
		},
		"the storage is back, for a scan": {
			during: []string{"/prod/tenants/t-3/"},
			scans:  true,
			want:   changed,
		},
		"too much changed meanwhile": {
			during: []string{"/prod/tenants/t-3/", "/prod/tenants/t-4/", "/prod/tenants/t-5/", "/prod/tenants/t-6/"},
			want: []string{
				"chamber /prod/tenants/={beta:false limit:500 theme:classic}",
				"chamber /prod/tenants/t-1/={beta:false limit:1000 theme:classic}",
				"chamber /prod/tenants/t-1/loc-2/={beta:false limit:1000 theme:classic}",
				"chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}",
				"chamber /prod/tenants/t-3/={beta:false limit:500 theme:classic}",
				"chamber /prod/tenants/t-4/={beta:false limit:500 theme:classic}",
				"chamber /prod/tenants/t-5/={beta:false limit:500 theme:classic}",
				"chamber /prod/tenants/t-6/={beta:false limit:500 theme:classic}",
				"synced 8",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.scans {
				scanAlways(t)
			}
			synctest.Test(t, func(t *testing.T) {
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				_, synced := visit(t, c, tenants)
				synctest.Wait() // until that stream has ended: the next shares what it reads
				mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`)
				if err := s.Delete(context.Background(), "/prod/tenants/t-1/loc-1/"); err != nil {
					t.Fatal(err)
				}
				s.failReads.Store(true)
				events, _ := openStreamOf(t, c, since(tenants, synced.data.Position))
				expectSoFar(t, events)
				for _, p := range tt.during {
					mustPutRaw(t, s.Scanner, p, `{"rules":{}}`)
				}
				s.commit(tt.during...)
				expectSoFar(t, events)
				s.failReads.Store(false)
				time.Sleep(time.Minute)
				expectSoFar(t, events, tt.want...)
				// the stream then goes on as any other
				s.commit("/prod-eu/")
				time.Sleep(heartbeatInterval)
				expectSoFar(t, events, "position")
			})
		})
	}
}

// TestResumingKeepsTheLimit verifies that resuming does not put off the next
// whole snapshot: clients resume for ResumeStreamsFor after the last one.
func TestResumingKeepsTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, func(c *HandlerConfig) { c.ResumeStreamsFor = time.Hour })
		_, synced := visit(t, c, tenants)
		var got []bool
		for range 5 {
			time.Sleep(25 * time.Minute)
			_, synced = visit(t, c, since(tenants, synced.data.Position))
			got = append(got, synced.data.Resumed)
		}
		if want := []bool{true, true, false, true, true}; !slices.Equal(got, want) {
			t.Errorf("every 25 minutes, resumed = %v, want %v", got, want)
		}
	})
}

// TestSubtreeReadPosition verifies that a stream resumes from a subtree read,
// and which reads give a position.
func TestSubtreeReadPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newHistoryStore(t)
		c := serveHistory(t, s, nil)
		header := func(c *http.Client, query string) string {
			t.Helper()
			resp, err := c.Get("http://realm.test/v1/chambers/prod/tenants/" + query)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			return resp.Header.Get("X-Realm-Position")
		}
		position := header(c, "?subtree=true")
		mustPutRaw(t, s, "/prod/tenants/t-2/", `{"rules":{}}`)
		synctest.Wait() // so that the stream does not hear of it by itself
		events, _ := openStreamOf(t, c, since(tenants, position))
		if got, _ := eventsUntil(t, events, "synced"); !slices.Equal(got, []string{"chamber /prod/tenants/t-2/={beta:false limit:500 theme:classic}", "resumed 5"}) {
			t.Errorf("after a read at %q, sent %q", position, got)
		}

		// one created after the read listed the subtree, so the read lacks it
		create := func() {
			// if it fails, the stream does not send it
			_ = s.Put(context.Background(), storage.StorageEntry{Key: "/prod/tenants/late/", Value: []byte(`{"rules":{}}`)})
			time.Sleep(time.Millisecond) // until the server has heard of it
		}
		s.afterList.Store(&create)
		position = header(c, "?subtree=true")
		if got, _ := visit(t, c, since(tenants, position)); !slices.Equal(got, []string{"chamber /prod/tenants/late/={beta:false limit:500 theme:classic}", "resumed 6"}) {
			t.Errorf("after a read during which a chamber was created, sent %q", got)
		}

		small := serveHistory(t, s, func(c *HandlerConfig) { c.MaxSubtreeChambers = 1 })
		off := serveHistory(t, s, func(c *HandlerConfig) { c.ResumeStreamsFor = -1 })
		for name, got := range map[string]string{
			"one chamber":          header(c, ""),
			"names":                header(c, "?list=true"),
			"a refused subtree":    header(small, "?subtree=true"),
			"a server without any": header(off, "?subtree=true"),
		} {
			if got != "" {
				t.Errorf("%s: position %q, want none", name, got)
			}
		}
	})
}

// TestParsePosition verifies that only what a server gives is a position.
func TestParsePosition(t *testing.T) {
	p := position{rev: 48213, full: 1798416000, views: "5c1d9e02"}
	const text = "1.48213.1798416000.5c1d9e02"
	if got := p.String(); got != text {
		t.Errorf("position = %s, want %s", got, text)
	}
	if got, ok := parsePosition(text); !ok || got != p {
		t.Errorf("parsed as %+v, %v", got, ok)
	}
	for _, s := range []string{
		"", "1", "1.1.1", "2.48213.1798416000.5c1d9e02", "1.48213.1798416000.5c1d9e02.1",
		"1.+48213.1798416000.5c1d9e02", "1.048213.1798416000.5c1d9e02", "1.-1.1798416000.5c1d9e02",
		"1.48213..5c1d9e02", "1.99999999999999999999.1798416000.5c1d9e02", " " + text,
	} {
		if got, ok := parsePosition(s); ok {
			t.Errorf("%q is taken for %+v", s, got)
		}
	}
}

// follower holds the views of a subtree stream's client, as the SDKs do (see
// "What clients do" in docs/design/subtree.md).
type follower struct {
	t        *testing.T
	views    map[string]string
	position string
	// staged holds what a stream has sent before its synced event, a deleted
	// view as "".
	staged map[string]string
	synced bool
}

// open readies f for a new stream.
func (f *follower) open() {
	f.staged, f.synced = map[string]string{}, false
}

func (f *follower) receive(ev sseEvent) {
	view := ""
	switch ev.name {
	case "position":
		f.position = ev.data.Position
		return
	case "synced":
		if !f.synced && !ev.data.Resumed {
			clear(f.views)
		}
		for p, v := range f.staged {
			f.set(p, v)
		}
		clear(f.staged)
		if len(f.views) != ev.data.Chambers {
			f.t.Errorf("%s, and the client has %d views", ev, len(f.views))
		}
		f.position, f.synced = ev.data.Position, true
		return
	case "chamber":
		view = ev.data.describe()
	}
	if f.synced {
		f.set(ev.data.Path, view)
	} else {
		f.staged[ev.data.Path] = view
	}
}

func (f *follower) set(path, view string) {
	if view == "" {
		delete(f.views, path)
	} else {
		f.views[path] = view
	}
}

// TestResumeRandomly has a client follow a subtree over many streams, each cut
// at some moment, while chambers of it and above it are written, created, and
// deleted, the change feed falls behind or misses changes, the history is
// pruned, and the storage goes back to an earlier revision. Whenever the
// client is up to date, it must have the views that a read returns. With an odd
// seed, its streams scan the subtree when they resume.
func TestResumeRandomly(t *testing.T) {
	const seeds, steps = 5, 200
	limitDirtyPaths(t, 4)
	before := resumes(t)
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			if seed%2 == 1 {
				scanAlways(t)
			}
			synctest.Test(t, func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 0))
				s := newHistoryStore(t)
				c := serveHistory(t, s, nil)
				f := &follower{t: t, views: map[string]string{}}
				var events <-chan sseEvent
				end := func() {}

				// receive has the client receive all that was sent to it, or only
				// some, when it is to be cut off.
				receive := func(all bool) {
					sent := eventsSoFar(events)
					if !all {
						sent = sent[:rnd.IntN(len(sent)+1)]
					}
					for _, ev := range sent {
						f.receive(ev)
					}
					select {
					case <-events: // nothing is left, so it has ended
						events = nil
					default:
					}
				}
				open := func() {
					f.open()
					stream := tenants
					if f.position != "" {
						stream = since(tenants, f.position)
					}
					req, _ := http.NewRequest(http.MethodGet, stream, nil)
					resp, cancel := requestStream(t, c, req)
					end = func() {
						cancel()
						events = nil
					}
					switch resp.StatusCode {
					case http.StatusOK:
						events = sseEvents(resp.Body)
					case http.StatusServiceUnavailable: // the feed is held
						end()
					default:
						t.Fatalf("open %s: %d", stream, resp.StatusCode)
					}
				}
				// check compares the client's views with those of a read, once the
				// feed has caught up.
				check := func(step int) {
					t.Helper()
					s.release(false)
					receive(true)
					if events == nil {
						open()
						receive(true)
					}
					resp, err := c.Get("http://realm.test/v1/chambers/prod/tenants/?subtree=true")
					if err != nil {
						t.Fatal(err)
					}
					want := map[string]string{}
					views, _ := decodeSubtree(t, resp)
					for _, v := range views {
						want[v.Path] = v.describe()
					}
					if !f.synced || !maps.Equal(f.views, want) {
						t.Fatalf("step %d: the client has\n  %q\nwant\n  %q", step, f.views, want)
					}
				}

				open()
				for step := range steps {
					switch n := rnd.IntN(100); {
					case n < 62:
						s.shake(t, rnd)
					case n < 77:
						receive(false)
						end()
						open()
					case n < 82:
						receive(false)
						end()
					case n < 87:
						time.Sleep(time.Duration(rnd.IntN(45)) * time.Second)
					case n < 89:
						s.restore(t, rnd)
						// Until the client has a position from after that: the
						// server would take an older one for a good one once the
						// storage has passed it (see "After a restore" in
						// docs/design/subtree.md).
						for {
							check(step)
							if p, ok := parsePosition(f.position); !ok || p.rev <= s.rev {
								break
							}
							time.Sleep(heartbeatInterval)
						}
					case n < 90:
						time.Sleep(DefaultResumeStreamsFor)
					default:
						check(step)
					}
				}
			})
		})
	}
	expectOutcomes(t, before)
}
