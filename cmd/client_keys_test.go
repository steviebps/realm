package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/client"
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
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			_ = sv.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	})
	return stdout.String(), stderr.String(), err
}

// adminKey is the admin key of the servers keysServer starts.
const adminKey = authtest.AdminKey

func keysServer(t *testing.T) *httptest.Server {
	t.Helper()
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stg.Close(context.Background()) })
	h, err := realmhttp.NewHandler(context.Background(), realmhttp.HandlerConfig{Chambers: storage.NewChambers(stg, false), Auth: &auth.Config{Secret: authtest.SecretRef(t), AdminKeyHashes: []string{authtest.AdminKeyHash}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestClientKeys(t *testing.T) {
	srv := keysServer(t)

	token, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "ci", "--access", "write", "--path", "/prod/")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, auth.KeyPrefix) {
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
	if err != nil || !strings.Contains(out, id) || !strings.Contains(out, "key:admin ("+authtest.AdminKeyID+")") {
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
	if _, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "onboarding", "--access", "write", "--path", "/prod/tenants/", "--catalog"); err != nil || !strings.Contains(msg, "may label catalog values") {
		t.Fatalf("create --catalog: %q, %v", msg, err)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "browser", "--access", "evaluate", "--catalog"); err == nil || !strings.Contains(err.Error(), "cannot label the catalog") {
		t.Errorf("create an evaluate key with --catalog: err = %v, want refusal", err)
	}
	out, _, err = runKeys(t, srv.URL, adminKey, "list")
	if err != nil || !regexp.MustCompile(`onboarding\s+write\s+/prod/tenants/\s.*\skey:admin \(`+authtest.AdminKeyID+`\)\s+yes\s`).MatchString(out) {
		t.Errorf("list = %q, %v; want the onboarding key labeling the catalog", out, err)
	}
}

func TestClientKeysDelegate(t *testing.T) {
	srv := keysServer(t)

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
	if len(lines) != 3 || !strings.Contains(lines[0], "DELEGATE") {
		t.Fatalf("list = %q, want a header with DELEGATE and two keys", out)
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		// DELEGATE is second to last, before ATTRIBUTES
		got := fields[len(fields)-2]
		if want := map[string]string{"settings-api": "yes", "ci": "no"}[fields[1]]; got != want {
			t.Errorf("delegate of %s = %q, want %q (line %q)", fields[1], got, want, line)
		}
	}
}

func TestClientKeysAttributes(t *testing.T) {
	srv := keysServer(t)

	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "bad", "--access", "evaluate", "--attr", "noequals"); err == nil || !strings.Contains(err.Error(), "want name=value") {
		t.Errorf("malformed --attr: err = %v, want name=value error", err)
	}
	if _, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "sdk", "--access", "read", "--attr", "tenantId=t-42"); err == nil || !strings.Contains(err.Error(), "only evaluate keys may fix attributes") {
		t.Errorf("read key with --attr: err = %v, want refusal", err)
	}

	_, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "tablet-loc-7", "--access", "evaluate", "--path", "/prod/", "--attr", "tenantId=t-42", "--attr", "locationId=loc-7")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(msg, "locationId=loc-7, tenantId=t-42") {
		t.Errorf("create message %q does not list fixed attributes", msg)
	}

	out, _, err := runKeys(t, srv.URL, adminKey, "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ATTRIBUTES") || !strings.Contains(out, "locationId=loc-7, tenantId=t-42") {
		t.Errorf("list = %q, want ATTRIBUTES column with fixed attributes", out)
	}
}

// runClient runs "realm client <args>" against addr with token, returning
// its error. Flags keep their values between runs of a command, so it resets
// those of the command it ran.
func runClient(t *testing.T, addr, token string, args ...string) error {
	t.Helper()
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs(append(append([]string{"client"}, args...), "--address", addr, "--token", token))
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	ran, err := rootCmd.ExecuteC()
	ran.Flags().VisitAll(func(f *pflag.Flag) {
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	})
	return err
}

// history returns the revisions of the chamber at path, newest first, read
// with token.
func history(t *testing.T, addr, token, path string) []realmhttp.Revision {
	t.Helper()
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: addr, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	req, err := c.NewAPIRequest(context.Background(), http.MethodGet, "/v1/history"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out api.HTTPErrorAndDataResponse
	var revs []realmhttp.Revision
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("history of %s: %d %v %v", path, res.StatusCode, out.Errors, err)
	}
	if err := json.Unmarshal(out.Data, &revs); err != nil {
		t.Fatalf("history of %s: %v", path, err)
	}
	return revs
}

// TestClientOnBehalfOf verifies that put and delete with --on-behalf-of name
// the user a delegate key changes a chamber for, which history records
// beside the key, and that the server refuses the name from a key without
// the capability, and a blank one.
func TestClientOnBehalfOf(t *testing.T) {
	srv := keysServer(t)

	delegate, msg, err := runKeys(t, srv.URL, adminKey, "create", "--name", "settings-api", "--access", "write", "--path", "/prod/", "--delegate")
	if err != nil {
		t.Fatalf("create the delegate key: %v", err)
	}
	delegate = strings.TrimSpace(delegate)
	m := regexp.MustCompile(`\(([0-9a-f]+)\)`).FindStringSubmatch(msg)
	if m == nil {
		t.Fatalf("create message %q names no key ID", msg)
	}
	delegateActor := "key:settings-api (" + m[1] + ")"
	ordinary, _, err := runKeys(t, srv.URL, adminKey, "create", "--name", "ci", "--access", "write", "--path", "/prod/")
	if err != nil {
		t.Fatalf("create the ordinary key: %v", err)
	}
	ordinary = strings.TrimSpace(ordinary)

	file := filepath.Join(t.TempDir(), "chamber.json")
	if err := os.WriteFile(file, []byte(`{"rules":{"kill":{"type":"boolean","value":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// chambers for the recursive delete below
	for _, p := range []string{"prod/tenants/t-1/", "prod/tenants/t-1/loc-1/"} {
		if err := runClient(t, srv.URL, adminKey, "put", p, "--file", file); err != nil {
			t.Fatalf("put %s: %v", p, err)
		}
	}

	const manager = "manager@tenant.example"
	const t42 = "/prod/tenants/t-42/"
	type change struct {
		actor      string
		operation  realmhttp.Operation
		onBehalfOf string
	}
	tests := []struct {
		name  string
		token string
		args  []string
		// wantErr is part of the error the command must fail with, which
		// must then leave history unchanged; "" means it must succeed.
		wantErr string
		// paths are the chambers whose newest revision must be want.
		paths []string
		want  change
	}{
		{
			name: "put names the user", token: delegate,
			args:  []string{"put", t42, "--file", file, "--on-behalf-of", manager},
			paths: []string{t42}, want: change{delegateActor, realmhttp.PutOperation, manager},
		},
		{
			name: "put without it names nobody", token: delegate,
			args:  []string{"put", t42, "--file", file},
			paths: []string{t42}, want: change{delegateActor, realmhttp.PutOperation, ""},
		},
		{
			name: "a key without the capability is refused", token: ordinary,
			args:    []string{"put", t42, "--file", file, "--on-behalf-of", manager},
			wantErr: "create a delegate key", paths: []string{t42},
		},
		{
			name: "a blank name is refused", token: delegate,
			args:    []string{"put", t42, "--file", file, "--on-behalf-of", " "},
			wantErr: "must not be blank", paths: []string{t42},
		},
		{
			name: "delete names the user", token: delegate,
			args:  []string{"delete", t42, "--on-behalf-of", manager},
			paths: []string{t42}, want: change{delegateActor, realmhttp.DeleteOperation, manager},
		},
		{
			name: "a recursive delete names the user on every chamber", token: delegate,
			args:  []string{"delete", "--recursive", "prod/tenants/t-1/", "--on-behalf-of", manager},
			paths: []string{"/prod/tenants/t-1/", "/prod/tenants/t-1/loc-1/"},
			want:  change{delegateActor, realmhttp.DeleteOperation, manager},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := map[string]int{}
			for _, p := range tt.paths {
				before[p] = len(history(t, srv.URL, adminKey, p))
			}
			err := runClient(t, srv.URL, tt.token, tt.args...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one saying %q", err, tt.wantErr)
				}
				for _, p := range tt.paths {
					if n := len(history(t, srv.URL, adminKey, p)); n != before[p] {
						t.Errorf("history of %s has %d revisions, was %d", p, n, before[p])
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range tt.paths {
				revs := history(t, srv.URL, adminKey, p)
				if len(revs) != before[p]+1 {
					t.Fatalf("history of %s has %d revisions, want %d", p, len(revs), before[p]+1)
				}
				got := change{revs[0].Actor, revs[0].Operation, revs[0].OnBehalfOf}
				if got != tt.want {
					t.Errorf("newest revision of %s = %+v, want %+v", p, got, tt.want)
				}
			}
		})
	}
}
