package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fileRef returns a reference, ${file:/path}, to a new file that holds
// value, as a platform mounts a secret.
func fileRef(t *testing.T, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	return "${file:" + p + "}"
}

// TestStorageCredentials checks that a backend refuses a password written
// into the config, as docs/design/auth.md ("Supplying secrets") says, and
// takes one through a reference, without showing it in an error.
func TestStorageCredentials(t *testing.T) {
	t.Setenv("REALM_TEST_EMPTY", "")
	ref := func(value string) string { return fileRef(t, value) }
	const refused = "holds a password"
	tests := []struct {
		name    string
		backend string
		conf    map[string]string
		// err is part of the error; "failed to connect" for a config
		// realm takes, to a server that is not there
		err string
	}{
		{"a postgres url's password", "postgres", map[string]string{"url": "postgres://realm:hunter2@db/realm"}, refused},
		{"a postgresql url's password", "postgres", map[string]string{"url": "postgresql://realm:hunter2@db/realm?sslmode=require"}, refused},
		{"a password parameter", "postgres", map[string]string{"url": "postgres://realm@db/realm?password=hunter2"}, refused},
		{"an sslpassword parameter", "postgres", map[string]string{"url": "postgres://realm@db/realm?sslmode=verify-full&sslpassword=hunter2"}, refused},
		{"a password keyword", "postgres", map[string]string{"url": "host=db user=realm password=hunter2"}, refused},
		{"a password keyword in capitals, spaced", "postgres", map[string]string{"url": "host=db user=realm PASSWORD = hunter2"}, refused},
		{"an sslpassword keyword", "postgres", map[string]string{"url": "host=db sslpassword='hunter2'"}, refused},
		{"an encoded password parameter", "postgres", map[string]string{"url": "postgres://realm@db/realm?pass%77ord=hunter2"}, refused},
		{"a password that does not parse", "postgres", map[string]string{"url": "postgres://realm:hun#ter2@db/realm"}, refused},
		{"a url from an unset variable", "postgres", map[string]string{"url": "${REALM_TEST_EMPTY}"}, "postgres 'url': ${REALM_TEST_EMPTY}"},
		{"a url with an empty password", "postgres", map[string]string{"url": "postgres://realm:@127.0.0.1:1/realm?connect_timeout=1&passfile=/nonexistent/password"}, "failed to connect"},
		{"a url without a password", "postgres", map[string]string{"url": "postgres://realm@127.0.0.1:1/realm?connect_timeout=1&passfile=/nonexistent/password"}, "failed to connect"},
		{"a url with a password, by reference", "postgres", map[string]string{"url": ref("postgres://realm:hunter2@127.0.0.1:1/realm?connect_timeout=1")}, "failed to connect"},
		{"an etcd password", "etcd", map[string]string{"endpoints": "http://127.0.0.1:1", "password": "hunter2"}, "etcd 'password' must be a reference"},
		{"an etcd password from an unset variable", "etcd", map[string]string{"endpoints": "http://127.0.0.1:1", "password": "${REALM_TEST_EMPTY}"}, "etcd 'password': ${REALM_TEST_EMPTY}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := StorageOptions[tt.backend](tt.conf)
			if err == nil {
				_ = s.Close(t.Context())
				t.Fatalf("%s storage opened, want %q", tt.backend, tt.err)
			}
			if !strings.Contains(err.Error(), tt.err) {
				t.Errorf("err = %v, want one saying %q", err, tt.err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error shows the password: %v", err)
			}
		})
	}
}
