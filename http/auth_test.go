package http

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
)

// authTestServer runs a realm server with authentication against a fake
// OIDC issuer. Users are granted roles by email.
type authTestServer struct {
	*httptest.Server
	issuer *authtest.Issuer
}

func newAuthTestServer(t *testing.T) *authTestServer {
	t.Helper()
	return newAuthTestServerWith(t, auth.AccessConfig{
		Admins:  auth.Grants{{Emails: []string{"admin@example.com"}}},
		Editors: auth.Grants{{Emails: []string{"editor@example.com"}}},
		Viewers: auth.Grants{{Domains: []string{"example.com"}}},
	})
}

// testAdminKey is the admin key of the servers these tests run with auth,
// and testAdminActor how history names it.
const (
	testAdminKey   = authtest.AdminKey
	testAdminActor = "key:admin (" + authtest.AdminKeyID + ")"
)

// adminKeyAuth returns an auth config whose admin key is testAdminKey,
// without sign-in providers.
func adminKeyAuth(t *testing.T) *auth.Config {
	t.Helper()
	return &auth.Config{Secret: authtest.SecretRef(t), AdminKeyHashes: []string{authtest.AdminKeyHash}}
}

// newAuthTestServerWith runs a realm server with authentication whose users
// get the roles access grants, and whose admin key is testAdminKey; each of
// configure changes its auth config further.
func newAuthTestServerWith(t *testing.T, access auth.AccessConfig, configure ...func(*auth.Config)) *authTestServer {
	t.Helper()
	issuer := authtest.NewIssuer(t, "admin@example.com")
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)

	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	inh := storage.NewChambers(stg, true)
	cfg := &auth.Config{
		Secret:         authtest.SecretRef(t),
		AdminKeyHashes: []string{authtest.AdminKeyHash},
		ExternalURL:    srv.URL,
		Access:         access,
		Providers:      []auth.ProviderConfig{{Name: "test", Type: auth.ProviderOIDC, Issuer: issuer.URL, ClientID: authtest.ClientID, ClientSecret: authtest.Ref(t, authtest.ClientSecret)}},
	}
	for _, c := range configure {
		c(cfg)
	}
	handler, err = NewHandler(context.Background(), HandlerConfig{Chambers: inh, Auth: cfg})
	if err != nil {
		t.Fatal(err)
	}
	issuer.RegisterRedirect(srv.URL + auth.CallbackPath + "test")
	return &authTestServer{Server: srv, issuer: issuer}
}

// signIn returns a browser signed in as email.
func (s *authTestServer) signIn(t *testing.T, email string) *http.Client {
	t.Helper()
	s.issuer.SignInAs(email, true)
	browser := authtest.Browser(t)
	res, err := browser.Get(s.URL + "/v1/auth/login/test")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("sign-in as %s: %d", email, res.StatusCode)
	}
	return browser
}

// mintKey creates the key body describes as admin, a signed-in
// administrator.
func (s *authTestServer) mintKey(t *testing.T, admin *http.Client, body string) createdKey {
	t.Helper()
	status, out := call(t, admin, http.MethodPost, s.URL+"/v1/keys", body, "")
	var created createdKey
	if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
		t.Fatalf("create key %s: %d %s %v", body, status, out.Data, out.Errors)
	}
	return created
}

// call performs a request as client (nil for http.DefaultClient) with an
// optional bearer token.
func call(t *testing.T, client *http.Client, method, url, body, token string) (int, api.HTTPErrorAndDataResponse) {
	t.Helper()
	return callWith(t, client, method, url, body, token, nil)
}

// callWith is call, sending headers too.
func callWith(t *testing.T, client *http.Client, method, url, body, token string, headers http.Header) (int, api.HTTPErrorAndDataResponse) {
	t.Helper()
	if client == nil {
		client = http.DefaultClient
	}
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// clients cannot choose their recorded identity once authenticated
	req.Header.Set(ActorHeader, "impostor")
	for name, values := range headers {
		req.Header[name] = values
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out api.HTTPErrorAndDataResponse
	b, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(b, &out)
	// compact the data so tests can match on it
	var compact bytes.Buffer
	if json.Compact(&compact, out.Data) == nil {
		out.Data = compact.Bytes()
	}
	return res.StatusCode, out
}

// history returns the revisions url lists, newest first.
func history(t *testing.T, client *http.Client, url, token string) []Revision {
	t.Helper()
	status, out := call(t, client, http.MethodGet, url, "", token)
	var revs []Revision
	if status != http.StatusOK || json.Unmarshal(out.Data, &revs) != nil {
		t.Fatalf("history %s: %d %s", url, status, out.Data)
	}
	return revs
}

func lastActor(t *testing.T, client *http.Client, url, token string) string {
	t.Helper()
	revs := history(t, client, url, token)
	if len(revs) == 0 {
		t.Fatalf("history %s is empty", url)
	}
	return revs[0].Actor
}

const chamberBody = `{"rules":{"beta":{"type":"boolean","value":true}}}`

func TestAuthDisabledReportsOpen(t *testing.T) {
	srv := newInheritableTestServer(t)
	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/auth/me", "", "")
	if status != http.StatusOK || !strings.Contains(string(out.Data), `"authEnabled":false`) {
		t.Fatalf("me = %d %s", status, out.Data)
	}
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers/app/", chamberBody, ""); status != http.StatusCreated {
		t.Fatalf("anonymous write = %d", status)
	}
	for _, path := range []string{"/v1/keys", "/v1/grants"} {
		if status, _ := call(t, nil, http.MethodGet, srv.URL+path, "", ""); status != http.StatusNotFound {
			t.Errorf("GET %s without auth = %d, want 404", path, status)
		}
	}
}

func TestAuthRequired(t *testing.T) {
	srv := newAuthTestServer(t)
	for _, path := range []string{"/v1/chambers/", "/v1/chambers/app/?list=true", "/v1/history/", "/v1/catalog", "/v1/keys"} {
		if status, _ := call(t, nil, http.MethodGet, srv.URL+path, "", ""); status != http.StatusUnauthorized {
			t.Errorf("GET %s without credentials = %d, want 401", path, status)
		}
	}
	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/auth/me", "", "")
	if status != http.StatusOK || !strings.Contains(string(out.Data), `"authEnabled":true`) ||
		!strings.Contains(string(out.Data), `"user":null`) || !strings.Contains(string(out.Data), `"name":"test"`) {
		t.Fatalf("me = %d %s", status, out.Data)
	}
	// "/ui" must reach the router's redirect to "/ui/".
	for _, path := range []string{"/ui", "/ui/", "/healthz"} {
		if status, _ := call(t, nil, http.MethodGet, srv.URL+path, "", ""); status != http.StatusOK {
			t.Errorf("GET %s without credentials = %d, want 200", path, status)
		}
	}
}

func TestRoles(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	editor := srv.signIn(t, "editor@example.com")
	viewer := srv.signIn(t, "viewer@example.com")
	chamber := srv.URL + "/v1/chambers/app/"

	for _, tt := range []struct {
		client *http.Client
		want   string
	}{
		{viewer, `"role":"viewer"},"canEdit":false,"isAdmin":false`},
		{editor, `"role":"editor"},"canEdit":true,"isAdmin":false`},
		{admin, `"role":"admin"},"canEdit":true,"isAdmin":true`},
	} {
		if _, out := call(t, tt.client, http.MethodGet, srv.URL+"/v1/auth/me", "", ""); !strings.Contains(string(out.Data), tt.want) {
			t.Errorf("me = %s, want it to contain %s", out.Data, tt.want)
		}
	}

	if status, _ := call(t, viewer, http.MethodPost, chamber, chamberBody, ""); status != http.StatusForbidden {
		t.Errorf("viewer write = %d, want 403", status)
	}
	if status, _ := call(t, editor, http.MethodPost, chamber, chamberBody, ""); status != http.StatusCreated {
		t.Errorf("editor write = %d, want 201", status)
	}
	if status, _ := call(t, viewer, http.MethodGet, chamber, "", ""); status != http.StatusOK {
		t.Errorf("viewer read = %d, want 200", status)
	}
	if got := lastActor(t, viewer, srv.URL+"/v1/history/app/", ""); got != "editor@example.com" {
		t.Errorf("history actor = %q, want the signed-in editor", got)
	}

	catalog := srv.URL + "/v1/catalog/region"
	if status, _ := call(t, editor, http.MethodPost, catalog, `{"values":{"eu":"Europe"}}`, ""); status != http.StatusForbidden {
		t.Errorf("editor catalog write = %d, want 403", status)
	}
	if status, _ := call(t, admin, http.MethodPost, catalog, `{"values":{"eu":"Europe"}}`, ""); status != http.StatusNoContent {
		t.Errorf("admin catalog write = %d, want 204", status)
	}
	if status, _ := call(t, viewer, http.MethodGet, catalog, "", ""); status != http.StatusOK {
		t.Errorf("viewer catalog read = %d, want 200", status)
	}

	if status, _ := call(t, editor, http.MethodGet, srv.URL+"/v1/keys", "", ""); status != http.StatusForbidden {
		t.Errorf("editor key list = %d, want 403", status)
	}
	if status, _ := call(t, admin, http.MethodGet, srv.URL+"/v1/keys", "", ""); status != http.StatusOK {
		t.Errorf("admin key list = %d, want 200", status)
	}
}

// TestPathRoles covers grants with paths: a user's role on a chamber is the
// highest role among the grants that match them and cover its path.
func TestPathRoles(t *testing.T) {
	srv := newAuthTestServerWith(t, auth.AccessConfig{
		Admins: auth.Grants{{Emails: []string{"admin@example.com"}}},
		Editors: auth.Grants{
			{Domains: []string{"example.com"}, Paths: []string{"/prod/tenants/"}},
			{Emails: []string{"compliance@partner.io"}, Paths: []string{"/prod/regions/"}},
		},
		Viewers: auth.Grants{{Domains: []string{"example.com"}}},
	})
	admin := srv.signIn(t, "admin@example.com")
	// support reads every chamber and edits the tenants' chambers
	support := srv.signIn(t, "support@example.com")
	// compliance may use only the chambers beneath /prod/regions/
	compliance := srv.signIn(t, "compliance@partner.io")
	for _, path := range []string{"/prod/", "/prod/tenants/acme/", "/prod/regions/eu/", "/staging/"} {
		if status, out := call(t, admin, http.MethodPost, srv.URL+"/v1/chambers"+path, chamberBody, ""); status != http.StatusCreated {
			t.Fatalf("create %s: %d %v", path, status, out.Errors)
		}
	}

	for _, tt := range []struct {
		client *http.Client
		want   string
	}{
		{support, `"role":"viewer","paths":[{"path":"/prod/tenants/","role":"editor"}]},"canEdit":false,"isAdmin":false`},
		{compliance, `"role":"none","paths":[{"path":"/prod/regions/","role":"editor"}]},"canEdit":false,"isAdmin":false`},
		{admin, `"role":"admin"},"canEdit":true,"isAdmin":true`},
	} {
		if _, out := call(t, tt.client, http.MethodGet, srv.URL+"/v1/auth/me", "", ""); !strings.Contains(string(out.Data), tt.want) {
			t.Errorf("me = %s, want it to contain %s", out.Data, tt.want)
		}
	}

	const evaluation = `{"key":"u1"}`
	tests := []struct {
		name               string
		client             *http.Client
		method, path, body string
		want               int
	}{
		{"editor path: write beneath it", support, http.MethodPost, "/v1/chambers/prod/tenants/beta/", chamberBody, http.StatusCreated},
		{"editor path: write at it", support, http.MethodPost, "/v1/chambers/prod/tenants", chamberBody, http.StatusCreated},
		{"editor path: delete beneath it", support, http.MethodDelete, "/v1/chambers/prod/tenants/beta/", "", http.StatusNoContent},
		{"editor path: write its parent", support, http.MethodPost, "/v1/chambers/prod/", chamberBody, http.StatusForbidden},
		{"editor path: prefix lookalike", support, http.MethodPost, "/v1/chambers/prod/tenants-old/", chamberBody, http.StatusForbidden},
		{"editor path: write elsewhere", support, http.MethodPost, "/v1/chambers/staging/", chamberBody, http.StatusForbidden},
		{"editor path: recursive delete above it", support, http.MethodDelete, "/v1/chambers/prod/?recursive=true", "", http.StatusForbidden},
		{"viewer everywhere: list the root", support, http.MethodGet, "/v1/chambers/?list=true", "", http.StatusOK},
		{"viewer everywhere: layers", support, http.MethodGet, "/v1/chambers/prod/tenants/acme/?inherit=layers", "", http.StatusOK},

		{"path only: read beneath it", compliance, http.MethodGet, "/v1/chambers/prod/regions/eu/", "", http.StatusOK},
		{"path only: read as stored", compliance, http.MethodGet, "/v1/chambers/prod/regions/eu/?inherit=false", "", http.StatusOK},
		{"path only: write beneath it", compliance, http.MethodPost, "/v1/chambers/prod/regions/eu/", chamberBody, http.StatusCreated},
		{"path only: list it", compliance, http.MethodGet, "/v1/chambers/prod/regions/?list=true", "", http.StatusOK},
		{"path only: history beneath it", compliance, http.MethodGet, "/v1/history/prod/regions/eu/", "", http.StatusOK},
		{"path only: subtree of it", compliance, http.MethodGet, "/v1/chambers/prod/regions/?subtree=true", "", http.StatusOK},
		{"path only: evaluate beneath it", compliance, http.MethodPost, "/v1/evaluate/prod/regions/eu/", evaluation, http.StatusOK},
		{"path only: read a parent", compliance, http.MethodGet, "/v1/chambers/prod/", "", http.StatusForbidden},
		{"path only: list the root", compliance, http.MethodGet, "/v1/chambers/?list=true", "", http.StatusForbidden},
		{"path only: history of a parent", compliance, http.MethodGet, "/v1/history/prod/", "", http.StatusForbidden},
		{"path only: subtree above it", compliance, http.MethodGet, "/v1/chambers/prod/?subtree=true", "", http.StatusForbidden},
		{"path only: evaluate elsewhere", compliance, http.MethodPost, "/v1/evaluate/staging/", evaluation, http.StatusForbidden},
		{"path only: write elsewhere", compliance, http.MethodPost, "/v1/chambers/prod/tenants/acme/", chamberBody, http.StatusForbidden},
		// a chamber's lineage is what it is built from, as for a key scoped
		// beneath the root
		{"path only: layers beneath it", compliance, http.MethodGet, "/v1/chambers/prod/regions/eu/?inherit=layers", "", http.StatusOK},
		{"path only: layers of a parent", compliance, http.MethodGet, "/v1/chambers/prod/?inherit=layers", "", http.StatusForbidden},
		// the catalog's labels can name every tenant
		{"path only: catalog", compliance, http.MethodGet, "/v1/catalog", "", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, out := call(t, tt.client, tt.method, srv.URL+tt.path, tt.body, ""); status != tt.want {
				t.Errorf("%d %v, want %d", status, out.Errors, tt.want)
			}
		})
	}

	// a recursive delete at the path removes every chamber beneath it
	status, out := call(t, support, http.MethodDelete, srv.URL+"/v1/chambers/prod/tenants/?recursive=true", "", "")
	if status != http.StatusOK || string(out.Data) != `{"deleted":["/prod/tenants/","/prod/tenants/acme/"]}` {
		t.Errorf("recursive delete = %d %s %v", status, out.Data, out.Errors)
	}
}

func TestAPIKeys(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")

	if status, _ := call(t, admin, http.MethodPost, srv.URL+"/v1/keys", `{"name":"x","access":"root"}`, ""); status != http.StatusBadRequest {
		t.Errorf("invalid key = %d, want 400", status)
	}
	read := srv.mintKey(t, admin, `{"name":"sdk","access":"read","path":"/prod/"}`)
	write := srv.mintKey(t, admin, `{"name":"ci","access":"write","path":"/prod/"}`)
	readKey, readToken := read.Key, read.Token
	writeKey, writeToken := write.Key, write.Token
	rootReadToken := srv.mintKey(t, admin, `{"name":"labels","access":"read","path":"/"}`).Token
	if readKey.CreatedBy != "admin@example.com" {
		t.Errorf("createdBy = %q", readKey.CreatedBy)
	}

	tests := []struct {
		name, method, path, token string
		want                      int
	}{
		{"write key creates in scope", http.MethodPost, "/v1/chambers/prod/app/", writeToken, http.StatusCreated},
		{"write key outside scope", http.MethodPost, "/v1/chambers/staging/", writeToken, http.StatusForbidden},
		{"read key reads in scope", http.MethodGet, "/v1/chambers/prod/app/", readToken, http.StatusOK},
		{"read key lists in scope", http.MethodGet, "/v1/chambers/prod/?list=true", readToken, http.StatusOK},
		{"read key reads history in scope", http.MethodGet, "/v1/history/prod/app/", readToken, http.StatusOK},
		{"read key cannot write", http.MethodPost, "/v1/chambers/prod/app/", readToken, http.StatusForbidden},
		{"read key outside scope", http.MethodGet, "/v1/chambers/", readToken, http.StatusForbidden},
		{"read key history outside scope", http.MethodGet, "/v1/history/", readToken, http.StatusForbidden},
		{"keys cannot manage keys", http.MethodGet, "/v1/keys", writeToken, http.StatusForbidden},
		{"keys without the catalog capability cannot change the catalog", http.MethodPost, "/v1/catalog/region", writeToken, http.StatusForbidden},
		{"scoped keys cannot read the catalog", http.MethodGet, "/v1/catalog", readToken, http.StatusForbidden},
		{"scoped write keys cannot read the catalog", http.MethodGet, "/v1/catalog/region", writeToken, http.StatusForbidden},
		{"root read key reads the catalog", http.MethodGet, "/v1/catalog", rootReadToken, http.StatusOK},
		{"root read key cannot change the catalog", http.MethodPost, "/v1/catalog/region", rootReadToken, http.StatusForbidden},
		{"unknown token", http.MethodGet, "/v1/chambers/prod/", "realm_0000_bogus", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := ""
			if tt.method == http.MethodPost {
				body = chamberBody
				if strings.Contains(tt.path, "catalog") {
					body = `{"values":{}}`
				}
			}
			if status, out := call(t, nil, tt.method, srv.URL+tt.path, body, tt.token); status != tt.want {
				t.Errorf("%d %v, want %d", status, out.Errors, tt.want)
			}
		})
	}

	if got, want := lastActor(t, nil, srv.URL+"/v1/history/prod/app/", readToken), "key:ci ("+writeKey.ID+")"; got != want {
		t.Errorf("history actor = %q, want %q", got, want)
	}

	if status, _ := call(t, admin, http.MethodDelete, srv.URL+"/v1/keys/"+readKey.ID, "", ""); status != http.StatusNoContent {
		t.Fatalf("revoke = %d", status)
	}
	if status, _ := call(t, nil, http.MethodGet, srv.URL+"/v1/chambers/prod/app/", "", readToken); status != http.StatusUnauthorized {
		t.Errorf("revoked key = %d, want 401", status)
	}
	if status, _ := call(t, admin, http.MethodDelete, srv.URL+"/v1/keys/"+readKey.ID, "", ""); status != http.StatusNotFound {
		t.Errorf("revoke twice = %d, want 404", status)
	}

	status, out := call(t, admin, http.MethodGet, srv.URL+"/v1/keys", "", "")
	if status != http.StatusOK || strings.Contains(string(out.Data), "hash") || strings.Count(string(out.Data), `"id"`) != 2 {
		t.Errorf("key list = %d %s", status, out.Data)
	}
}

// TestCatalogLabelingKeys checks the catalog capability: automation holding
// a key scoped beneath the root labels the values it creates, without
// reading the catalog, or replacing or removing a whole attribute, whose
// other labels it may not see.
func TestCatalogLabelingKeys(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	labeler := srv.mintKey(t, admin, `{"name":"onboarding","access":"write","path":"/prod/tenants/","catalog":true}`)
	writer := srv.mintKey(t, admin, `{"name":"ci","access":"write","path":"/prod/tenants/"}`)
	if !labeler.Key.Catalog || writer.Key.Catalog {
		t.Fatalf("keys created = %+v, %+v; want only the first with the catalog capability", labeler.Key, writer.Key)
	}
	if _, out := call(t, admin, http.MethodGet, srv.URL+"/v1/keys", "", ""); strings.Count(string(out.Data), `"catalog":true`) != 1 {
		t.Errorf("key list = %s, want one key with the catalog capability", out.Data)
	}

	catalog := srv.URL + "/v1/catalog/locationId"
	if status, _ := call(t, admin, http.MethodPost, catalog, `{"values":{"loc-1":"Downtown","loc-2":"Airport"}}`, ""); status != http.StatusNoContent {
		t.Fatalf("seed the catalog = %d", status)
	}

	// the labeler's answer names only the values it sent: the others'
	// labels may name tenants it may not see
	status, out := call(t, nil, http.MethodPatch, catalog, `{"values":{"loc-3":"Harbor","loc-2":null}}`, labeler.Token)
	if status != http.StatusOK || string(out.Data) != `{"values":{"loc-3":"Harbor"}}` {
		t.Errorf("labeler PATCH = %d %s %v, want 200 with only loc-3", status, out.Data, out.Errors)
	}
	// a new attribute too
	if status, out := call(t, nil, http.MethodPatch, srv.URL+"/v1/catalog/tenantId", `{"values":{"acme":"Acme"}}`, labeler.Token); status != http.StatusOK {
		t.Errorf("labeler PATCH of a new attribute = %d %v", status, out.Errors)
	}

	tests := []struct {
		name, method, url, body, token string
		want                           int
	}{
		{"labeler cannot read an attribute", http.MethodGet, catalog, "", labeler.Token, http.StatusForbidden},
		{"labeler cannot read the catalog", http.MethodGet, srv.URL + "/v1/catalog", "", labeler.Token, http.StatusForbidden},
		{"labeler cannot replace an attribute", http.MethodPost, catalog, `{"values":{}}`, labeler.Token, http.StatusForbidden},
		{"labeler cannot replace with PUT", http.MethodPut, catalog, `{"values":{}}`, labeler.Token, http.StatusForbidden},
		{"labeler cannot remove an attribute", http.MethodDelete, catalog, "", labeler.Token, http.StatusForbidden},
		{"labeler PATCHes only an attribute", http.MethodPatch, srv.URL + "/v1/catalog", `{"values":{}}`, labeler.Token, http.StatusMethodNotAllowed},
		{"a write key without the capability cannot label", http.MethodPatch, catalog, `{"values":{"loc-4":"Pier"}}`, writer.Token, http.StatusForbidden},
		{"the capability is not a write key's chamber scope", http.MethodPost, srv.URL + "/v1/chambers/prod/", chamberBody, labeler.Token, http.StatusForbidden},
		{"the labeler still writes its chambers", http.MethodPost, srv.URL + "/v1/chambers/prod/tenants/acme/", chamberBody, labeler.Token, http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, out := call(t, nil, tt.method, tt.url, tt.body, tt.token); status != tt.want {
				t.Errorf("%d %v, want %d", status, out.Errors, tt.want)
			}
		})
	}

	// what the labeler wrote landed, beside what it could not see
	if status, out := call(t, admin, http.MethodGet, catalog, "", ""); status != http.StatusOK || string(out.Data) != `{"values":{"loc-1":"Downtown","loc-3":"Harbor"}}` {
		t.Errorf("catalog after labeling = %d %s", status, out.Data)
	}
	// and the admin's answer to a PATCH is still the whole attribute
	if status, out := call(t, admin, http.MethodPatch, catalog, `{"values":{"loc-4":"Pier"}}`, ""); status != http.StatusOK || string(out.Data) != `{"values":{"loc-1":"Downtown","loc-3":"Harbor","loc-4":"Pier"}}` {
		t.Errorf("admin PATCH = %d %s", status, out.Data)
	}
}

// TestAdminKeyOnly runs a server whose auth has an admin key and no sign-in
// providers, as a headless container would.
func TestAdminKeyOnly(t *testing.T) {
	const adminKey = testAdminKey
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	inh := storage.NewChambers(stg, true)
	handler, err := NewHandler(context.Background(), HandlerConfig{Chambers: inh, Auth: adminKeyAuth(t)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	status, out := call(t, nil, http.MethodGet, srv.URL+"/v1/auth/me", "", "")
	if status != http.StatusOK || !strings.Contains(string(out.Data), `"authEnabled":true`) || !strings.Contains(string(out.Data), `"providers":[]`) {
		t.Fatalf("me = %d %s", status, out.Data)
	}
	if status, _ := call(t, nil, http.MethodGet, srv.URL+"/v1/chambers/", "", ""); status != http.StatusUnauthorized {
		t.Errorf("no credentials = %d, want 401", status)
	}
	if status, _ := call(t, nil, http.MethodGet, srv.URL+"/v1/auth/login/test", "", ""); status != http.StatusNotFound {
		t.Errorf("sign-in = %d, want 404", status)
	}

	status, out = call(t, nil, http.MethodPost, srv.URL+"/v1/keys", `{"name":"ci","access":"write","path":"/prod/"}`, adminKey)
	var created createdKey
	if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
		t.Fatalf("admin key creates a key: %d %s %v", status, out.Data, out.Errors)
	}
	if created.Key.CreatedBy != testAdminActor {
		t.Errorf("createdBy = %q, want %s", created.Key.CreatedBy, testAdminActor)
	}

	tests := []struct {
		name, method, path, body, token string
		want                            int
	}{
		{"admin key writes chambers", http.MethodPost, "/v1/chambers/staging/", chamberBody, adminKey, http.StatusCreated},
		{"admin key edits the catalog", http.MethodPost, "/v1/catalog/region", `{"values":{}}`, adminKey, http.StatusNoContent},
		{"admin key lists keys", http.MethodGet, "/v1/keys", "", adminKey, http.StatusOK},
		{"created key writes in scope", http.MethodPost, "/v1/chambers/prod/app/", chamberBody, created.Token, http.StatusCreated},
		{"created key cannot manage keys", http.MethodPost, "/v1/keys", `{"name":"x","access":"read"}`, created.Token, http.StatusForbidden},
		{"wrong admin key", http.MethodGet, "/v1/keys", "", adminKey + "x", http.StatusUnauthorized},
		{"an admin key of the old format", http.MethodGet, "/v1/keys", "", "admin-0123456789abcdef0123456789abcdef", http.StatusUnauthorized},
		{"the server secret", http.MethodGet, "/v1/keys", "", authtest.Secret, http.StatusUnauthorized},
		{"a key in the old format", http.MethodGet, "/v1/chambers/prod/app/", "", "realm_" + strings.TrimPrefix(created.Token, auth.KeyPrefix), http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, out := call(t, nil, tt.method, srv.URL+tt.path, tt.body, tt.token); status != tt.want {
				t.Errorf("%d %v, want %d", status, out.Errors, tt.want)
			}
		})
	}
	if got := lastActor(t, nil, srv.URL+"/v1/history/staging/", adminKey); got != testAdminActor {
		t.Errorf("history actor = %q, want %s", got, testAdminActor)
	}

	// the admin key is a secret: browsers may not use it, even to evaluate
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/staging/", strings.NewReader(`{"key":"u1"}`))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Origin", "https://app.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("admin key from a browser = %d, want 403", res.StatusCode)
	}
}
