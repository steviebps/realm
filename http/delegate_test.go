package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/steviebps/realm/auth"
)

// onBehalfOf returns the headers naming identity as the user a change is
// made for.
func onBehalfOf(identity string) http.Header {
	return http.Header{OnBehalfOfHeader: {identity}}
}

// revisions returns the history of the chamber at path, newest first, read
// with the admin key.
func revisions(t *testing.T, srv *authTestServer, path string) []Revision {
	t.Helper()
	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/history"+path, "", testAdminKey)
	var revs []Revision
	if status != http.StatusOK || json.Unmarshal(out.Data, &revs) != nil {
		t.Fatalf("history of %s: %d %s %v", path, status, out.Data, out.Errors)
	}
	return revs
}

// createKey creates a key with the admin key, returning it and its token.
func createKey(t *testing.T, srv *authTestServer, body string) (auth.Key, string) {
	t.Helper()
	status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/keys", body, testAdminKey)
	var created createdKey
	if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
		t.Fatalf("create key %s: %d %s %v", body, status, out.Data, out.Errors)
	}
	return created.Key, created.Token
}

// TestDelegateWrites covers X-Realm-On-Behalf-Of on chamber writes with
// auth on: a delegate key names the user it acts for, history records both,
// and every other caller that names one is refused.
func TestDelegateWrites(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	editor := srv.signIn(t, "editor@example.com")
	delegateKey, delegateToken := createKey(t, srv, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`)
	_, writeToken := createKey(t, srv, `{"name":"ci","access":"write","path":"/prod/"}`)
	_, readToken := createKey(t, srv, `{"name":"sdk","access":"read","path":"/prod/"}`)
	delegateActor := "key:settings-api (" + delegateKey.ID + ")"

	type caller struct {
		client *http.Client
		token  string
	}
	var (
		asDelegate = caller{token: delegateToken}
		asWriteKey = caller{token: writeToken}
		asReadKey  = caller{token: readToken}
		asAdminKey = caller{token: testAdminKey}
		asAdmin    = caller{client: admin}
		asEditor   = caller{client: editor}
	)
	const manager = "manager@tenant.example"
	tests := []struct {
		name   string
		as     caller
		method string
		// headers are sent with the write, which is of /prod/<n>/ unless
		// scope is set; PATCH and DELETE find a chamber there
		headers http.Header
		scope   string
		want    int
		// what history records, when the write succeeds
		onBehalfOf string
		// part of the error, when it is refused
		refusal string
	}{
		{"a delegate key's PUT names the user", asDelegate, http.MethodPost, onBehalfOf(manager), "", http.StatusCreated, manager, ""},
		{"a delegate key's PATCH names the user", asDelegate, http.MethodPatch, onBehalfOf(manager), "", http.StatusNoContent, manager, ""},
		{"a delegate key's DELETE names the user", asDelegate, http.MethodDelete, onBehalfOf(manager), "", http.StatusNoContent, manager, ""},
		{"the name is trimmed", asDelegate, http.MethodPost, onBehalfOf("  user-42 "), "", http.StatusCreated, "user-42", ""},
		{"a delegate key's write without the header records the key alone", asDelegate, http.MethodPost, nil, "", http.StatusCreated, "", ""},
		{"a blank name is refused", asDelegate, http.MethodPost, onBehalfOf("  "), "", http.StatusBadRequest, "", "must not be blank"},
		{"a name that is too long is refused", asDelegate, http.MethodPatch, onBehalfOf(strings.Repeat("a", 257)), "", http.StatusBadRequest, "", "at most 256 characters"},
		{"a name that is not UTF-8 is refused", asDelegate, http.MethodDelete, onBehalfOf("user\xff"), "", http.StatusBadRequest, "", "must be UTF-8"},
		{"two names are refused", asDelegate, http.MethodPost, http.Header{OnBehalfOfHeader: {manager, "other@tenant.example"}}, "", http.StatusBadRequest, "", "only once"},
		{"a write outside the key's path is refused as before", asDelegate, http.MethodPost, onBehalfOf(manager), "/staging/", http.StatusForbidden, "", "not allowed to change"},
		{"a write key without the capability is refused", asWriteKey, http.MethodPost, onBehalfOf(manager), "", http.StatusForbidden, "", "this key may not name the user it acts for; create a delegate key"},
		{"... even with a blank name", asWriteKey, http.MethodPatch, onBehalfOf(""), "", http.StatusForbidden, "", "create a delegate key"},
		{"... or two names", asWriteKey, http.MethodPost, http.Header{OnBehalfOfHeader: {manager, manager}}, "", http.StatusForbidden, "", "create a delegate key"},
		{"a read key may not write, whatever the header says", asReadKey, http.MethodPost, onBehalfOf(manager), "", http.StatusForbidden, "", "not allowed to change"},
		{"the admin key is refused", asAdminKey, http.MethodDelete, onBehalfOf(manager), "", http.StatusForbidden, "", "only delegate keys may name the user they act for"},
		{"a signed-in admin is refused", asAdmin, http.MethodPost, onBehalfOf(manager), "", http.StatusForbidden, "", "only delegate keys"},
		{"a signed-in editor is refused", asEditor, http.MethodPatch, onBehalfOf(manager), "", http.StatusForbidden, "", "only delegate keys"},
		{"a signed-in editor's write without the header is unchanged", asEditor, http.MethodPost, nil, "", http.StatusCreated, "", ""},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.scope
			if path == "" {
				path = fmt.Sprintf("/prod/c%d/", i)
			}
			before := 0
			if tt.method != http.MethodPost {
				if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers"+path, chamberBody, testAdminKey); status != http.StatusCreated {
					t.Fatalf("create %s: %d %v", path, status, out.Errors)
				}
				before = 1
			}
			body := ""
			if tt.method != http.MethodDelete {
				body = chamberBody
			}

			status, out := callWith(t, tt.as.client, tt.method, srv.URL+"/v1/chambers"+path, body, tt.as.token, tt.headers)
			if status != tt.want {
				t.Fatalf("%s %s = %d %v, want %d", tt.method, path, status, out.Errors, tt.want)
			}
			if tt.refusal != "" {
				if len(out.Errors) != 1 || !strings.Contains(out.Errors[0], tt.refusal) {
					t.Errorf("errors = %q, want one saying %q", out.Errors, tt.refusal)
				}
				// nothing was written
				if revs := revisions(t, srv, path); len(revs) != before {
					t.Errorf("refused write recorded a revision: %+v", revs)
				}
				return
			}

			revs := revisions(t, srv, path)
			if len(revs) != before+1 {
				t.Fatalf("history = %+v, want %d revisions", revs, before+1)
			}
			wantActor := delegateActor
			if tt.as == asEditor {
				wantActor = "editor@example.com"
			}
			if got := revs[0]; got.Actor != wantActor || got.OnBehalfOf != tt.onBehalfOf {
				t.Errorf("latest revision = actor %q for %q, want actor %q for %q", got.Actor, got.OnBehalfOf, wantActor, tt.onBehalfOf)
			}
			// the revision itself records the user too
			status, out = call(t, nil, http.MethodGet, fmt.Sprintf("%s/v1/history%s?revision=%d", srv.URL, path, revs[0].Revision), "", readToken)
			var one Revision
			if status != http.StatusOK || json.Unmarshal(out.Data, &one) != nil || one.OnBehalfOf != tt.onBehalfOf {
				t.Errorf("revision %d = %d %s, want it for %q", revs[0].Revision, status, out.Data, tt.onBehalfOf)
			}
			// a revision that names nobody leaves the field out
			if tt.onBehalfOf == "" && strings.Contains(string(out.Data), "onBehalfOf") {
				t.Errorf("revision naming nobody = %s, want no onBehalfOf", out.Data)
			}
		})
	}
}

// TestDelegateRecursiveDelete records the user a delegate key names in the
// history of every chamber a recursive delete removes.
func TestDelegateRecursiveDelete(t *testing.T) {
	srv := newAuthTestServer(t)
	_, token := createKey(t, srv, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`)
	for _, p := range []string{"/prod/tree/", "/prod/tree/a/", "/prod/tree/a/b/"} {
		if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers"+p, chamberBody, token); status != http.StatusCreated {
			t.Fatalf("create %s: %d %v", p, status, out.Errors)
		}
	}
	status, out := callWith(t, nil, http.MethodDelete, srv.URL+"/v1/chambers/prod/tree/?recursive=true", "", token, onBehalfOf("manager@tenant.example"))
	if status != http.StatusOK {
		t.Fatalf("recursive delete = %d %v", status, out.Errors)
	}
	for _, p := range []string{"/prod/tree/", "/prod/tree/a/", "/prod/tree/a/b/"} {
		revs := revisions(t, srv, p)
		if len(revs) != 2 || revs[0].Operation != DeleteOperation || revs[0].OnBehalfOf != "manager@tenant.example" {
			t.Errorf("history of %s = %+v, want a delete for manager@tenant.example", p, revs)
		}
	}

	// a caller without the capability deletes nothing
	_, writeToken := createKey(t, srv, `{"name":"ci","access":"write","path":"/prod/"}`)
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers/prod/kept/a/", chamberBody, writeToken); status != http.StatusCreated {
		t.Fatalf("create = %d", status)
	}
	status, _ = callWith(t, nil, http.MethodDelete, srv.URL+"/v1/chambers/prod/kept/?recursive=true", "", writeToken, onBehalfOf("manager@tenant.example"))
	if status != http.StatusForbidden {
		t.Errorf("recursive delete by a write key naming a user = %d, want 403", status)
	}
	if status, _ := call(t, nil, http.MethodGet, srv.URL+"/v1/chambers/prod/kept/a/", "", writeToken); status != http.StatusOK {
		t.Errorf("chamber after a refused delete = %d, want 200", status)
	}
}

// TestOnBehalfOfElsewhere holds that X-Realm-On-Behalf-Of has no effect
// outside chamber writes, for any caller.
func TestOnBehalfOfElsewhere(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	_, readToken := createKey(t, srv, `{"name":"sdk","access":"read","path":"/"}`)
	_, evalToken := createKey(t, srv, `{"name":"web","access":"evaluate","path":"/"}`)
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers/app/", chamberBody, testAdminKey); status != http.StatusCreated {
		t.Fatalf("create = %d", status)
	}

	named := onBehalfOf("manager@tenant.example")
	tests := []struct {
		name, method, path, body, token string
		client                          *http.Client
		want                            int
	}{
		{"a read key reads a chamber", http.MethodGet, "/v1/chambers/app/", "", readToken, nil, http.StatusOK},
		{"a read key lists chambers", http.MethodGet, "/v1/chambers/?list=true", "", readToken, nil, http.StatusOK},
		{"a read key reads history", http.MethodGet, "/v1/history/app/", "", readToken, nil, http.StatusOK},
		{"a read key reads the catalog", http.MethodGet, "/v1/catalog", "", readToken, nil, http.StatusOK},
		{"an evaluate key evaluates", http.MethodPost, "/v1/evaluate/app/", `{"key":"u1"}`, evalToken, nil, http.StatusOK},
		{"the admin key lists keys", http.MethodGet, "/v1/keys", "", testAdminKey, nil, http.StatusOK},
		{"the admin key creates a key", http.MethodPost, "/v1/keys", `{"name":"x","access":"read"}`, testAdminKey, nil, http.StatusCreated},
		{"a signed-in admin changes the catalog", http.MethodPatch, "/v1/catalog/region", `{"values":{"eu":"Europe"}}`, "", admin, http.StatusOK},
		{"a signed-in admin reads who they are", http.MethodGet, "/v1/auth/me", "", "", admin, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, out := callWith(t, tt.client, tt.method, srv.URL+tt.path, tt.body, tt.token, named); status != tt.want {
				t.Errorf("%s %s = %d %v, want %d", tt.method, tt.path, status, out.Errors, tt.want)
			}
		})
	}
}

// TestDelegateKeysAPI covers the delegate field of /v1/keys.
func TestDelegateKeysAPI(t *testing.T) {
	srv := newAuthTestServer(t)
	key, token := createKey(t, srv, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`)
	if !key.Delegate {
		t.Errorf("created key = %+v, want a delegate key", key)
	}
	plain, _ := createKey(t, srv, `{"name":"ci","access":"write","path":"/prod/","delegate":false}`)
	if plain.Delegate {
		t.Errorf("created key = %+v, want an ordinary key", plain)
	}
	for _, access := range []string{"read", "evaluate"} {
		t.Run("a delegate "+access+" key is refused", func(t *testing.T) {
			status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/keys", `{"name":"x","access":"`+access+`","delegate":true}`, testAdminKey)
			if status != http.StatusBadRequest || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "only write keys may be delegate keys") {
				t.Errorf("%d %v, want 400", status, out.Errors)
			}
		})
	}

	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/keys", "", testAdminKey)
	if status != http.StatusOK || strings.Count(string(out.Data), `"delegate":true`) != 1 || strings.Contains(string(out.Data), `"delegate":false`) {
		t.Errorf("key list = %d %s, want one key with \"delegate\":true", status, out.Data)
	}
	// a key can see that it is a delegate key
	status, out = call(t, nil, http.MethodGet, srv.URL+"/v1/auth/me", "", token)
	if status != http.StatusOK || !strings.Contains(string(out.Data), `"delegate":true`) {
		t.Errorf("me = %d %s, want a delegate key", status, out.Data)
	}
}

// TestOnBehalfOfWithoutAuth records the user any caller names when auth is
// off, as it records the self-reported actor, so integrations can be built
// against a dev server.
func TestOnBehalfOfWithoutAuth(t *testing.T) {
	srv := newInheritableTestServer(t)
	url := srv.URL + "/v1/chambers/app/"
	named := map[string]string{ActorHeader: "settings-api", OnBehalfOfHeader: " manager@tenant.example "}
	if resp, out := do(t, http.MethodPost, url, chamberBody, named); resp.StatusCode != http.StatusCreated {
		t.Fatalf("named write = %d %v", resp.StatusCode, out.Errors)
	}
	if resp, out := do(t, http.MethodPost, url, chamberBody, map[string]string{OnBehalfOfHeader: "\t"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("blank name = %d %v, want 400", resp.StatusCode, out.Errors)
	}
	if resp, out := do(t, http.MethodPatch, url, chamberBody, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("write naming nobody = %d %v", resp.StatusCode, out.Errors)
	}

	resp, out := do(t, http.MethodGet, srv.URL+"/v1/history/app/", "", nil)
	var revs []Revision
	if resp.StatusCode != http.StatusOK || json.Unmarshal(out.Data, &revs) != nil || len(revs) != 2 {
		t.Fatalf("history = %d %s", resp.StatusCode, out.Data)
	}
	if revs[1].Actor != "settings-api" || revs[1].OnBehalfOf != "manager@tenant.example" {
		t.Errorf("named revision = %+v, want settings-api for manager@tenant.example", revs[1])
	}
	if revs[0].Actor != auth.Anonymous.ID || revs[0].OnBehalfOf != "" {
		t.Errorf("revision naming nobody = %+v", revs[0])
	}
	// history written before delegate keys existed, and revisions that
	// name nobody, read as they did
	if strings.Count(string(out.Data), "onBehalfOf") != 1 {
		t.Errorf("history = %s, want onBehalfOf on the named revision alone", out.Data)
	}
}
