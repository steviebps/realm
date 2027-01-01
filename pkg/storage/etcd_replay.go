package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/steviebps/realm/internal/panics"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc"
)

// etcdHistory returns what changed after the revision since, up to the
// revision head: each path, with the last revision that changed it. Its error
// wraps an etcdCompactedError when etcd no longer has that history.
type etcdHistory func(ctx context.Context, since, head int64) (map[string]int64, error)

// etcdReplays replays etcd's history for the calls that ask what changed
// (see EtcdStorage.ChangedSince). It runs one replay at a time, and the calls
// that arrive meanwhile share the next: each replay opens a stream, which is a
// login when etcd has authentication, and the clients of a replica that went
// away all come back at once.
type etcdReplays struct {
	read etcdHistory
	// turn holds a token while a replay runs.
	turn chan struct{}

	mu sync.Mutex
	// next is the replay that waits for its turn, which calls still join; nil
	// when there is none.
	next *etcdReplay
}

func newEtcdReplays(read etcdHistory) *etcdReplays {
	return &etcdReplays{read: read, turn: make(chan struct{}, 1)}
}

// etcdReplay is a replay of the history up to the revision head, for the calls
// that share it.
type etcdReplay struct {
	// asked holds the revisions after which the calls ask for the history, less
	// those after which etcd turned out to no longer have it all.
	asked []int64
	head  int64
	// done is closed once the replay has ended, with the fields below set.
	done chan struct{}
	// changed maps each path that changed to the last revision that did it.
	changed map[string]int64
	// compacted is set when etcd no longer has the history that some calls
	// ask for. The replay is then for the others, and so is err.
	compacted *etcdCompactedError
	err       error
	// caught holds the replay's panic, for each call that shares it to raise.
	caught panics.Catcher
}

// etcdCompactedError reports that etcd no longer has the history a replay
// needs: it has compacted the revisions before oldest.
type etcdCompactedError struct{ oldest int64 }

func (e *etcdCompactedError) Error() string {
	return fmt.Sprintf("etcd has compacted the revisions before %d", e.oldest)
}

// covers reports whether some of the history after the revision since is gone.
func (e *etcdCompactedError) covers(since int64) bool { return since+1 < e.oldest }

// get returns a replay, which has ended, of the history after the revision
// since or an earlier one, up to the revision head or a later one. Its error
// wraps an etcdCompactedError when etcd no longer has the history after since.
// The replay's panic is raised here (see [panics.Catcher]).
func (rs *etcdReplays) get(ctx context.Context, since, head int64) (*etcdReplay, error) {
	r := rs.join(ctx, since, head)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.done:
	}
	r.caught.Repanic()
	switch {
	case r.compacted != nil && r.compacted.covers(since):
		return nil, r.compacted
	case r.err != nil:
		return nil, r.err
	}
	return r, nil
}

// join returns the next replay, which covers what get asks for.
func (rs *etcdReplays) join(ctx context.Context, since, head int64) *etcdReplay {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.next == nil {
		rs.next = &etcdReplay{done: make(chan struct{})}
		// detached from this call, which may leave before those that join it
		go rs.run(context.WithoutCancel(ctx), rs.next)
	}
	r := rs.next
	r.asked, r.head = append(r.asked, since), max(r.head, head)
	return r
}

// run waits for r's turn, and runs it.
func (rs *etcdReplays) run(ctx context.Context, r *etcdReplay) {
	defer close(r.done)
	rs.turn <- struct{}{}
	defer func() { <-rs.turn }()
	rs.mu.Lock()
	rs.next = nil
	rs.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, etcdReplayTimeout)
	defer cancel()
	defer r.caught.Catch(&r.err)
	for len(r.asked) > 0 {
		r.changed, r.err = rs.read(ctx, slices.Min(r.asked), r.head)
		if !errors.As(r.err, &r.compacted) {
			break
		}
		r.asked = slices.DeleteFunc(r.asked, r.compacted.covers)
	}
}

// replay is the etcdHistory of s's entries. It leaves out reserved paths (see
// IsReservedPath).
//
// It opens a watch stream of its own. Through the client's Watch, it would
// share the feed's, on which etcd confirms no progress to either while the
// other is behind; and that client leaves a stream open for good when
// progress is requested of a watch that is just ending.
func (s *EtcdStorage) replay(ctx context.Context, since, head int64) (map[string]int64, error) {
	ctx, cancel := context.WithCancel(clientv3.WithRequireLeader(ctx))
	var asking sync.WaitGroup
	defer asking.Wait()
	defer cancel() // which ends the stream

	stream, err := etcdserverpb.NewWatchClient(s.client.ActiveConnection()).Watch(ctx, grpc.MaxCallRecvMsgSize(etcdReplayResponse))
	if err != nil {
		return nil, rpctypes.Error(err)
	}
	ranges := scanRanges("/")
	for _, r := range ranges {
		// when a Send fails, Recv returns why
		_ = stream.Send(&etcdserverpb.WatchRequest{RequestUnion: &etcdserverpb.WatchRequest_CreateRequest{CreateRequest: &etcdserverpb.WatchCreateRequest{
			Key:           []byte(s.prefix + r[0]),
			RangeEnd:      []byte(s.prefix + r[1]),
			StartRevision: since + 1,
		}}})
	}
	asking.Go(func() {
		tick := time.NewTicker(etcdReplayAsk)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_ = stream.Send(&etcdserverpb.WatchRequest{RequestUnion: &etcdserverpb.WatchRequest_ProgressRequest{ProgressRequest: &etcdserverpb.WatchProgressRequest{}}})
			}
		}
	})

	changed := map[string]int64{}
	uncreated := len(ranges)
	for {
		resp, err := stream.Recv()
		switch {
		case err != nil:
			return nil, rpctypes.Error(err)
		case resp.CompactRevision != 0:
			return nil, &etcdCompactedError{oldest: resp.CompactRevision}
		case resp.Canceled:
			return nil, fmt.Errorf("etcd refused the watch: %s", resp.CancelReason)
		case resp.Created:
			uncreated--
			continue
		}
		for _, ev := range resp.Events {
			path := string(ev.Kv.Key[len(s.prefix):])
			if ev.Kv.ModRevision <= head && !IsReservedPath(path) {
				changed[path] = ev.Kv.ModRevision
			}
		}
		// A response without events says up to where etcd has sent them all.
		// An early one does not: until etcd says that it created a watch, it
		// holds the watch's events back, but not these.
		if uncreated == 0 && len(resp.Events) == 0 && resp.Header.GetRevision() >= head {
			return changed, nil
		}
	}
}
