package http

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/sdk/schema"
)

// The OpenAPI document, sdk/schema/openapi.json, describes the HTTP API.
// These tests hold it to the routes the server registers and the methods
// each serves; sdk/typescript/test/openapi.test.ts checks real responses and
// stream events against it.

// openAPIDocument is the part of the OpenAPI document these tests read.
type openAPIDocument struct {
	OpenAPI string                                `json:"openapi"`
	Paths   map[string]map[string]json.RawMessage `json:"paths"`
}

// fixedMethods are the methods a path item holds as fields; any other is
// one of its additionalOperations.
var fixedMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace", "query"}

// methods returns the methods the document gives template, upper case.
func (d openAPIDocument) methods(template string) []string {
	item := d.Paths[template]
	var out []string
	for _, m := range fixedMethods {
		if _, ok := item[m]; ok {
			out = append(out, strings.ToUpper(m))
		}
	}
	var extra map[string]json.RawMessage
	_ = json.Unmarshal(item["additionalOperations"], &extra)
	return append(out, slices.Sorted(maps.Keys(extra))...)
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

// unexposed are the registered routes the document leaves out, and why.
var unexposed = map[string]string{
	"/ui/": "the web UI's pages and assets, not the API",
}

// newContractServer returns the server's routes, and the handler serving
// them, with every route registered: auth is configured, with an admin key.
func newContractServer(t *testing.T) (*router, http.Handler) {
	t.Helper()
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	inh, err := storage.NewInheritableStorage(stg)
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
	return newRouter(ctx, hc, authn), handle(ctx, hc, authn)
}

const contractAdminKey = "contract-test-admin-key-0123456789abcdef"

// probe sends a request with the admin key and returns its status and body.
func probe(t *testing.T, h http.Handler, method, path string) (status int, body string) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+contractAdminKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(b)
}

func TestOpenAPIVersion(t *testing.T) {
	if v := loadOpenAPI(t).OpenAPI; !strings.HasPrefix(v, "3.2.") {
		t.Errorf("openapi %q, want 3.2.x: event streams are described with itemSchema", v)
	}
}

// TestOpenAPIRoutes checks that every route the server registers is in the
// document, and that every path of the document reaches a route.
func TestOpenAPIRoutes(t *testing.T) {
	doc := loadOpenAPI(t)
	mux, _ := newContractServer(t)

	covered := map[string]bool{}
	for template := range doc.Paths {
		for _, method := range doc.methods(template) {
			req := httptest.NewRequest(method, samplePath(template), nil)
			_, pattern := mux.Handler(req)
			if pattern == "" {
				t.Errorf("%s %s: no route serves %s", method, template, req.URL.Path)
				continue
			}
			covered[pattern] = true
		}
	}
	for _, pattern := range mux.patterns {
		if _, ok := unexposed[pattern]; ok {
			continue
		}
		if !covered[pattern] {
			t.Errorf("the server registers %q, which no path of the document reaches", pattern)
		}
	}
}

// probeMethods are the methods TestOpenAPIMethods tries on each route. HEAD
// is left out: Go's router serves it wherever it serves GET.
var probeMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "QUERY", "LIST"}

// TestOpenAPIMethods checks that the server serves each method the document
// gives a path, and that the document gives each method the server serves.
func TestOpenAPIMethods(t *testing.T) {
	doc := loadOpenAPI(t)
	_, h := newContractServer(t)
	for template := range doc.Paths {
		documented := doc.methods(template)
		for _, method := range probeMethods {
			status, body := probe(t, h, method, samplePath(template))
			served := status != http.StatusMethodNotAllowed && body != "404 page not found\n"
			if served != slices.Contains(documented, method) {
				t.Errorf("%s %s: the server answers %d, but the document gives the path %v", method, template, status, documented)
			}
		}
	}
}

// TestContractServed checks that the contract is served without
// credentials, as the files built into the binary, revalidated by ETag, and
// that every API response links to the OpenAPI document.
func TestContractServed(t *testing.T) {
	_, h := newContractServer(t)
	get := func(path string, header http.Header) *http.Response {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		maps.Copy(req.Header, header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Result()
	}

	for _, tt := range []struct {
		file        string
		content     []byte
		contentType string
	}{
		{schema.OpenAPIFile, schema.OpenAPI, "application/openapi+json"},
		{schema.WireFile, schema.Wire, "application/schema+json"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			res := get("/v1/"+tt.file, nil)
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusOK || !bytes.Equal(body, tt.content) {
				t.Fatalf("GET /v1/%s without credentials = %d, want 200 and the embedded file", tt.file, res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != tt.contentType {
				t.Errorf("Content-Type %q, want %q", got, tt.contentType)
			}
			etag := res.Header.Get("ETag")
			if res := get("/v1/"+tt.file, http.Header{"If-None-Match": {etag}}); etag == "" || res.StatusCode != http.StatusNotModified {
				t.Errorf("revalidating ETag %q = %d, want 304", etag, res.StatusCode)
			}
		})
	}

	// the refused, too, are told where the API is described
	for _, path := range []string{"/v1/chambers/", "/v1/openapi.json", "/healthz"} {
		if got := get(path, nil).Header.Get("Link"); got != `</v1/openapi.json>; rel="describedby"` {
			t.Errorf("GET %s: Link %q", path, got)
		}
	}
	if got := get("/ui/", nil).Header.Get("Link"); got != "" {
		t.Errorf("GET /ui/: Link %q, want none: the UI is not the API", got)
	}
}
