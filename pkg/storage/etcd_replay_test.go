package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// replayed is a history that takes a second to read, less the revisions
// before oldest, which were compacted away.
type replayed struct {
	oldest int64
	// takes is how long it takes to read instead, if set.
	takes time.Duration
	// fails is what reading it returns, if set.
	fails error
	// reads are the revisions that each read was after and up to.
	reads []string
}

func (h *replayed) read(ctx context.Context, since, head int64) (map[string]int64, error) {
	h.reads = append(h.reads, fmt.Sprintf("%d-%d", since, head))
	if since+1 < h.oldest {
		return nil, &etcdCompactedError{oldest: h.oldest}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(cmp.Or(h.takes, time.Second)):
	}
	return map[string]int64{fmt.Sprintf("/%d-%d/", since, head): head}, h.fails
}

func TestEtcdReplaysShare(t *testing.T) {
	const ms = time.Millisecond
	// call asks, at a time, what changed after since, up to head
	type call struct {
		at          time.Duration
		since, head int64
		// leaves is when its caller gives up, if it does
		leaves time.Duration
		// got is the path that its replay holds or the error, and waited how
		// long it took
		got    string
		waited time.Duration
	}
	const gone, failed, late = "etcd has compacted the revisions before 5", "the member lost its leader", "context deadline exceeded"
	for _, tc := range []struct {
		name    string
		history replayed
		calls   []call
		reads   []string
	}{
		{"calls that arrive during a replay share the next, from the lowest to the highest", replayed{}, []call{
			{0, 5, 9, 0, "/5-9/", 1000 * ms},
			{100 * ms, 6, 9, 0, "/3-12/", 1900 * ms},
			{200 * ms, 3, 11, 0, "/3-12/", 1800 * ms},
			{900 * ms, 4, 12, 0, "/3-12/", 1100 * ms},
			{1100 * ms, 7, 13, 0, "/7-13/", 1900 * ms},
		}, []string{"5-9", "3-12", "7-13"}},
		{"calls older than the history cost those they share with nothing", replayed{oldest: 5}, []call{
			{0, 8, 9, 0, "/8-9/", 1000 * ms},
			{100 * ms, 2, 9, 0, gone, 1900 * ms},
			{100 * ms, 3, 9, 0, gone, 1900 * ms},
			{100 * ms, 6, 9, 0, "/6-9/", 1900 * ms},
			{100 * ms, 7, 9, 0, "/6-9/", 1900 * ms},
		}, []string{"8-9", "2-9", "6-9"}},
		{"calls as old as the history are answered, and older ones at once when they are alone", replayed{oldest: 5}, []call{
			{0, 8, 9, 0, "/8-9/", 1000 * ms},
			{100 * ms, 3, 9, 0, gone, 1900 * ms},
			{100 * ms, 4, 9, 0, "/4-9/", 1900 * ms},
			{5000 * ms, 3, 9, 0, gone, 0},
		}, []string{"8-9", "3-9", "4-9", "3-9"}},
		{"a caller that leaves takes no replay with it", replayed{}, []call{
			{0, 5, 9, 300 * ms, late, 300 * ms},
			{100 * ms, 6, 9, 200 * ms, late, 100 * ms},
			{100 * ms, 7, 9, 0, "/6-9/", 1900 * ms},
		}, []string{"5-9", "6-9"}},
		{"a replay that failed is not shared with later calls", replayed{fails: errors.New(failed)}, []call{
			{0, 5, 9, 0, failed, 1000 * ms},
			{5000 * ms, 5, 9, 0, failed, 1000 * ms},
		}, []string{"5-9", "5-9"}},
		{"a replay that does not end is given up, and the next has its turn", replayed{takes: time.Hour}, []call{
			{0, 5, 9, 0, late, etcdReplayTimeout},
			{100 * ms, 6, 9, 0, late, 2*etcdReplayTimeout - 100*ms},
		}, []string{"5-9", "6-9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rs := newEtcdReplays(tc.history.read)
				began := time.Now()
				answers := make([]chan call, len(tc.calls))
				for i, c := range tc.calls {
					answers[i] = make(chan call, 1)
					go func() {
						time.Sleep(c.at)
						ctx := t.Context()
						if c.leaves > 0 {
							var cancel context.CancelFunc
							ctx, cancel = context.WithDeadline(ctx, began.Add(c.leaves))
							defer cancel()
						}
						r, err := rs.get(ctx, c.since, c.head)
						c.waited = time.Since(began) - c.at
						if c.got = fmt.Sprint(err); err == nil {
							c.got = strings.Join(slices.Collect(maps.Keys(r.changed)), " ")
						}
						answers[i] <- c
					}()
				}
				for i, want := range tc.calls {
					if got := <-answers[i]; got != want {
						t.Errorf("call %d = %+v, want %+v", i, got, want)
					}
				}
				if !slices.Equal(tc.history.reads, tc.reads) {
					t.Errorf("the history was read %q, want %q", tc.history.reads, tc.reads)
				}
			})
		})
	}
}

// TestEtcdReplayRaisesItsPanic checks that a panic in a replay, which runs in a
// goroutine of its own, reaches each call that shares it, and that the next
// replay still has its turn.
func TestEtcdReplayRaisesItsPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		panicked := false
		rs := newEtcdReplays(func(context.Context, int64, int64) (map[string]int64, error) {
			time.Sleep(time.Second)
			if !panicked {
				panicked = true
				panic("boom")
			}
			return nil, nil
		})
		rs.turn <- struct{}{} // another replay has its turn until both calls share the next
		raised := make(chan string, 2)
		for range cap(raised) {
			go func() {
				defer func() { raised <- fmt.Sprint(recover()) }()
				_, err := rs.get(t.Context(), 5, 9)
				t.Errorf("get = %v, want the replay's panic", err)
			}()
		}
		synctest.Wait()
		<-rs.turn
		for range cap(raised) {
			if got := <-raised; !strings.Contains(got, "boom") || !strings.Contains(got, "etcd_replay_test.go") {
				t.Errorf("recovered %q, want the replay's panic and where it was", got)
			}
		}
		if _, err := rs.get(t.Context(), 5, 9); err != nil {
			t.Errorf("the next get = %v", err)
		}
	})
}
