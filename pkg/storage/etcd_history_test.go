package storage

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc"
)

func headerAt(rev int64) *etcdserverpb.ResponseHeader {
	return &etcdserverpb.ResponseHeader{Revision: rev}
}

// fakeEtcd is a cluster of one etcd member, which holds nothing, is at the
// revision head, and answers on a stream of watches as watch does.
type fakeEtcd struct {
	etcdserverpb.UnimplementedKVServer
	etcdserverpb.UnimplementedWatchServer
	etcdserverpb.UnimplementedMaintenanceServer
	head  int64
	watch func(etcdserverpb.Watch_WatchServer) error
}

func (f *fakeEtcd) Range(context.Context, *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	return &etcdserverpb.RangeResponse{Header: headerAt(f.head)}, nil
}

func (f *fakeEtcd) Status(context.Context, *etcdserverpb.StatusRequest) (*etcdserverpb.StatusResponse, error) {
	return &etcdserverpb.StatusResponse{Version: "3.7.3", StorageVersion: "3.7.0"}, nil
}

func (f *fakeEtcd) Watch(stream etcdserverpb.Watch_WatchServer) error { return f.watch(stream) }

// open serves f until the test ends, and returns storage on it, whose keys
// begin with /realm.
func (f *fakeEtcd) open(t *testing.T) *EtcdStorage {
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
	return newEtcd(t, map[string]string{"endpoints": ln.Addr().String()})
}

// TestEtcdReplayOutlastsEarlyProgress checks that a replay reports every
// change when the member is so busy that its answer on progress overtakes all
// it had to say before.
func TestEtcdReplayOutlastsEarlyProgress(t *testing.T) {
	f := &fakeEtcd{head: 9}
	f.watch = func(stream etcdserverpb.Watch_WatchServer) error {
		var watches []*etcdserverpb.WatchCreateRequest
		created := false
		for {
			req, err := stream.Recv()
			if err != nil {
				return err
			}
			if w := req.GetCreateRequest(); w != nil {
				watches = append(watches, w)
				continue
			}
			answers := []*etcdserverpb.WatchResponse{{Header: headerAt(f.head), WatchId: -1}}
			if !created {
				created = true
				for id := range watches {
					answers = append(answers, &etcdserverpb.WatchResponse{Header: headerAt(f.head), WatchId: int64(id), Created: true})
				}
				answers = append(answers, &etcdserverpb.WatchResponse{Header: headerAt(f.head), Events: []*mvccpb.Event{
					{Type: mvccpb.Event_DELETE, Kv: &mvccpb.KeyValue{Key: []byte("/realm/prod/"), ModRevision: 7}},
				}})
			}
			for _, a := range answers {
				if err := stream.Send(a); err != nil {
					return err
				}
			}
		}
	}
	got := mustChangedSince(t, f.open(t), 5, "/prod/tenants/", 10)
	if got.Unknown || got.TooMany || !slices.Equal(got.Keys, []string{"/prod/"}) {
		t.Errorf("ChangedSince = %+v, want the deletion of /prod/", got)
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
		client := clientv3.NewCtxClient(t.Context())
		client.KV, client.Watcher = cluster, cluster
		s := &EtcdStorage{client: client, feed: testFeed(t, time.Second, time.Second, time.Minute)}

		cluster.head.Store(100)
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
