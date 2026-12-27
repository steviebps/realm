//go:build unix

package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
)

// leaseKey is where the webhooks keep the lease of the server that sends
// their calls.
const leaseKey = "/_realm/webhooks/sender/"

// sharedStorage is storage that reports changes, so that the webhooks take
// a lease on it as they do on Postgres and etcd.
type sharedStorage struct {
	storage.Transactional
	// leased receives once the lease is taken.
	leased chan struct{}
	// closed receives what is wrong with the lease as the storage closes.
	closed chan error
}

func (s *sharedStorage) Txn(ctx context.Context, checks []storage.Check, ops []storage.Op) error {
	err := s.Transactional.Txn(ctx, checks, ops)
	if err == nil && len(ops) == 1 && ops[0].Key == leaseKey && ops[0].Value != nil {
		select {
		case s.leased <- struct{}{}:
		default: // it was taken before: this renews it
		}
	}
	return err
}

func (s *sharedStorage) Watch(context.Context) <-chan storage.Change {
	return make(chan storage.Change) // there is no other server to report
}

func (s *sharedStorage) Close(ctx context.Context) error {
	lease, err := storage.GetOptional(context.WithoutCancel(ctx), s, leaseKey)
	if err == nil && lease != nil {
		err = errors.New("the webhooks still hold their lease")
	}
	s.closed <- err
	return s.Transactional.Close(ctx)
}

// TestShutdownStopsWebhooks checks that a server told to stop waits for its
// webhooks to, before it closes the storage: they release their lease there,
// and until they do, another server waits for it to lapse.
func TestShutdownStopsWebhooks(t *testing.T) {
	store := &sharedStorage{leased: make(chan struct{}, 1), closed: make(chan error, 1)}
	storage.StorageOptions["shared"] = func(conf map[string]string) (storage.Storage, error) {
		bolt, err := storage.NewBoltStorage(conf)
		if err != nil {
			return nil, err
		}
		store.Transactional = bolt.(storage.Transactional)
		return store, nil
	}
	t.Cleanup(func() { delete(storage.StorageOptions, "shared") })

	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cmd := testCmd(t, "--config", writeConfig(t, filepath.Join(t.TempDir(), "realm.json"), fmt.Sprintf(
		`{"server":{"port":"%d","storage":"shared","options":{"path":%q},"webhooks":[{"name":"site","url":"https://www.example.com/","paths":["/prod/"],"secret":%q}]}}`,
		port, t.TempDir(), authtest.Ref(t, webhooks.NewSecret()))))

	t.Cleanup(func() { signal.Reset(syscall.SIGINT, syscall.SIGTERM) })
	returned := make(chan error, 1)
	go func() { returned <- runServer(cmd) }()

	timeout := time.After(30 * time.Second)
	select {
	case <-store.leased:
	case err := <-returned:
		t.Fatalf("the server stopped early: %v", err)
	case <-timeout:
		t.Fatal("the webhooks took no lease")
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-returned:
		if err != nil {
			t.Errorf("the server stopped with %v", err)
		}
	case <-timeout:
		t.Fatal("the server did not stop")
	}
	if err := <-store.closed; err != nil {
		t.Errorf("as the storage closed: %v", err)
	}
}
