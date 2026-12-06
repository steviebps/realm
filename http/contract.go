package http

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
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

// serveDocs serves the API reference, docsPage in the UI's build output
// fsys, or 404 when there is none: a binary built without the UI (fsys is
// nil), or with a build of it from before the reference.
func serveDocs(fsys fs.FS) http.Handler {
	missing := errors.New("this server was built without the web UI, which holds the API reference")
	var page []byte
	if fsys != nil {
		page, _ = fs.ReadFile(fsys, docsPage)
		missing = errors.New("this server's web UI was built without the API reference: rebuild it")
	}
	if page == nil {
		err := fmt.Errorf("%w; the OpenAPI document is at %s", missing, openAPIPath)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			noteFailure(r.Context(), http.StatusNotFound, err)
			handleError(r.Context(), w, http.StatusNotFound, createResponseWithErrors(nil, []string{err.Error()}))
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
	plain := servedFile{content, etagOf(content), false}
	zipped := gzipFile(content)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		// cached copies are revalidated, cheaply, against the ETag
		h.Set("Cache-Control", "no-cache")
		varyByEncoding(w)
		if acceptsGzip(r) {
			zipped.serve(w, r)
			return
		}
		plain.serve(w, r)
	})
}

// servedFile is one encoding of a file served from memory.
type servedFile struct {
	body    []byte
	etag    string
	gzipped bool
}

// gzipFile returns content gzipped, to serve with Content-Encoding gzip.
func gzipFile(content []byte) servedFile {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(content)
	_ = zw.Close()
	return servedFile{buf.Bytes(), etagOf(buf.Bytes()), true}
}

// serve writes f, with its ETag (and Content-Encoding), answering
// conditional and range requests. The caller sets Content-Type.
func (f servedFile) serve(w http.ResponseWriter, r *http.Request) {
	if f.gzipped {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("ETag", f.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.body))
}
