package cmd

import (
	"bytes"
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/steviebps/realm/auth"
	realmhttp "github.com/steviebps/realm/http"
	"github.com/steviebps/realm/pkg/storage"
)

// runKeys runs "realm client keys <args>" against addr with token, returning
// its standard output and standard error.
func runKeys(t *testing.T, addr, token string, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs(append(append([]string{"client", "keys"}, args...), "--address", addr, "--token", token))
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		_ = rootCmd.PersistentFlags().Set("token", "")
	})
	err := rootCmd.Execute()
	// flags keep their values between runs of the same command
	clientKeysCreate.Flags().VisitAll(func(f *pflag.Flag) {
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	})
	return stdout.String(), stderr.String(), err
}

func TestClientKeys(t *testing.T) {
	const adminKey = "admin-0123456789abcdef0123456789abcdef"
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stg.Close(context.Background()) })
	h, err := realmhttp.NewHandler(context.Background(), realmhttp.HandlerConfig{Chambers: storage.NewChambers(stg, false), Auth: &auth.Config{AdminKey: adminKey}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	token, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "ci", "--access", "write", "--path", "/prod/")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, auth.TokenPrefix) {
		t.Fatalf("create printed %q, want a token", token)
	}
	m := regexp.MustCompile(`\(([0-9a-f]+)\)`).FindStringSubmatch(msg)
	if m == nil {
		t.Fatalf("create message %q names no key ID", msg)
	}
	id := m[1]

	if _, _, err := runKeys(t, srv.URL, token, "list"); err == nil || !strings.Contains(err.Error(), "administrators") {
		t.Errorf("list with a write key: err = %v, want refusal", err)
	}
	out, _, err := runKeys(t, srv.URL, adminKey, "list")
	if err != nil || !strings.Contains(out, id) || !strings.Contains(out, "key:admin") {
		t.Fatalf("list = %q, %v", out, err)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "revoke", id); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "revoke", id); err == nil {
		t.Error("revoking twice succeeded")
	}
	if out, _, _ := runKeys(t, srv.URL, adminKey, "list"); strings.Contains(out, id) {
		t.Errorf("revoked key still listed: %q", out)
	}

	// --catalog lets a key label catalog values
	t.Cleanup(func() { _ = clientKeysCreate.Flags().Set("catalog", "false") })
	if _, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "onboarding", "--access", "write", "--path", "/prod/tenants/", "--catalog"); err != nil || !strings.Contains(msg, "may label catalog values") {
		t.Fatalf("create --catalog: %q, %v", msg, err)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "browser", "--access", "evaluate", "--catalog"); err == nil || !strings.Contains(err.Error(), "cannot label the catalog") {
		t.Errorf("create an evaluate key with --catalog: err = %v, want refusal", err)
	}
	out, _, err = runKeys(t, srv.URL, adminKey, "list")
	if err != nil || !regexp.MustCompile(`onboarding\s+write\s+/prod/tenants/\s.*\skey:admin\s+yes\s`).MatchString(out) {
		t.Errorf("list = %q, %v; want the onboarding key labeling the catalog", out, err)
	}
}

func TestClientKeysDelegate(t *testing.T) {
	const adminKey = "admin-0123456789abcdef0123456789abcdef"
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stg.Close(context.Background()) })
	h, err := realmhttp.NewHandler(context.Background(), realmhttp.HandlerConfig{Chambers: storage.NewChambers(stg, false), Auth: &auth.Config{AdminKey: adminKey}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "sdk", "--access", "read", "--delegate"); err == nil || !strings.Contains(err.Error(), "only write keys may be delegate keys") {
		t.Errorf("create a delegate read key: err = %v, want refusal", err)
	}
	_, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "settings-api", "--access", "write", "--path", "/prod/", "--delegate")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(msg, "delegate write key") {
		t.Errorf("create message %q does not say the key is a delegate key", msg)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "ci", "--access", "write"); err != nil {
		t.Fatalf("create: %v", err)
	}

	out, _, err := runKeys(t, srv.URL, adminKey, "list")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasSuffix(strings.TrimSpace(lines[0]), "DELEGATE") {
		t.Fatalf("list = %q, want a header ending in DELEGATE and two keys", out)
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		// the last column, so the others keep their places
		got := fields[len(fields)-1]
		if want := map[string]string{"settings-api": "yes", "ci": "no"}[fields[1]]; got != want {
			t.Errorf("delegate of %s = %q, want %q (line %q)", fields[1], got, want, line)
		}
	}
}
