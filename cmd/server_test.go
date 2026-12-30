package cmd

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeCert writes a self-signed certificate with the given serial number, for
// hosts, and its key to dir, setting both files' modification time to mod.
func writeCert(t *testing.T, dir string, serial int64, mod time.Time, hosts ...string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "realm.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     hosts,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{certFile, keyFile} {
		if err := os.Chtimes(f, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

func serialOf(t *testing.T, c *tls.Certificate) int64 {
	t.Helper()
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.SerialNumber.Int64()
}

func TestCertReloader(t *testing.T) {
	old := certCheckInterval
	certCheckInterval = 0
	t.Cleanup(func() { certCheckInterval = old })

	dir := t.TempDir()
	start := time.Now().Add(-time.Hour)
	certFile, keyFile := writeCert(t, dir, 1, start)
	c, err := newCertReloader(context.Background(), certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	get := func() int64 {
		t.Helper()
		cert, err := c.GetCertificate(nil)
		if err != nil {
			t.Fatal(err)
		}
		return serialOf(t, cert)
	}
	if got := get(); got != 1 {
		t.Fatalf("serial = %d, want 1", got)
	}

	// a renewal is picked up
	writeCert(t, dir, 2, start.Add(time.Minute))
	if got := get(); got != 2 {
		t.Fatalf("after renewal, serial = %d, want 2", got)
	}

	// a half-written renewal keeps the current certificate
	if err := os.WriteFile(certFile, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != 2 {
		t.Fatalf("with a broken file, serial = %d, want 2", got)
	}
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != 2 {
		t.Fatalf("with a missing key, serial = %d, want 2", got)
	}

	// a broken certificate stops startup
	if _, err := newCertReloader(context.Background(), certFile, keyFile); err == nil {
		t.Fatal("newCertReloader accepted a missing key")
	}
}

// TestServerRefusesMisspelledConfig checks that a server does not start with a
// setting it does not know, which it would otherwise ignore.
func TestServerRefusesMisspelledConfig(t *testing.T) {
	// maxStreams stops a server that takes the setting before it listens,
	// which would otherwise run on
	tests := []struct {
		name, server, err string
	}{
		{"a field", `{"storage":"bigcache","maxStreams":-1,"inheritble":true}`, `unknown field "inheritble"`},
		{"a field of auth", `{"storage":"bigcache","maxStreams":-1,"auth":{"secrte":"${REALM_SECRET}"}}`, `unknown field "secrte"`},
		{"a storage option", `{"storage":"bigcache","maxStreams":-1,"options":{"life_windw":"1h"}}`, `no option "life_windw"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, filepath.Join(t.TempDir(), "realm.json"), `{"server":`+tt.server+`}`)
			if err := runServer(testCmd(t, "--config", path)); err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Fatalf("runServer = %v, want an error saying %q", err, tt.err)
			}
		})
	}
}

// TestResumeStreamsFor checks how the setting is read: not set, it leaves the
// handler its default, and "0" turns resuming off.
func TestResumeStreamsFor(t *testing.T) {
	const off = -1
	for setting, want := range map[string]time.Duration{
		"":    0,
		"6h":  6 * time.Hour,
		"90m": 90 * time.Minute,
		"0":   off,
		"0s":  off,
	} {
		got, err := resumeStreamsFor(setting)
		if err != nil || got != want {
			t.Errorf("resumeStreamsFor(%q) = %v, %v; want %v", setting, got, err, want)
		}
	}
	for _, setting := range []string{"-1h", "6", "never"} {
		if got, err := resumeStreamsFor(setting); err == nil {
			t.Errorf("resumeStreamsFor(%q) = %v, want an error", setting, got)
		}
	}
}

// TestBuildVersion checks which builds a server takes for its own: those of the
// same release or, for one that is not a release, of the same executable.
func TestBuildVersion(t *testing.T) {
	build := func(content string) string { return writeConfig(t, filepath.Join(t.TempDir(), "realm"), content) }
	unreadable := filepath.Join(t.TempDir(), "missing")
	for _, tt := range []struct {
		name, version, executable, otherVersion, otherExecutable string
		same                                                     bool
	}{
		{"one release, for two platforms", "0.14.0", build("a"), "0.14.0", build("b"), true},
		{"two releases", "0.14.0", build("a"), "0.15.0", build("a"), false},
		{"one build that is not a release", Version, build("a"), Version, build("a"), true},
		{"two builds without a version", Version, build("a"), Version, build("b"), false},
		{"two builds of one name", "staging", build("a"), "staging", build("b"), false},
		{"two builds before one release", "0.14.0-next", build("a"), "0.14.0-next", build("b"), false},
		{"an executable that cannot be read", Version, unreadable, Version, unreadable, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, other := buildVersion(t.Context(), tt.version, tt.executable), buildVersion(t.Context(), tt.otherVersion, tt.otherExecutable)
			if (got == other) != tt.same {
				t.Errorf("versions %q and %q; want them to be the same: %v", got, other, tt.same)
			}
		})
	}
}

func TestRedactOptions(t *testing.T) {
	cases := []struct {
		name, option, value, want string
	}{
		{"etcd password", "password", "hunter2", "xxxxx"},
		{"etcd password reference", "password", "${REALM_ETCD_PASSWORD}", "xxxxx"},
		{"empty option", "password", "", ""},
		{"unknown option", "access_key", "hunter2", "xxxxx"},
		{"url password", "url", "postgres://realm:hunter2@db:5432/realm?sslmode=verify-full", "postgres://realm:xxxxx@db:5432/realm?sslmode=verify-full"},
		{"url password parameter", "url", "postgres://realm@db:5432/realm?sslmode=verify-full&password=hunter2", "xxxxx"},
		{"url sslpassword parameter", "url", "postgres://realm@db:5432/realm?sslpassword=hunter2", "xxxxx"},
		{"url password with an unescaped #", "url", "postgres://realm:hun#ter2@db:5432/realm", "xxxxx"},
		{"url password with an unescaped /", "url", "postgres://realm:1234/hunter2@db/realm", "xxxxx"},
		{"url password with a comma", "url", "postgres://realm:hun,ter2@db/realm", "postgres://realm:xxxxx@db/realm"},
		{"url user", "url", "postgres://realm@db:5432/realm", "postgres://realm@db:5432/realm"},
		{"keyword password", "url", "host=db user=realm password=hunter2", "xxxxx"},
		{"keyword password with spaces", "url", "host=db user=realm password = hunter2", "xxxxx"},
		{"keyword password in capitals", "url", "host=db user=realm PASSWORD=hunter2", "xxxxx"},
		{"url without credentials", "url", "postgres://db:5432/realm?sslmode=require", "postgres://db:5432/realm?sslmode=require"},
		{"keywords without credentials", "url", "host=db user=realm sslmode=require", "host=db user=realm sslmode=require"},
		{"endpoint password", "endpoint", "https://minio:hunter2@minio.internal:9000", "https://minio:xxxxx@minio.internal:9000"},
		{"endpoints", "endpoints", "https://etcd-0:2379,https://etcd-1:2379", "https://etcd-0:2379,https://etcd-1:2379"},
		{"username", "username", "realm", "realm"},
		{"key file", "key_file", "/etc/realm/etcd-client.key", "/etc/realm/etcd-client.key"},
		{"path", "path", "./.realm", "./.realm"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := redactOptions(map[string]string{c.option: c.value})
			if len(got) != 1 || got[c.option] != c.want {
				t.Fatalf("redactOptions(%s: %q) = %q, want %s: %q", c.option, c.value, got, c.option, c.want)
			}
		})
	}
}

// TestShutdownLetsRequestsFinish verifies that shutting the server down
// starts draining its streams and lets a request in flight finish, rather
// than cancelling it.
func TestShutdownLetsRequestsFinish(t *testing.T) {
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	started, release := make(chan struct{}), make(chan struct{})
	cancelled := make(chan bool, 1)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
				cancelled <- false
			case <-r.Context().Done():
				cancelled <- true
			}
		}),
		BaseContext: func(net.Listener) context.Context { return baseCtx },
	}
	drainStreams := make(chan struct{})
	drainOnShutdown(server, drainStreams)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	responded := make(chan error, 1)
	go func() {
		res, err := http.Get("http://" + ln.Addr().String())
		if err == nil {
			res.Body.Close()
		}
		responded <- err
	}()

	<-started
	shutdown := make(chan error, 1)
	go func() { shutdown <- server.Shutdown(context.Background()) }()
	<-drainStreams
	close(release)
	if <-cancelled {
		t.Error("shutdown cancelled a request in flight")
	}
	if err := <-responded; err != nil {
		t.Errorf("the request in flight got %v", err)
	}
	if err := <-shutdown; err != nil {
		t.Errorf("Shutdown = %v", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve = %v, want ErrServerClosed", err)
	}
}

// TestShutdownClosesStalledConnections checks that a response blocked in a
// write to a client that stopped reading (as a watch stream can be) does not
// hold up shutdown: once the wait is over, its connection is closed.
func TestShutdownClosesStalledConnections(t *testing.T) {
	writing := make(chan struct{})
	wrote := make(chan error, 1)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			chunk := make([]byte, 64<<10)
			rc := http.NewResponseController(w)
			for i := 0; ; i++ {
				_, err := w.Write(chunk)
				if err == nil {
					err = rc.Flush()
				}
				if i == 0 {
					close(writing)
				}
				if err != nil {
					// blocked until the client reads, or its connection closes
					wrote <- err
					return
				}
			}
		}),
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	// a client that sends its request and never reads the response
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: realm\r\n\r\n")); err != nil {
		t.Fatal(err)
	}

	<-writing
	if err := shutdown(context.Background(), server, 10*time.Millisecond); err != nil {
		t.Errorf("shutdown = %v, want the stalled connection closed", err)
		server.Close() // so the stalled handler returns
	}
	if err := <-wrote; err == nil {
		t.Error("the stalled response's write succeeded")
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve = %v, want ErrServerClosed", err)
	}
}

// TestRunInBackground checks that stop waits for what runs, which still needs
// the storage the server closes next.
func TestRunInBackground(t *testing.T) {
	returned := false
	stop := runInBackground(t.Context(), func(ctx context.Context) {
		<-ctx.Done()
		returned = true
	})
	stop()
	if !returned {
		t.Error("stop returned first")
	}
}
