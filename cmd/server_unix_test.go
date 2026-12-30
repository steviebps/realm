//go:build unix

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/helper/logging"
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

// freePort returns a port that nothing listened on a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// serverTimeout ends a test whose server never starts, or never stops.
const serverTimeout = 30 * time.Second

// startServer runs the server cmd configures, and returns what it returns,
// once ready receives. It fails the test when the server stops
// first.
func startServer(t *testing.T, cmd *cobra.Command, ready <-chan struct{}) (returned <-chan error) {
	t.Helper()
	t.Cleanup(func() { signal.Reset(syscall.SIGINT, syscall.SIGTERM) })
	result := make(chan error, 1)
	go func() { result <- runServer(cmd) }()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("the server stopped early: %v", err)
	case <-time.After(serverTimeout):
		t.Fatal("the server did not get ready")
	}
	return result
}

// sendStop tells the server startServer started to stop, as an orchestrator
// does.
func sendStop(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

// awaitStop waits until the server has returned, and checks that it returned
// no error.
func awaitStop(t *testing.T, returned <-chan error) {
	t.Helper()
	select {
	case err := <-returned:
		if err != nil {
			t.Errorf("the server stopped with %v", err)
		}
	case <-time.After(serverTimeout):
		t.Fatal("the server did not stop")
	}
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

	port := freePort(t)
	cmd := testCmd(t, "--config", writeConfig(t, filepath.Join(t.TempDir(), "realm.json"), fmt.Sprintf(
		`{"server":{"port":"%d","storage":"shared","options":{"path":%q},"webhooks":[{"name":"site","url":"https://www.example.com/","paths":["/prod/"],"secret":%q}]}}`,
		port, t.TempDir(), authtest.Ref(t, webhooks.NewSecret()))))

	returned := startServer(t, cmd, store.leased)
	sendStop(t)
	awaitStop(t, returned)
	if err := <-store.closed; err != nil {
		t.Errorf("as the storage closed: %v", err)
	}
}

// awaitedLog is a log's output; written receives once a line holds text.
type awaitedLog struct {
	text    string
	written chan struct{}
}

func (l *awaitedLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), l.text) {
		select {
		case l.written <- struct{}{}:
		default: // an earlier line held it
		}
	}
	return len(p), nil
}

// TestShutdownDrainsStreams checks that a server told to stop ends the streams
// it holds open itself, so that their clients see them end and reconnect
// elsewhere, rather than cutting them off once its wait for them is over.
func TestShutdownDrainsStreams(t *testing.T) {
	const streams = 3
	port := freePort(t)
	cmd := testCmd(t, "--dev", "--port", strconv.Itoa(port)) // drains at once
	log := &awaitedLog{text: "Listening on port", written: make(chan struct{}, 1)}
	cmd.SetContext(logging.New(log).WithContext(cmd.Context()))
	returned := startServer(t, cmd, log.written)

	// only ends a test whose streams would otherwise never
	ctx, cancel := context.WithTimeout(t.Context(), serverTimeout)
	defer cancel()
	ended := make(chan error, streams)
	for range streams {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/chambers/?watch=true", port), nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Header.Get("Content-Type"); got != "text/event-stream" {
			t.Fatalf("the server answered %s with %q, want a stream", res.Status, got)
		}
		go func() {
			defer res.Body.Close()
			// io.ErrUnexpectedEOF when the connection is cut off
			_, err := io.Copy(io.Discard, res.Body)
			ended <- err
		}()
	}

	sendStop(t)
	for range streams {
		if err := <-ended; err != nil {
			t.Errorf("a stream was cut off: %v", err)
		}
	}
	awaitStop(t, returned)
}
