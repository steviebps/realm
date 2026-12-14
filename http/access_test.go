package http

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
)

// TestAccessLogAPI checks /v1/access: admins read the access log, newest
// first and without keys' hashes, and repair it once an entry fails its
// checks, which until then refuses access changes.
func TestAccessLogAPI(t *testing.T) {
	ctx := context.Background()
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(ctx, HandlerConfig{Chambers: storage.NewChambers(stg, true), Auth: adminKeyAuth(t)})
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
	if len(p.Entries) != 2 || p.Entries[0].Kind != auth.EntryKeyCreated || p.Entries[0].Actor != testAdminActor ||
		p.Entries[1].Kind != auth.EntryConfigLoaded || p.SigningKey != authtest.SecretSigningKey || p.Newest.Seq != 2 || p.Problem != nil {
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
		{"a good log has nothing to confirm", http.MethodPost, "/v1/access/checkpoint", testAdminKey, http.StatusConflict},
		{"a key confirming", http.MethodPost, "/v1/access/checkpoint", created.Token, http.StatusForbidden},
		{"reading the checkpoint", http.MethodGet, "/v1/access/checkpoint", testAdminKey, http.StatusMethodNotAllowed},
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
		len(repair.Discarded) != 1 || repair.Discarded[0] != 3 || repair.Actor != testAdminActor || strings.Contains(string(out.Data), `"hash"`) {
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

// TestAccessCheckpointAPI rotates the server secret across two servers
// sharing storage: the page lists what the old key signed as unconfirmed,
// until an admin confirms it with POST /v1/access/checkpoint.
func TestAccessCheckpointAPI(t *testing.T) {
	ctx := context.Background()
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	server := func(secret string, fallbacks ...string) string {
		t.Helper()
		cfg := adminKeyAuth(t)
		cfg.Secret = authtest.Ref(t, secret)
		for _, f := range fallbacks {
			cfg.FallbackSecrets = append(cfg.FallbackSecrets, authtest.Ref(t, f))
		}
		handler, err := NewHandler(ctx, HandlerConfig{Chambers: storage.NewChambers(stg, true), Auth: cfg})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	page := func(t *testing.T, base string) (auth.AccessLogPage, string) {
		t.Helper()
		status, out := call(t, nil, http.MethodGet, base+"/v1/access", "", testAdminKey)
		var p auth.AccessLogPage
		if status != http.StatusOK || json.Unmarshal(out.Data, &p) != nil {
			t.Fatalf("GET /v1/access = %d %s", status, out.Data)
		}
		return p, string(out.Data)
	}

	oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
	server(oldSecret)
	rotated := server(newSecret, oldSecret)
	p, raw := page(t, rotated)
	if !p.AwaitingConfirmation || !strings.Contains(raw, `"awaitingConfirmation":true`) {
		t.Fatalf("page = %s, want entries awaiting confirmation", raw)
	}
	if first := p.Entries[len(p.Entries)-1]; !first.Unconfirmed || first.SignedBy == p.SigningKey || !strings.Contains(raw, `"unconfirmed":true`) {
		t.Errorf("first entry = %+v, want it unconfirmed, signed by the old key", first)
	}

	status, out := call(t, nil, http.MethodPost, rotated+"/v1/access/checkpoint", "", testAdminKey)
	var cp auth.LoggedEntry
	if status != http.StatusOK || json.Unmarshal(out.Data, &cp) != nil || cp.Kind != auth.EntryCheckpoint ||
		cp.Reason != auth.CheckpointRotated || cp.Actor != testAdminActor || cp.SignedBy != p.SigningKey {
		t.Fatalf("POST /v1/access/checkpoint = %d %s %v", status, out.Data, out.Errors)
	}
	if status, out := call(t, nil, http.MethodPost, rotated+"/v1/access/checkpoint", "", testAdminKey); status != http.StatusConflict {
		t.Errorf("confirming again = %d %v, want 409", status, out.Errors)
	}
	if p, raw := page(t, server(newSecret)); p.AwaitingConfirmation || p.Problem != nil || strings.Contains(raw, "unconfirmed") {
		t.Errorf("page once the old secret is gone = %s", raw)
	}
}
