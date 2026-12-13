package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
)

// onBehalfOf returns the headers naming user as the one a change is
// made for.
func onBehalfOf(user string) http.Header {
	return http.Header{api.OnBehalfOfHeader: {user}}
}

// revisions returns the history of the chamber at path, newest first, read
// with the admin key.
func revisions(t *testing.T, srv *authTestServer, path string) []Revision {
	t.Helper()
	return history(t, nil, srv.URL+"/v1/history"+path, testAdminKey)
}

// TestDelegateWrites covers X-Realm-On-Behalf-Of on chamber writes with
// auth on: a delegate key names the user it acts for, history records both,
// and every other caller that names one is refused.
func TestDelegateWrites(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	editor := srv.signIn(t, "editor@example.com")
	delegate := srv.mintKey(t, admin, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`)
	writeToken := srv.mintKey(t, admin, `{"name":"ci","access":"write","path":"/prod/"}`).Token
	readToken := srv.mintKey(t, admin, `{"name":"sdk","access":"read","path":"/prod/"}`).Token
	delegateActor := "key:settings-api (" + delegate.Key.ID + ")"

	type caller struct {
		client *http.Client
		token  string
	}
	var (
		asDelegate = caller{token: delegate.Token}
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
		{"two names are refused", asDelegate, http.MethodPost, http.Header{api.OnBehalfOfHeader: {manager, "other@tenant.example"}}, "", http.StatusBadRequest, "", "only once"},
		{"a write outside the key's path is refused as before", asDelegate, http.MethodPost, onBehalfOf(manager), "/staging/", http.StatusForbidden, "", "not allowed to change"},
		{"a write key without the capability is refused", asWriteKey, http.MethodPost, onBehalfOf(manager), "", http.StatusForbidden, "", "this key may not name the user it acts for; create a delegate key"},
		{"... even with a blank name", asWriteKey, http.MethodPatch, onBehalfOf(""), "", http.StatusForbidden, "", "create a delegate key"},
		{"... or two names", asWriteKey, http.MethodPost, http.Header{api.OnBehalfOfHeader: {manager, manager}}, "", http.StatusForbidden, "", "create a delegate key"},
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
	admin := srv.signIn(t, "admin@example.com")
	token := srv.mintKey(t, admin, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`).Token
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
	writeToken := srv.mintKey(t, admin, `{"name":"ci","access":"write","path":"/prod/"}`).Token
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
// outside chamber writes: reads go through the handler writes do, and an
// evaluation is a POST.
func TestOnBehalfOfElsewhere(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	readToken := srv.mintKey(t, admin, `{"name":"sdk","access":"read","path":"/"}`).Token
	evalToken := srv.mintKey(t, admin, `{"name":"web","access":"evaluate","path":"/"}`).Token
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers/app/", chamberBody, testAdminKey); status != http.StatusCreated {
		t.Fatalf("create = %d", status)
	}

	tests := []struct {
		name, method, path, body, token string
	}{
		{"a read key reads a chamber", http.MethodGet, "/v1/chambers/app/", "", readToken},
		{"a read key lists chambers", http.MethodGet, "/v1/chambers/?list=true", "", readToken},
		{"an evaluate key evaluates", http.MethodPost, "/v1/evaluate/app/", `{"key":"u1"}`, evalToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, out := callWith(t, nil, tt.method, srv.URL+tt.path, tt.body, tt.token, onBehalfOf("manager@tenant.example")); status != http.StatusOK {
				t.Errorf("%s %s = %d %v, want 200", tt.method, tt.path, status, out.Errors)
			}
		})
	}
}

// TestDelegateKeysAPI covers the delegate field of /v1/keys.
func TestDelegateKeysAPI(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	created := srv.mintKey(t, admin, `{"name":"settings-api","access":"write","path":"/prod/","delegate":true}`)
	if !created.Key.Delegate {
		t.Errorf("created key = %+v, want a delegate key", created.Key)
	}
	if plain := srv.mintKey(t, admin, `{"name":"ci","access":"write","path":"/prod/","delegate":false}`); plain.Key.Delegate {
		t.Errorf("created key = %+v, want an ordinary key", plain.Key)
	}
	if status, out := call(t, admin, http.MethodPost, srv.URL+"/v1/keys", `{"name":"x","access":"read","delegate":true}`, ""); status != http.StatusBadRequest || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "only write keys may be delegate keys") {
		t.Errorf("a delegate read key = %d %v, want 400", status, out.Errors)
	}

	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/keys", "", testAdminKey)
	if status != http.StatusOK || strings.Count(string(out.Data), `"delegate":true`) != 1 || strings.Contains(string(out.Data), `"delegate":false`) {
		t.Errorf("key list = %d %s, want one key with \"delegate\":true", status, out.Data)
	}
	// a key can see that it is a delegate key
	status, out = call(t, nil, http.MethodGet, srv.URL+"/v1/auth/me", "", created.Token)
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
	named := map[string]string{ActorHeader: "settings-api", api.OnBehalfOfHeader: " manager@tenant.example "}
	if resp, out := do(t, http.MethodPost, url, chamberBody, named); resp.StatusCode != http.StatusCreated {
		t.Fatalf("named write = %d %v", resp.StatusCode, out.Errors)
	}
	if resp, out := do(t, http.MethodPost, url, chamberBody, map[string]string{api.OnBehalfOfHeader: "\t"}); resp.StatusCode != http.StatusBadRequest {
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
