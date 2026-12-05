package http

import (
	"bytes"
	"compress/gzip"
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

// describedBy is the Link header of every API response: the OpenAPI
// document that describes it (RFC 8288's "describedby" relation).
const describedBy = "<" + openAPIPath + `>; rel="describedby"`

// isAPIPath reports whether path is part of the API the OpenAPI document
// describes, so its responses link to the document: every route but the UI.
func isAPIPath(path string) bool {
	return path != "/ui" && !strings.HasPrefix(path, "/ui/")
}

// serveContract serves a file of the contract, which is built into the
// binary: with an ETag, so clients can revalidate it, and gzipped (once, up
// front) for requests that accept it.
func serveContract(content []byte, contentType string) http.Handler {
	etag := etagOf(content)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write(content)
	_ = zw.Close()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("ETag", etag)
		// cached copies are revalidated, cheaply, against the ETag
		h.Set("Cache-Control", "no-cache")
		varyByEncoding(w)
		body := content
		if acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			body = zipped.Bytes()
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
}
