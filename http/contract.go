package http

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/NYTimes/gziphandler"
	"github.com/steviebps/realm/sdk/schema"
)

// contractPrefix is where the API's contract is served: the OpenAPI
// document and the wire schema it refers to, side by side under /v1/.
const contractPrefix = "/v1/"

// describedBy is the Link header of every API response: the OpenAPI
// document that describes it (RFC 8288's "describedby" relation).
var describedBy = "<" + contractPrefix + schema.OpenAPIFile + `>; rel="describedby"`

// isContractPath reports whether path serves a part of the contract.
func isContractPath(path string) bool {
	return path == contractPrefix+schema.OpenAPIFile || path == contractPrefix+schema.WireFile
}

// isAPIPath reports whether path is under the API the OpenAPI document
// describes, so its responses link to the document.
func isAPIPath(path string) bool {
	return strings.HasPrefix(path, "/v1/") || path == "/healthz" || path == "/readyz"
}

// serveContract serves a file of the contract, which is built into the
// binary: with an ETag, so clients can revalidate it, and gzipped when asked.
func serveContract(content []byte, contentType string) http.Handler {
	sum := sha256.Sum256(content)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	return gziphandler.GzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("ETag", etag)
		// cached copies are revalidated, cheaply, against the ETag
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	}))
}
