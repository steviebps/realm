package storage

import (
	"context"
	"net"
	"slices"
	"testing"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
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
