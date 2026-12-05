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
// front) for requests that accept it. Each encoding has its own ETag, as its
// bytes differ: a range of one must never be joined to the other.
func serveContract(content []byte, contentType string) http.Handler {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(content)
	_ = zw.Close()
	plain := contractFile{content, etagOf(content)}
	zipped := contractFile{buf.Bytes(), etagOf(buf.Bytes())}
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

// contractFile is one encoding of a file of the contract.
type contractFile struct {
	body []byte
	etag string
}
