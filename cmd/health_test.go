package cmd

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runHealthWith runs the health command with args, as realm would.
func runHealthWith(t *testing.T, args ...string) error {
	t.Helper()
	cmd := testCmd(t, args...)
	cmd.SetOut(io.Discard)
	return runHealth(cmd)
}

func TestHealth(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		err     string
	}{
		{name: "ready", handler: func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/readyz" {
				t.Errorf("%s %s, want GET /readyz", r.Method, r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("Authorization = %q, want no key sent to a public route", got)
			}
			_, _ = io.WriteString(w, "ok\n")
		}},
		{name: "not ready", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "storage unavailable\n")
		}, err: "503 Service Unavailable: storage unavailable"},
		{name: "not realm", handler: http.NotFound, err: "404 Not Found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(TokenEnv, "a-key")
			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)
			err := runHealthWith(t, "--address", srv.URL)
			if tt.err == "" && err != nil {
				t.Fatal(err)
			}
			if tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("health = %v, want an error saying %q", err, tt.err)
			}
		})
	}
}

// TestHealthFindsTheConfiguredServer checks that health asks the server that
// the config file is for, and never the one that the CLI's own settings name.
// Over HTTPS, it takes a certificate that the configured file vouches for,
// though it names another host than the one asked, and no other.
func TestHealthFindsTheConfiguredServer(t *testing.T) {
	tests := []struct {
		name  string
		hosts []string
		// other has the server present another certificate than the config
		// file's first, and bundled adds that one to the file
		other, bundled bool
		err            string
	}{
		{name: "a certificate", hosts: []string{"realm.example.com"}},
		{name: "a wildcard certificate", hosts: []string{"*.example.com"}},
		{name: "another certificate", hosts: []string{"realm.example.com"}, other: true, err: "certificate signed by unknown authority"},
		{name: "another certificate that the file vouches for", hosts: []string{"realm.example.com"}, other: true, bundled: true},
		{name: "a certificate that names no host", err: "names no host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, _ := isolateConfig(t)
			certFile, keyFile := writeCert(t, t.TempDir(), 1, time.Now(), tt.hosts...)
			served, servedKey := certFile, keyFile
			if tt.other {
				served, servedKey = writeCert(t, t.TempDir(), 2, time.Now(), tt.hosts...)
			}
			if tt.bundled {
				first, err := os.ReadFile(certFile)
				if err != nil {
					t.Fatal(err)
				}
				second, err := os.ReadFile(served)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(certFile, append(first, second...), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cert, err := tls.LoadX509KeyPair(served, servedKey)
			if err != nil {
				t.Fatal(err)
			}
			asked := false
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			// %q: a path on Windows holds backslashes
			writeConfig(t, userPath, fmt.Sprintf(
				`{"client":{"address":"http://192.0.2.1"},"server":{"port":"%d","certFile":%q,"keyFile":%q}}`,
				srv.Listener.Addr().(*net.TCPAddr).Port, certFile, keyFile))
			t.Setenv(AddressEnv, "http://192.0.2.1")

			err = runHealthWith(t)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("health = %v, want an error saying %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !asked {
				t.Error("health did not ask the configured server")
			}
		})
	}
}

// TestHealthSetsUpNoTelemetry checks that a health check, which inherits the
// server's environment in a container, exports nothing.
func TestHealthSetsUpNoTelemetry(t *testing.T) {
	t.Setenv(TracesEnv, tracesStdout)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		shutdownFn = nil
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		_ = rootCmd.PersistentFlags().Set("address", "")
	})
	rootCmd.SetArgs([]string{"health", "--address", srv.URL})
	rootCmd.SetOut(io.Discard)
	// cobra keeps healthCmd's first context, so it must outlive this test for
	// the test to be repeated
	if err := rootCmd.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if shutdownFn != nil {
		t.Error("health set telemetry up")
	}
}

func TestLocalServer(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   string
		err    string
	}{
		{name: "no config file", want: "http://127.0.0.1:8080"},
		{name: "no port", config: `{"server":{}}`, want: "http://127.0.0.1:8080"},
		{name: "a port", config: `{"server":{"port":"9000"}}`, want: "http://127.0.0.1:9000"},
		{name: "a certificate that is missing", config: `{"server":{"certFile":"/nonexistent/c","keyFile":"/nonexistent/k"}}`, err: "/nonexistent/c"},
		{name: "not a port", config: `{"server":{"port":"http"}}`, err: `invalid port "http"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, _ := isolateConfig(t)
			if tt.config != "" {
				writeConfig(t, userPath, tt.config)
			}
			got, err := localServer(testCmd(t))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("localServer = %v, want an error saying %q", err, tt.err)
				}
				return
			}
			if err != nil || got.Address != tt.want {
				t.Fatalf("localServer = %q, %v, want %q", got.Address, err, tt.want)
			}
		})
	}

	t.Run("a config file that is missing", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.json")
		if _, err := localServer(testCmd(t, "--config", missing)); err == nil {
			t.Error("localServer took a missing --config for none")
		}
	})
}
