package http

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// The API's contract is served under /v1/: the OpenAPI document, and the
// wire schema it refers to by the relative reference "realm.schema.json",
// side by side. Both are public (see publicPaths).
const (
	openAPIPath    = "/v1/openapi.json"
	wireSchemaPath = "/v1/realm.schema.json"
)

// docsPath is the API reference: a page of the UI's build (docs.html,
// src/docs.ts) that shows the OpenAPI document served beside it. It is public,
// as the document is: it holds no data.
const docsPath = "/v1/docs"

// docsContentSecurityPolicy is the UI's policy (see uiContentSecurityPolicy),
// with the inline styles the reference's viewer sets.
const docsContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// errNoDocs answers for the API reference in a binary built without the UI.
var errNoDocs = errors.New("this server was built without the web UI, which holds the API reference; its OpenAPI document is at " + openAPIPath)

// serveDocs serves the API reference, docs.html in the UI's build output
// fsys, or 404 when there is none (a binary built without the UI).
func serveDocs(fsys fs.FS) http.Handler {
	var page []byte
	if fsys != nil {
		page, _ = fs.ReadFile(fsys, "docs.html")
	}
	if page == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			noteFailure(r.Context(), http.StatusNotFound, errNoDocs)
			handleError(r.Context(), w, http.StatusNotFound, createResponseWithErrors(nil, []string{errNoDocs.Error()}))
		})
	}
	docs := serveFile(page, "text/html; charset=utf-8")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", docsContentSecurityPolicy)
		docs.ServeHTTP(w, r)
	})
}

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
