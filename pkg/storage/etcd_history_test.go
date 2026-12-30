package storage

import (
	"cmp"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc"
)

func headerAt(rev int64) *etcdserverpb.ResponseHeader {
	return &etcdserverpb.ResponseHeader{Revision: rev}
}

// fakeEtcd is a cluster of one etcd member, which holds nothing, is at the
// revision head, and sends what answer returns for each request on a stream of
// watches.
type fakeEtcd struct {
	etcdserverpb.UnimplementedKVServer
	etcdserverpb.UnimplementedWatchServer
	etcdserverpb.UnimplementedMaintenanceServer
	head      int64
	answer    func(*etcdserverpb.WatchRequest) []*etcdserverpb.WatchResponse
	version   string // "" for one that realm accepts
	statusErr error  // the answer when asked for the version, if set
}

func (f *fakeEtcd) Range(context.Context, *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	return &etcdserverpb.RangeResponse{Header: headerAt(f.head)}, nil
}

func (f *fakeEtcd) Status(context.Context, *etcdserverpb.StatusRequest) (*etcdserverpb.StatusResponse, error) {
	return &etcdserverpb.StatusResponse{Version: cmp.Or(f.version, "3.7.3")}, f.statusErr
}

func (f *fakeEtcd) Watch(stream etcdserverpb.Watch_WatchServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			return err
		}
		for _, a := range f.answer(req) {
			if err := stream.Send(a); err != nil {
				return err
			}
		}
	}
}

// serve serves f until the test ends, and returns its address.
func (f *fakeEtcd) serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	etcdserverpb.RegisterKVServer(server, f)
	etcdserverpb.RegisterWatchServer(server, f)
	etcdserverpb.RegisterMaintenanceServer(server, f)
	go func() { _ = server.Serve(ln) }() // returns once server stops
	t.Cleanup(server.Stop)
	return ln.Addr().String()
}

// open returns storage on f, whose keys begin with /realm.
func (f *fakeEtcd) open(t *testing.T) *EtcdStorage {
	t.Helper()
	return newEtcd(t, map[string]string{"endpoints": f.serve(t)})
}

// TestEtcdReplayOutlastsEarlyProgress checks that a replay reports every
// change when the member's first answer on progress comes before it.
func TestEtcdReplayOutlastsEarlyProgress(t *testing.T) {
	progress := func(rev int64) *etcdserverpb.WatchResponse {
		return &etcdserverpb.WatchResponse{Header: headerAt(rev), WatchId: -1}
	}
	created := &etcdserverpb.WatchResponse{Header: headerAt(9), Created: true}
	deletion := &etcdserverpb.WatchResponse{Header: headerAt(9), Events: []*mvccpb.Event{
		{Type: mvccpb.Event_DELETE, Kv: &mvccpb.KeyValue{Key: []byte("/realm/prod/"), ModRevision: 7}},
	}}
	type answers []*etcdserverpb.WatchResponse
	for _, tc := range []struct {
		name string
		// create answers each request to create a watch, and asked those for
		// progress, in turn.
		create answers
		asked  []answers
	}{
		{"it overtakes all that the member, which is busy, had to say before", nil, []answers{{progress(9), created, created, deletion, progress(9)}}},
		{"the member is behind the others", answers{created}, []answers{{progress(6)}, {deletion, progress(9)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeEtcd{head: 9, answer: func(req *etcdserverpb.WatchRequest) (answer []*etcdserverpb.WatchResponse) {
				if req.GetCreateRequest() != nil {
					return tc.create
				}
				if len(tc.asked) > 0 {
					answer, tc.asked = tc.asked[0], tc.asked[1:]
				}
				return answer
			}}
			got := mustChangedSince(t, f.open(t), 5, "/prod/tenants/", 10)
			if got.Unknown || got.TooMany || !slices.Equal(got.Keys, []string{"/prod/"}) {
				t.Errorf("ChangedSince = %+v, want the deletion of /prod/", got)
			}
		})
	}
}

// TestEtcdReplayRefused checks that a replay fails when the member refuses its
// watches, as it does when realm's user may not read the keys, although it then
// says that it has sent every change.
func TestEtcdReplayRefused(t *testing.T) {
	f := &fakeEtcd{head: 9}
	f.answer = func(req *etcdserverpb.WatchRequest) []*etcdserverpb.WatchResponse {
		a := &etcdserverpb.WatchResponse{Header: headerAt(f.head), WatchId: -1}
		if req.GetCreateRequest() != nil {
			a.Created, a.Canceled, a.CancelReason = true, true, "permission denied"
		}
		return []*etcdserverpb.WatchResponse{a}
	}
	if got, err := f.open(t).ChangedSince(t.Context(), 5, "/", 10); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("ChangedSince = %+v, %v; want that the member refused", got, err)
	}
}

// quietEtcd is the client of a cluster that only other applications write to:
// a watch of realm's keys learns how far the cluster is by asking alone. It
// needs no network, so it runs in a synctest bubble.
type quietEtcd struct {
	clientv3.KV
	clientv3.Watcher
	head  atomic.Int64
	asked chan struct{}
	// answers counts the requests for progress that a watch answered.
	answers atomic.Int64
}

// storage returns storage on q, whose replays read history.
func (q *quietEtcd) storage(t *testing.T, history etcdHistory) *EtcdStorage {
	client := clientv3.NewCtxClient(t.Context())
	client.KV, client.Watcher = q, q
	return &EtcdStorage{
		client:      client,
		tracer:      otel.Tracer("test"),
		feed:        testFeed(t, time.Second, time.Second, time.Minute),
		replays:     newEtcdReplays(history),
		longReplays: newEtcdReplays(history),
	}
}

func (q *quietEtcd) Get(context.Context, string, ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	return &clientv3.GetResponse{Header: headerAt(q.head.Load())}, nil
}

func (q *quietEtcd) Watch(ctx context.Context, _ string, _ ...clientv3.OpOption) clientv3.WatchChan {
	responses := make(chan clientv3.WatchResponse)
	go func() {
		defer close(responses)
		for {
			select {
			case <-ctx.Done():
				return
			case <-q.asked:
			}
			q.answers.Add(1)
			select {
			case <-ctx.Done():
				return
			case responses <- clientv3.WatchResponse{Header: headerAt(q.head.Load())}:
			}
		}
	}()
	return responses
}

func (q *quietEtcd) RequestProgress(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case q.asked <- struct{}{}:
	}
	return ctx.Err()
}

// TestEtcdHastenAfterRewind checks that a Watch asks etcd once for a revision
// that etcd confirms at once, before and after the cluster is restored from an
// older backup, though it was asked for later revisions before.
func TestEtcdHastenAfterRewind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cluster := &quietEtcd{asked: make(chan struct{})}
		cluster.head.Store(100)
		s := cluster.storage(t, nil)
		revisions := s.WatchRevisions(t.Context())
		if r := <-revisions; r.Rev != 100 {
			t.Fatalf("the Watch begins with %+v, want revision 100", r)
		}
		ask := func(head int64) {
			t.Helper()
			before := cluster.answers.Load()
			cluster.head.Store(head)
			mustHead(t, s)
			time.Sleep(etcdProgressInterval)
			if r := <-revisions; r.Rev != uint64(head) || r.Missed {
				t.Errorf("the Watch reports %+v, want revision %d", r, head)
			}
			if n := cluster.answers.Load() - before; n != 1 {
				t.Errorf("asked for progress %d times for revision %d, want once", n, head)
			}
		}
		ask(101)
		cluster.head.Store(50)
		if r := <-revisions; r.Rev != 50 || !r.Missed {
			t.Fatalf("after the restore the Watch reports %+v, want missed changes up to revision 50", r)
		}
		s.hasten(102)                        // as Head does, had etcd answered it before the restore
		synctest.Sleep(etcdProgressInterval) // until the next check is done
		ask(51)
	})
}

// TestEtcdChangedSinceLongAgo checks that clients whose positions are from long
// ago, whose replays take until they are given up, neither fail nor delay those
// with a recent one.
func TestEtcdChangedSinceLongAgo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cluster := &quietEtcd{asked: make(chan struct{})}
		cluster.head.Store(100_000)
		s := cluster.storage(t, func(ctx context.Context, since, _ int64) (map[string]int64, error) {
			if since < 90_000 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			time.Sleep(etcdSyncInterval)
			return map[string]int64{"/a/": 99_999}, nil
		})
		longAgo := make(chan error)
		for range 2 {
			go func() {
				_, err := s.ChangedSince(t.Context(), 1, "/", 10)
				longAgo <- err
			}()
			synctest.Wait() // until its replay runs, or waits for its turn
		}
		began := time.Now()
		for range 3 {
			if got := mustChangedSince(t, s, 99_990, "/", 10); got.Unknown || !slices.Equal(got.Keys, []string{"/a/"}) {
				t.Errorf("ChangedSince = %+v, want /a/", got)
			}
		}
		if took := time.Since(began); took != 3*etcdSyncInterval {
			t.Errorf("3 replays took %v, want %v", took, 3*etcdSyncInterval)
		}
		for range 2 {
			if err := <-longAgo; !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("ChangedSince long ago failed with %v, want that it took too long", err)
			}
		}
	})
}
