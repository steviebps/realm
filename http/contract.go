package http

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/steviebps/realm/sdk/schema"
	"github.com/steviebps/realm/sdk/schema/docs"
)

// The API's contract is served under /v1/: the OpenAPI document, and the
// wire schema it refers to by the relative reference "realm.schema.json",
// side by side. Both are public (see publicPaths).
const (
	openAPIPath    = "/v1/openapi.json"
	wireSchemaPath = "/v1/realm.schema.json"
)

// docsPath is the API reference: a page made from the two documents
// (package docs), which every server serves. It is public, as the
// documents are.
const docsPath = "/v1/docs"

// docsContentSecurityPolicy lets the API reference load nothing and run
// nothing: the page is its own HTML, its one style element, and an icon
// that is a data: URL.
var docsContentSecurityPolicy = "default-src 'none'; style-src " + docs.StyleHash +
	"; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// serveDocs serves the API reference. The page is rendered once, by the
// first handler to serve it, and shared by every other: the documents it is
// made from are built into the binary. Should they hold what the page
// cannot show (the package's tests say what), it answers 500.
var serveDocs = sync.OnceValue(func() http.Handler {
	page, err := docs.Render(schema.OpenAPI, schema.Wire)
	if err != nil {
		err = fmt.Errorf("rendering the API reference: %w", err)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			noteFailure(r.Context(), http.StatusInternalServerError, err)
			handleError(r.Context(), w, http.StatusInternalServerError, createResponseWithErrors(nil, []string{err.Error()}))
		})
	}
	file := serveFile(page, "text/html; charset=utf-8")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", docsContentSecurityPolicy)
		file.ServeHTTP(w, r)
	})
})

// describedBy is the Link header of every API response: the OpenAPI
// document that describes it (RFC 8288's "describedby" relation).
const describedBy = "<" + openAPIPath + `>; rel="describedby"`

// isAPIPath reports whether path is part of the API the OpenAPI document
// describes, so its responses link to the document: every route but the UI.
func isAPIPath(path string) bool {
	return path != "/ui" && !strings.HasPrefix(path, "/ui/")
}

// serveFile serves a file built into the binary, such as a file of the
// contract: with an ETag, so clients can revalidate it, and gzipped (once, up
// front) for requests that accept it. Each encoding has its own ETag, as its
// bytes differ: a range of one must never be joined to the other.
func serveFile(content []byte, contentType string) http.Handler {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(content)
	_ = zw.Close()
	plain := servedFile{content, etagOf(content)}
	zipped := servedFile{buf.Bytes(), etagOf(buf.Bytes())}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		// cached copies are revalidated, cheaply, against the ETag
		h.Set("Cache-Control", "no-cache")
		varyByEncoding(w)
		file := plain
		if acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			file = zipped
		}
		h.Set("ETag", file.etag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file.body))
	})
}

// servedFile is one encoding of a file serveFile serves.
type servedFile struct {
	body []byte
	etag string
}
