package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/auth/authtest"
	realmhttp "github.com/steviebps/realm/http"
	"github.com/steviebps/realm/pkg/storage"
)

// isolateConfig points the default config locations at empty temporary
// directories and clears the realm environment variables, returning the
// user-level and system-level default config paths.
func isolateConfig(t *testing.T) (userPath, systemPath string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	for _, name := range []string{ConfigEnv, AddressEnv, TokenEnv} {
		t.Setenv(name, "")
	}
	old := systemConfigDir
	systemConfigDir = filepath.Join(t.TempDir(), "etc", "realm")
	t.Cleanup(func() { systemConfigDir = old })

	paths := DefaultConfigPaths()
	userPath = paths[0]
	if len(paths) > 1 {
		systemPath = paths[1]
	}
	return userPath, systemPath
}

// testCmd stands in for rootCmd, which keeps flag values between executions.
func testCmd(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("config", "", "")
	cmd.Flags().String("address", "", "")
	cmd.Flags().String("token", "", "")
	cmd.Flags().String("port", "", "")
	cmd.Flags().Bool("dev", false, "")
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	cmd.SetContext(context.Background())
	return cmd
}

func writeConfig(t *testing.T, path, contents string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFindConfig(t *testing.T) {
	tests := []struct {
		name string
		// setup creates files and sets variables, returning the --config
		// flag value (or "") and the expected path.
		setup func(t *testing.T, userPath, systemPath string) (flag, want string)
	}{
		{"nothing", func(t *testing.T, _, _ string) (string, string) {
			return "", ""
		}},
		{"flag beats variable and defaults", func(t *testing.T, userPath, _ string) (string, string) {
			writeConfig(t, userPath, `{}`)
			t.Setenv(ConfigEnv, "/from/env.json")
			return "/from/flag.json", "/from/flag.json"
		}},
		{"variable beats defaults", func(t *testing.T, userPath, _ string) (string, string) {
			writeConfig(t, userPath, `{}`)
			t.Setenv(ConfigEnv, "/from/env.json")
			return "", "/from/env.json"
		}},
		{"user default beats system default", func(t *testing.T, userPath, systemPath string) (string, string) {
			writeConfig(t, userPath, `{}`)
			if systemPath != "" {
				writeConfig(t, systemPath, `{}`)
			}
			return "", userPath
		}},
		{"system default", func(t *testing.T, _, systemPath string) (string, string) {
			if systemPath == "" {
				t.Skip("no system config directory on this platform")
			}
			writeConfig(t, systemPath, `{}`)
			return "", systemPath
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, systemPath := isolateConfig(t)
			flag, want := tt.setup(t, userPath, systemPath)
			var args []string
			if flag != "" {
				args = []string{"--config", flag}
			}
			got, err := findConfig(testCmd(t, args...))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("findConfig = %q, want %q", got, want)
			}
		})
	}
}

// TestLoadConfigNamedFileMustExist verifies that a missing file named by
// $REALM_CONFIG is an error rather than a silent fall back to the defaults.
func TestLoadConfigNamedFileMustExist(t *testing.T) {
	userPath, _ := isolateConfig(t)
	writeConfig(t, userPath, `{"client":{"address":"http://default"}}`)
	t.Setenv(ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))

	if _, _, err := loadConfig(testCmd(t)); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("loadConfig with a missing $%s: err = %v", ConfigEnv, err)
	}
}

func TestSampleConfigs(t *testing.T) {
	t.Run("realm.json", func(t *testing.T) { testSampleConfig(t, "realm.json", true) })
	t.Run("realm.dev.json", func(t *testing.T) { testSampleConfig(t, "realm.dev.json", false) })
}

func testSampleConfig(t *testing.T, name string, requiresAuth bool) {
	ctx := context.Background()
	sample := filepath.Join("..", "configs", name)
	config, _, err := loadConfig(testCmd(t, "--config", sample))
	if err != nil {
		t.Fatal(err)
	}
	server := config.Server
	// a path whose parent does not exist yet, as in a fresh checkout
	server.StorageOptions["path"] = filepath.Join(t.TempDir(), server.StorageOptions["path"])

	chambers, err := storage.Open(ctx, server.StorageType, server.StorageOptions, server.Inheritable)
	if err != nil {
		t.Fatalf("opening %s's %q storage: %v", sample, server.StorageType, err)
	}
	defer func() {
		if err := chambers.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	root, err := chambers.Store().Get(ctx, "/")
	if err != nil || string(root.Value) != `{"rules":{}}` {
		t.Errorf("root = %v, %v; want the empty chamber Open creates", root, err)
	}

	if (server.Auth != nil) != requiresAuth {
		t.Fatalf("auth = %v, want it set: %v", server.Auth, requiresAuth)
	}
	if server.Auth == nil {
		return
	}
	if _, err := auth.New(ctx, *server.Auth, chambers.Store()); err == nil {
		t.Error("the server started without the secrets its config refers to")
	}
	t.Setenv("REALM_SECRET", authtest.Secret)
	t.Setenv("REALM_ADMIN_KEY_HASH", authtest.AdminKeyHash)
	if _, err := auth.New(ctx, *server.Auth, chambers.Store()); err != nil {
		t.Errorf("auth with the secrets set: %v", err)
	}
}

func TestNewClientAddress(t *testing.T) {
	tests := []struct {
		name   string
		flag   string
		env    string
		config string // client.address in the default config file
		want   string
	}{
		{name: "flag", flag: "http://flag", env: "http://env", config: "http://config", want: "flag"},
		{name: "variable", env: "http://env", config: "http://config", want: "env"},
		{name: "default config file", config: "http://config", want: "config"},
		{name: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, _ := isolateConfig(t)
			if tt.config != "" {
				writeConfig(t, userPath, `{"client":{"address":"`+tt.config+`"}}`)
			}
			t.Setenv(AddressEnv, tt.env)
			var args []string
			if tt.flag != "" {
				args = []string{"--address", tt.flag}
			}

			c, err := newClient(testCmd(t, args...))
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), AddressEnv) {
					t.Fatalf("newClient without an address: err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			req, err := c.NewRequest(context.Background(), "GET", "/v1/chambers/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if req.URL.Host != tt.want {
				t.Fatalf("request host = %q, want %q", req.URL.Host, tt.want)
			}
		})
	}
}

// TestNewClientOutwaitsTheServer checks that the CLI is still waiting when the
// server answers a write its storage never finished, so that it reports the
// server's error rather than a timeout of its own.
func TestNewClientOutwaitsTheServer(t *testing.T) {
	isolateConfig(t)
	c, err := newClient(testCmd(t, "--address", "http://realm"))
	if err != nil {
		t.Fatal(err)
	}
	if answered := realmhttp.DefaultHandlerTimeout + storage.UpdateGrace; c.Timeout() <= answered {
		t.Errorf("the CLI waits %v, want longer than the %v the server may take", c.Timeout(), answered)
	}
}

// TestNewClientToken checks the references client.token takes. Unlike the
// server's, an unset variable means no token, so the CLI still works
// against a server without auth.
func TestNewClientToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	t.Cleanup(srv.Close)
	file := writeConfig(t, filepath.Join(t.TempDir(), "token"), "token-from-file\n")
	empty := writeConfig(t, filepath.Join(t.TempDir(), "empty"), "\n")
	tests := []struct {
		name, token, env, want, err string
	}{
		{name: "a variable", token: "${REALM_TEST_TOKEN}", env: "token-from-env", want: "Bearer token-from-env"},
		{name: "a variable, unbraced", token: "$REALM_TEST_TOKEN", env: "token-from-env", want: "Bearer token-from-env"},
		{name: "an unset variable means no token", token: "${REALM_TEST_TOKEN}"},
		{name: "a file", token: "${file:" + file + "}", want: "Bearer token-from-file"},
		{name: "an empty file", token: "${file:" + empty + "}", err: "client.token: ${file:" + empty + "}"},
		{name: "a file that cannot be read", token: "${file:/nonexistent/realm/token}", err: "client.token: ${file:/nonexistent/realm/token}"},
		{name: "written into the config", token: "token-as-written", want: "Bearer token-as-written"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userPath, _ := isolateConfig(t)
			// a file reference is a path, with backslashes on Windows
			config, err := json.Marshal(map[string]any{"client": map[string]string{"token": tt.token}})
			if err != nil {
				t.Fatal(err)
			}
			writeConfig(t, userPath, string(config))
			t.Setenv("REALM_TEST_TOKEN", tt.env)
			c, err := newClient(testCmd(t, "--address", srv.URL))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("newClient = %v, want an error naming %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got = "unsent"
			res, err := c.PerformRequest(context.Background(), http.MethodGet, "/v1/chambers/", nil)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if got != tt.want {
				t.Errorf("Authorization = %q, want %q", got, tt.want)
			}
		})
	}
}
