package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/steviebps/realm/auth"
)

// TestGrantsAPI checks /v1/grants: administrators, signed in or with the
// admin key, store grants, which sign users in, and remove them; everyone
// lists the config's grants after the stored ones.
func TestGrantsAPI(t *testing.T) {
	signing := testSigningKeyPEM(t)
	srv := newAuthTestServerWith(t, auth.AccessConfig{
		Admins:  auth.Grants{{Emails: []string{"admin@example.com"}}},
		Viewers: auth.Grants{{Domains: []string{"example.com"}}},
	}, func(c *auth.Config) { c.SigningKey = signing })
	admin := srv.signIn(t, "admin@example.com")
	key := srv.mintKey(t, admin, `{"name":"ci","access":"write"}`)

	add := func(t *testing.T, client *http.Client, token, body string) auth.StoredGrant {
		t.Helper()
		status, out := call(t, client, http.MethodPost, srv.URL+"/v1/grants", body, token)
		var g auth.StoredGrant
		if status != http.StatusCreated || json.Unmarshal(out.Data, &g) != nil {
			t.Fatalf("POST /v1/grants %s = %d %s %v", body, status, out.Data, out.Errors)
		}
		return g
	}
	dev := add(t, admin, "", `{"role":"editor","emails":["dev@other.io"],"paths":["prod"]}`)
	if dev.ID == "" || dev.Role != "editor" || !slices.Equal(dev.Paths, []string{"/prod/"}) || dev.CreatedBy != "admin@example.com" {
		t.Errorf("stored grant = %+v", dev)
	}
	partner := add(t, nil, testAdminKey, `{"role":"viewer","domains":["partner.io"]}`)
	if partner.CreatedBy != "key:admin" || partner.Paths != nil {
		t.Errorf("stored grant = %+v", partner)
	}

	// the grant signs dev@other.io in, as an editor of /prod/ alone
	devBrowser := srv.signIn(t, "dev@other.io")
	if status, out := call(t, devBrowser, http.MethodPost, srv.URL+"/v1/chambers/prod/", chamberBody, ""); status != http.StatusCreated {
		t.Errorf("dev writing /prod/ = %d %v", status, out.Errors)
	}
	if status, _ := call(t, devBrowser, http.MethodPost, srv.URL+"/v1/chambers/app/", chamberBody, ""); status != http.StatusForbidden {
		t.Errorf("dev writing /app/ = %d, want 403", status)
	}

	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/grants", "", testAdminKey)
	var list []auth.ListedGrant
	if status != http.StatusOK || json.Unmarshal(out.Data, &list) != nil {
		t.Fatalf("GET /v1/grants = %d %s", status, out.Data)
	}
	var got []string
	for _, g := range list {
		got = append(got, g.Source+" "+g.Role+" "+g.ID)
	}
	if want := []string{"stored editor " + dev.ID, "stored viewer " + partner.ID, "config admin ", "config viewer "}; !slices.Equal(got, want) {
		t.Errorf("GET /v1/grants = %q, want %q", got, want)
	}

	if status, out := call(t, admin, http.MethodDelete, srv.URL+"/v1/grants/"+dev.ID, "", ""); status != http.StatusNoContent {
		t.Errorf("DELETE = %d %v", status, out.Errors)
	}

	viewer := srv.signIn(t, "viewer@example.com")
	for _, tt := range []struct {
		name, method, path, body string
		client                   *http.Client
		token                    string
		want                     int
	}{
		{"a removed grant", http.MethodDelete, "/v1/grants/" + dev.ID, "", admin, "", http.StatusNotFound},
		{"the admin role", http.MethodPost, "/v1/grants", `{"role":"admin","emails":["x@other.io"]}`, admin, "", http.StatusBadRequest},
		{"a field a grant does not have", http.MethodPost, "/v1/grants", `{"role":"viewer","emails":["x@other.io"],"pathz":["/prod/"]}`, admin, "", http.StatusBadRequest},
		{"no body", http.MethodPost, "/v1/grants", "", admin, "", http.StatusBadRequest},
		{"no credentials", http.MethodGet, "/v1/grants", "", nil, "", http.StatusUnauthorized},
		{"a key", http.MethodGet, "/v1/grants", "", nil, key.Token, http.StatusForbidden},
		{"a key adding", http.MethodPost, "/v1/grants", `{"role":"viewer","emails":["x@other.io"]}`, nil, key.Token, http.StatusForbidden},
		{"a viewer", http.MethodGet, "/v1/grants", "", viewer, "", http.StatusForbidden},
		{"a viewer removing", http.MethodDelete, "/v1/grants/" + partner.ID, "", viewer, "", http.StatusForbidden},
		{"another method", http.MethodPut, "/v1/grants", "", admin, "", http.StatusMethodNotAllowed},
		{"a grant's own path", http.MethodGet, "/v1/grants/" + partner.ID, "", admin, "", http.StatusMethodNotAllowed},
		{"removing without an ID", http.MethodDelete, "/v1/grants", "", admin, "", http.StatusMethodNotAllowed},
	} {
		if status, out := call(t, tt.client, tt.method, srv.URL+tt.path, tt.body, tt.token); status != tt.want {
			t.Errorf("%s: %s %s = %d %v, want %d", tt.name, tt.method, tt.path, status, out.Errors, tt.want)
		}
	}
}

// TestGrantsAPIUnsigned: a server without a signing key stores no grants,
// and lists the config's.
func TestGrantsAPIUnsigned(t *testing.T) {
	srv := newAuthTestServer(t)
	if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/grants", `{"role":"viewer","emails":["x@other.io"]}`, testAdminKey); status != http.StatusConflict {
		t.Errorf("POST = %d %v, want 409", status, out.Errors)
	}
	if status, out := call(t, nil, http.MethodDelete, srv.URL+"/v1/grants/0123456789abcdef", "", testAdminKey); status != http.StatusConflict {
		t.Errorf("DELETE = %d %v, want 409", status, out.Errors)
	}
	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/grants", "", testAdminKey)
	var list []auth.ListedGrant
	if status != http.StatusOK || json.Unmarshal(out.Data, &list) != nil || len(list) != 3 || list[0].Source != auth.GrantFromConfig {
		t.Errorf("GET = %d %s, want the config's three grants", status, out.Data)
	}
}
