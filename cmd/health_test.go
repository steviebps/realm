package cmd

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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
// the config file is for, though that server's certificate names another host,
// and never the one that the CLI's own settings name.
func TestHealthFindsTheConfiguredServer(t *testing.T) {
	userPath, _ := isolateConfig(t)
	asked := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	t.Cleanup(srv.Close)
	writeConfig(t, userPath, fmt.Sprintf(
		`{"client":{"address":"http://192.0.2.1"},"server":{"port":"%d","certFile":"cert.pem","keyFile":"key.pem"}}`,
		srv.Listener.Addr().(*net.TCPAddr).Port))
	t.Setenv(AddressEnv, "http://192.0.2.1")
	if err := runHealthWith(t); err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Error("health did not ask the configured server")
	}
}

// TestHealthVerifiesNamedServers checks that health skips verification only
// for the server on this machine, which it finds through its config.
func TestHealthVerifiesNamedServers(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	if err := runHealthWith(t, "--address", srv.URL); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("health = %v, want the unknown certificate refused", err)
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

func TestLocalAddress(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   string
		err    string
	}{
		{name: "no config file", want: "http://127.0.0.1:8080"},
		{name: "no port", config: `{"server":{}}`, want: "http://127.0.0.1:8080"},
		{name: "a port", config: `{"server":{"port":"9000"}}`, want: "http://127.0.0.1:9000"},
		{name: "a certificate", config: `{"server":{"port":"8443","certFile":"c","keyFile":"k"}}`, want: "https://127.0.0.1:8443"},
		{name: "not a port", config: `{"server":{"port":"http"}}`, err: `invalid port "http"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, _ := isolateConfig(t)
			if tt.config != "" {
				writeConfig(t, userPath, tt.config)
			}
			got, err := localAddress(testCmd(t))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("localAddress = %v, want an error saying %q", err, tt.err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("localAddress = %q, %v, want %q", got, err, tt.want)
			}
		})
	}

	t.Run("a config file that is missing", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.json")
		if _, err := localAddress(testCmd(t, "--config", missing)); err == nil {
			t.Error("localAddress took a missing --config for none")
		}
	})
}
