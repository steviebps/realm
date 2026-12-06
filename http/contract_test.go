package http

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/sdk/schema"
)

// The OpenAPI document, sdk/schema/openapi.json, describes the HTTP API.
// These tests hold it to the routes the server registers, the methods each
// serves, and which of them answer without credentials;
// sdk/typescript/test/openapi.e2e.test.ts checks real responses and stream
// events against it.

// openAPIDocument is the part of the OpenAPI document these tests read.
type openAPIDocument struct {
	Security []map[string][]string                 `json:"security"`
	Paths    map[string]map[string]json.RawMessage `json:"paths"`
}

// openAPIOperation is the part of an operation these tests read.
type openAPIOperation struct {
	// Security is nil when the operation takes the document's.
	Security []map[string][]string `json:"security"`
}

// fixedMethods are the methods a path item holds as fields; any other is
// one of its additionalOperations.
var fixedMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace", "query"}

// operations returns the operations the document gives template, by upper
// case method.
func (d openAPIDocument) operations(t *testing.T, template string) map[string]openAPIOperation {
	t.Helper()
	item := d.Paths[template]
	raw := map[string]json.RawMessage{}
	for _, m := range fixedMethods {
		if op, ok := item[m]; ok {
			raw[strings.ToUpper(m)] = op
		}
	}
	if extra, ok := item["additionalOperations"]; ok {
		if err := json.Unmarshal(extra, &raw); err != nil {
			t.Fatal(err)
		}
	}
	ops := map[string]openAPIOperation{}
	for m, r := range raw {
		var op openAPIOperation
		if err := json.Unmarshal(r, &op); err != nil {
			t.Fatal(err)
		}
		ops[m] = op
	}
	return ops
}

// public reports whether op may be called without credentials: its
// security, or the document's, allows the empty requirement.
func (d openAPIDocument) public(op openAPIOperation) bool {
	security := op.Security
	if security == nil {
		security = d.Security
	}
	return slices.ContainsFunc(security, func(r map[string][]string) bool { return len(r) == 0 })
}

func loadOpenAPI(t *testing.T) openAPIDocument {
	t.Helper()
	var d openAPIDocument
	if err := json.Unmarshal(schema.OpenAPI, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

var templateParam = regexp.MustCompile(`\{[^}]+\}`)

// samplePath fills template's parameters with a value each route takes.
func samplePath(template string) string {
	return templateParam.ReplaceAllStringFunc(template, func(p string) string {
		if p == "{path}" {
			return "contract/"
		}
		return "x"
	})
}

// uiRoute is the one registered route the document leaves out: the web UI's
// pages and assets, which are not the API. It is public: its files hold no
// data, which the UI reads from the API with the user's session.
const uiRoute = "/ui/"

const contractAdminKey = "contract-test-admin-key-0123456789abcdef"

// newContractServer returns the server's routes, and the handler serving
// them, with every route registered: auth is configured, with an admin key.
func newContractServer(t *testing.T) (*router, http.Handler) {
	t.Helper()
	inh, err := storage.NewInheritableStorage(newBigCache(t))
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.New(auth.Config{AdminKey: contractAdminKey}, storage.Raw(inh))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hc := HandlerConfig{Storage: inh, RequestTimeout: DefaultHandlerTimeout, MaxStreams: DefaultMaxStreams, MaxSubtreeChambers: DefaultMaxSubtreeChambers}
	mux := newRouter(ctx, hc, authn)
	return mux, handle(ctx, hc, authn, mux)
}

// serve sends a request to h and returns the response, its body read.
func serve(t *testing.T, h http.Handler, method, path string, header http.Header) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	maps.Copy(req.Header, header)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

var asAdmin = http.Header{"Authorization": {"Bearer " + contractAdminKey}}

// TestOpenAPIRoutes checks that every route the server registers is in the
// document, and that every path of the document reaches a route.
func TestOpenAPIRoutes(t *testing.T) {
	doc := loadOpenAPI(t)
	mux, _ := newContractServer(t)

	covered := map[string]bool{}
	for template := range doc.Paths {
		for method := range doc.operations(t, template) {
			req := httptest.NewRequest(method, samplePath(template), nil)
			if _, pattern := mux.Handler(req); pattern != "" {
				covered[pattern] = true
			} else {
				t.Errorf("%s %s: no route serves %s", method, template, req.URL.Path)
			}
		}
	}
	for _, pattern := range mux.patterns {
		if !covered[pattern] && pattern != uiRoute {
			t.Errorf("the server registers %q, which no path of the document reaches", pattern)
		}
	}
}

// probeMethods are the methods TestOpenAPIMethods tries on each route. HEAD
// is left out: Go's router serves it wherever it serves GET.
var probeMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "QUERY", "LIST"}

// TestOpenAPIMethods checks that the server serves each method the document
// gives a path, and that the document gives each method the server serves.
// Most routes take every method and refuse those they do not serve
// themselves, so each method is sent: a route serves it unless it answers
// 405, or the router answers 404.
func TestOpenAPIMethods(t *testing.T) {
	doc := loadOpenAPI(t)
	_, h := newContractServer(t)
	for template := range doc.Paths {
		ops := doc.operations(t, template)
		for _, method := range probeMethods {
			res, body := serve(t, h, method, samplePath(template), asAdmin)
			served := res.StatusCode != http.StatusMethodNotAllowed && body != "404 page not found\n"
			if _, documented := ops[method]; served != documented {
				t.Errorf("%s %s: the server answers %d, but the document gives the path %v", method, template, res.StatusCode, slices.Sorted(maps.Keys(ops)))
			}
		}
	}
}

// TestOpenAPISecurity checks that exactly the operations the document makes
// public answer requests without credentials, on a server with auth: a
// route added beneath a public prefix (see publicPaths) is public too, and
// this is where that shows.
func TestOpenAPISecurity(t *testing.T) {
	doc := loadOpenAPI(t)
	_, h := newContractServer(t)
	for template := range doc.Paths {
		for method, op := range doc.operations(t, template) {
			res, _ := serve(t, h, method, samplePath(template), nil)
			if refused := res.StatusCode == http.StatusUnauthorized; refused == doc.public(op) {
				t.Errorf("%s %s without credentials: %d, but the document makes it public: %v", method, template, res.StatusCode, doc.public(op))
			}
		}
	}
	if res, _ := serve(t, h, http.MethodGet, uiRoute, nil); res.StatusCode == http.StatusUnauthorized {
		t.Errorf("GET %s without credentials: 401, want the UI's page", uiRoute)
	}
}

// TestContractServed checks that the contract is served as the files built
// into the binary, gzipped when asked and revalidated by ETag, and that
// every API response links to the OpenAPI document.
func TestContractServed(t *testing.T) {
	_, h := newContractServer(t)
	for _, tt := range []struct {
		path        string
		content     []byte
		contentType string
	}{
		{openAPIPath, schema.OpenAPI, "application/openapi+json"},
		{wireSchemaPath, schema.Wire, "application/schema+json"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			res, body := serve(t, h, http.MethodGet, tt.path, nil)
			if res.StatusCode != http.StatusOK || body != string(tt.content) {
				t.Fatalf("GET %s = %d, want 200 and the embedded file", tt.path, res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != tt.contentType {
				t.Errorf("Content-Type %q, want %q", got, tt.contentType)
			}
			etag := res.Header.Get("ETag")
			if res, _ := serve(t, h, http.MethodGet, tt.path, http.Header{"If-None-Match": {etag}}); etag == "" || res.StatusCode != http.StatusNotModified {
				t.Errorf("revalidating ETag %q = %d, want 304", etag, res.StatusCode)
			}

			res, body = serve(t, h, http.MethodGet, tt.path, http.Header{"Accept-Encoding": {"gzip"}})
			// a range of one encoding must never be joined to the other
			if zipped := res.Header.Get("ETag"); res.Header.Get("Content-Encoding") != "gzip" || zipped == "" || zipped == etag {
				t.Fatalf("gzip: Content-Encoding %q, ETag %q (plain: %q)", res.Header.Get("Content-Encoding"), zipped, etag)
			}
			zr, err := gzip.NewReader(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if unzipped, _ := io.ReadAll(zr); !bytes.Equal(unzipped, tt.content) {
				t.Error("the gzipped file is not the embedded file")
			}
		})
	}

	// the refused, too, are told where the API is described
	for _, path := range []string{"/v1/chambers/", openAPIPath, "/healthz"} {
		if res, _ := serve(t, h, http.MethodGet, path, nil); res.Header.Get("Link") != describedBy {
			t.Errorf("GET %s: Link %q", path, res.Header.Get("Link"))
		}
	}
	if res, _ := serve(t, h, http.MethodGet, uiRoute, nil); res.Header.Get("Link") != "" {
		t.Errorf("GET %s: Link %q, want none: the UI is not the API", uiRoute, res.Header.Get("Link"))
	}
}

// TestDocsServed checks that the API reference is the UI build's docs.html,
// under its own Content-Security-Policy, and that a binary built without the
// UI says where the document is instead.
func TestDocsServed(t *testing.T) {
	const page = "<!DOCTYPE html><title>Realm API</title>"
	for _, tt := range []struct {
		name   string
		fsys   fs.FS
		status int
		want   string
	}{
		{"with the UI", fstest.MapFS{"docs.html": {Data: []byte(page)}}, http.StatusOK, page},
		{"with a UI build from before the reference", fstest.MapFS{"index.html": {}}, http.StatusNotFound, "rebuild it"},
		{"without the UI", nil, http.StatusNotFound, "built without the web UI"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, body := serve(t, serveDocs(tt.fsys), http.MethodGet, docsPath, nil)
			if res.StatusCode != tt.status || !strings.Contains(body, tt.want) {
				t.Fatalf("GET %s = %d %q, want %d and %q", docsPath, res.StatusCode, body, tt.status, tt.want)
			}
			if tt.status != http.StatusOK {
				return
			}
			if got := res.Header.Get("Content-Security-Policy"); got != docsContentSecurityPolicy {
				t.Errorf("Content-Security-Policy %q", got)
			}
			if got := res.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Errorf("Content-Type %q", got)
			}
		})
	}
}
