package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/auth/authtest"
	realmhttp "github.com/steviebps/realm/http"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
)

// runGenerate runs `realm generate args...` and returns what it printed.
func runGenerate(t *testing.T, args ...string) []string {
	t.Helper()
	var stdout bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"generate"}, args...))
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("realm generate %s: %v", strings.Join(args, " "), err)
	}
	return strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
}

// TestGenerate checks that realm accepts the credentials `realm generate`
// prints, in the formats docs/design/auth.md gives them, new each time.
func TestGenerate(t *testing.T) {
	secret := runGenerate(t, "secret")
	key := runGenerate(t, "admin-key")
	if len(secret) != 1 || !regexp.MustCompile(`^realm_secret_[A-Za-z0-9]{64}$`).MatchString(secret[0]) {
		t.Fatalf("generate secret printed %q", secret)
	}
	if len(key) != 2 || !regexp.MustCompile(`^realm_admin_[A-Za-z0-9]{64}$`).MatchString(key[0]) {
		t.Fatalf("generate admin-key printed %q, want the key, then its hash", key)
	}
	sum := sha256.Sum256([]byte(key[0]))
	if want := "sha256:" + hex.EncodeToString(sum[:]); key[1] != want {
		t.Errorf("the admin key's hash = %q, want %q", key[1], want)
	}
	if again := runGenerate(t, "secret"); again[0] == secret[0] {
		t.Error("generate secret printed the same secret twice")
	}
	if again := runGenerate(t, "admin-key"); again[0] == key[0] {
		t.Error("generate admin-key printed the same key twice")
	}

	// a server takes them, and the admin key administers it
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := realmhttp.NewHandler(context.Background(), realmhttp.HandlerConfig{
		Chambers: storage.NewChambers(stg, false),
		Auth:     &auth.Config{Secret: authtest.Ref(t, secret[0]), AdminKeyHashes: []string{key[1]}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/keys", nil)
	req.Header.Set("Authorization", "Bearer "+key[0])
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /v1/keys with the admin key = %d, want 200", res.StatusCode)
	}
}

// TestGenerateWebhookSecret checks that a webhook takes the secret `realm
// generate webhook-secret` prints, new each time.
func TestGenerateWebhookSecret(t *testing.T) {
	secret := runGenerate(t, "webhook-secret")
	if len(secret) != 1 || !regexp.MustCompile(`^whsec_[A-Za-z0-9+/]{43}=$`).MatchString(secret[0]) {
		t.Fatalf("generate webhook-secret printed %q", secret)
	}
	if again := runGenerate(t, "webhook-secret"); again[0] == secret[0] {
		t.Error("generate webhook-secret printed the same secret twice")
	}
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SITE_WEBHOOK_SECRET", secret[0])
	if _, err := webhooks.New(storage.NewChambers(stg, false), []webhooks.Config{{Name: "site", URL: "https://www.example.com/", Paths: []string{"/"}, Secret: "${SITE_WEBHOOK_SECRET}"}}); err != nil {
		t.Error(err)
	}
}
