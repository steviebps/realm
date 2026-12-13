package http

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
)

// testSigningKeyPEM returns a new signing key, as auth.signingKey takes it.
func testSigningKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// TestAccessLogAPI checks /v1/access: admins read the access log, newest
// first and without keys' hashes, and repair it once an entry fails its
// checks, which until then refuses access changes.
func TestAccessLogAPI(t *testing.T) {
	ctx := context.Background()
	signing := testSigningKeyPEM(t)
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(ctx, HandlerConfig{Chambers: storage.NewChambers(stg, true), Auth: &auth.Config{AdminKey: testAdminKey, SigningKey: signing}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	page := func(t *testing.T, query string) auth.AccessLogPage {
		t.Helper()
		status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/access"+query, "", testAdminKey)
		var p auth.AccessLogPage
		if status != http.StatusOK || json.Unmarshal(out.Data, &p) != nil {
			t.Fatalf("GET /v1/access%s = %d %s %v", query, status, out.Data, out.Errors)
		}
		if strings.Count(string(out.Data), `"hash"`) != 1 {
			t.Errorf("the page shows a key's hash: %s", out.Data)
		}
		return p
	}

	status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/keys", `{"name":"ci","access":"write"}`, testAdminKey)
	var created createdKey
	if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
		t.Fatalf("create key = %d %s", status, out.Data)
	}
	p := page(t, "")
	if len(p.Entries) != 2 || p.Entries[0].Kind != auth.EntryKeyCreated || p.Entries[0].Actor != "key:admin" ||
		p.Entries[1].Kind != auth.EntryConfigLoaded || !p.Signed || p.Newest.Seq != 2 || p.Problem != nil {
		t.Fatalf("page = %+v", p)
	}
	if p := page(t, "?limit=1"); len(p.Entries) != 1 || p.Entries[0].Seq != 2 {
		t.Errorf("?limit=1 = %+v", p.Entries)
	}
	if p := page(t, "?before=2"); len(p.Entries) != 1 || p.Entries[0].Seq != 1 {
		t.Errorf("?before=2 = %+v", p.Entries)
	}
	// a limit past the most a page holds is the most, however large
	for _, limit := range []string{"201", "9223372036854775807"} {
		if p := page(t, "?limit="+limit); len(p.Entries) != 2 {
			t.Errorf("?limit=%s = %+v", limit, p.Entries)
		}
	}

	for _, tt := range []struct {
		name, method, path, token string
		want                      int
	}{
		{"a bad limit", http.MethodGet, "/v1/access?limit=some", testAdminKey, http.StatusBadRequest},
		{"a negative limit", http.MethodGet, "/v1/access?limit=-1", testAdminKey, http.StatusBadRequest},
		{"a bad before", http.MethodGet, "/v1/access?before=-1", testAdminKey, http.StatusBadRequest},
		{"no credentials", http.MethodGet, "/v1/access", "", http.StatusUnauthorized},
		{"a key", http.MethodGet, "/v1/access", created.Token, http.StatusForbidden},
		{"a key repairing", http.MethodPost, "/v1/access/repair", created.Token, http.StatusForbidden},
		{"another method", http.MethodPut, "/v1/access", testAdminKey, http.StatusMethodNotAllowed},
		{"another path", http.MethodGet, "/v1/access/other", testAdminKey, http.StatusNotFound},
		{"a good log has nothing to repair", http.MethodPost, "/v1/access/repair", testAdminKey, http.StatusConflict},
	} {
		if status, out := call(t, nil, tt.method, srv.URL+tt.path, "", tt.token); status != tt.want {
			t.Errorf("%s: %s %s = %d %v, want %d", tt.name, tt.method, tt.path, status, out.Errors, tt.want)
		}
	}

	// Someone who can write the storage adds an unsigned entry.
	prev, err := stg.Get(ctx, "/_realm/access/2/")
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(prev.Value, &rec); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rec.Body)
	body := fmt.Sprintf(`{"seq":3,"time":"2026-01-02T03:04:05Z","actor":"attacker","kind":"keyCreated","prev":%q,"key":{"id":"feedfacefeedface","name":"planted","access":"write","path":"/","createdAt":"2026-01-02T03:04:05Z","createdBy":"attacker"}}`, hex.EncodeToString(sum[:]))
	bodySum := sha256.Sum256([]byte(body))
	for k, v := range map[string]string{
		"/_realm/access/3/": `{"body":` + body + `}`,
		"/_realm/access/":   fmt.Sprintf(`{"seq":3,"hash":%q}`, hex.EncodeToString(bodySum[:])),
	} {
		if err := stg.Put(ctx, storage.StorageEntry{Key: k, Value: []byte(v)}); err != nil {
			t.Fatal(err)
		}
	}

	p = page(t, "")
	if p.Problem == nil || p.Problem.Reason != "signature" || p.Problem.Seq != 3 || !p.Entries[0].Ignored || p.Entries[1].Ignored {
		t.Errorf("page after an unsigned entry = %+v (problem %+v)", p.Entries, p.Problem)
	}
	// admins are told, in /v1/auth/me, for the UI's banner; nobody else is
	if problem := meProblem(t, srv.URL, testAdminKey); problem == nil || problem.Reason != "signature" || problem.Seq != 3 {
		t.Errorf("an admin's accessLogProblem = %+v, want the unsigned entry 3", problem)
	}
	if problem := meProblem(t, srv.URL, created.Token); problem != nil {
		t.Errorf("a key's accessLogProblem = %+v, want none", problem)
	}
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/keys", `{"name":"x","access":"read"}`},
		{http.MethodDelete, "/v1/keys/" + created.Key.ID, ""},
	} {
		if status, out := call(t, nil, tt.method, srv.URL+tt.path, tt.body, testAdminKey); status != http.StatusConflict || !strings.Contains(fmt.Sprint(out.Errors), "repair") {
			t.Errorf("%s %s while the log fails its checks = %d %v, want 409 asking for a repair", tt.method, tt.path, status, out.Errors)
		}
	}

	status, out = call(t, nil, http.MethodPost, srv.URL+"/v1/access/repair", "", testAdminKey)
	var repair auth.LoggedEntry
	if status != http.StatusOK || json.Unmarshal(out.Data, &repair) != nil || repair.Reason != auth.CheckpointRepaired ||
		len(repair.Discarded) != 1 || repair.Discarded[0] != 3 || repair.Actor != "key:admin" || strings.Contains(string(out.Data), `"hash"`) {
		t.Fatalf("repair = %d %s %v", status, out.Data, out.Errors)
	}
	if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/keys", `{"name":"after","access":"read"}`, testAdminKey); status != http.StatusCreated {
		t.Errorf("create key after the repair = %d %v", status, out.Errors)
	}
	if problem := meProblem(t, srv.URL, testAdminKey); problem != nil {
		t.Errorf("an admin's accessLogProblem after the repair = %+v, want none", problem)
	}
}

// meProblem returns accessLogProblem from /v1/auth/me, as token sees it.
func meProblem(t *testing.T, base, token string) *auth.LogProblem {
	t.Helper()
	status, out := call(t, nil, http.MethodGet, base+"/v1/auth/me", "", token)
	var me struct {
		AccessLogProblem *auth.LogProblem `json:"accessLogProblem"`
	}
	if status != http.StatusOK || json.Unmarshal(out.Data, &me) != nil {
		t.Fatalf("/v1/auth/me = %d %s", status, out.Data)
	}
	return me.AccessLogProblem
}
