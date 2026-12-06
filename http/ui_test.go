package http

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/NYTimes/gziphandler"
)

// TestUIRoutesAreServedInPlace verifies that the UI's files are served as
// they are, and that every other path gets index.html without a redirect,
// which would decode the chamber names in it.
func TestUIRoutesAreServedInPlace(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>realm</title>")},
		"assets/app.js": {Data: []byte("console.log('realm')")},
	}
	h := http.StripPrefix("/ui/", uiHandler(fsys))
	for _, tt := range []struct{ path, want string }{
		{"/ui/", "<!doctype html>"},
		{"/ui/assets/app.js", "console.log"},
		{"/ui/prod/web/", "<!doctype html>"},
		{"/ui/prod/web", "<!doctype html>"},
		{"/ui/prod/a%3Fb/", "<!doctype html>"},
		{"/ui/prod/https%3Aevil.example/", "<!doctype html>"},
		{"/ui/assets/", "<!doctype html>"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != http.StatusOK || !strings.HasPrefix(string(body), tt.want) {
			t.Errorf("GET %s = %d %q (Location %q), want 200 %q…", tt.path, rec.Code, body, rec.Header().Get("Location"), tt.want)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("GET %s: Content-Security-Policy = %q", tt.path, csp)
		}
	}
}

// TestUIHeaders verifies the headers each kind of file of the UI gets: the
// API reference its own Content-Security-Policy, and the assets, whose names
// hold their content's hash, a cache lifetime of a year.
func TestUIHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html>")},
		docsPage:        {Data: []byte("<!doctype html>")},
		"assets/app.js": {Data: []byte("console.log('realm')")},
	}
	h := http.StripPrefix("/ui/", uiHandler(fsys))
	for _, tt := range []struct{ path, policy, cache string }{
		{"/ui/", uiContentSecurityPolicy, ""},
		{"/ui/prod/web/", uiContentSecurityPolicy, ""},
		{"/ui/" + docsPage, docsContentSecurityPolicy, ""},
		{"/ui/assets/app.js", uiContentSecurityPolicy, immutable},
		// a route, not an asset
		{"/ui/assets/gone.js", uiContentSecurityPolicy, ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if got := rec.Header().Get("Content-Security-Policy"); got != tt.policy {
			t.Errorf("GET %s: Content-Security-Policy %q, want %q", tt.path, got, tt.policy)
		}
		if got := rec.Header().Get("Cache-Control"); got != tt.cache {
			t.Errorf("GET %s: Cache-Control %q, want %q", tt.path, got, tt.cache)
		}
	}
}

// TestUIAssetsAreGzippedOnce verifies that the UI's scripts and styles are
// served from the copy gzipped when the handler was made, as the server
// mounts it (behind gziphandler, which must leave them as they are): once
// compressed, with an ETag a revalidation matches, and as they are to a
// request that does not accept gzip.
func TestUIAssetsAreGzippedOnce(t *testing.T) {
	script := strings.Repeat("console.log('realm');\n", 200)
	fsys := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html>")},
		"assets/app.js":    {Data: []byte(script)},
		"assets/app.css":   {Data: []byte(strings.Repeat("body{margin:0}\n", 200))},
		"assets/font.woff": {Data: []byte("wOFF")},
	}
	if got := len(gzipAssets(fsys)); got != 2 {
		t.Errorf("gzipAssets gzipped %d files, want the script and the style", got)
	}
	h := gziphandler.GzipHandler(http.StripPrefix("/ui/", uiHandler(fsys)))
	get := func(header http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/ui/assets/app.js", nil)
		req.Header = header
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := get(http.Header{"Accept-Encoding": {"gzip"}})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET with gzip = %d, Content-Encoding %q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(zr); err != nil || string(body) != script {
		t.Errorf("gunzipped body = %q (%v), want the script (gzipped once)", body, err)
	}
	for name, want := range map[string]string{
		"Content-Type":  "text/javascript; charset=utf-8",
		"Cache-Control": immutable,
		"Vary":          "Accept-Encoding",
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if rec := get(http.Header{"Accept-Encoding": {"gzip"}, "If-None-Match": {etag}}); rec.Code != http.StatusNotModified {
		t.Errorf("revalidation = %d, want 304", rec.Code)
	}

	rec = get(http.Header{})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != script {
		t.Errorf("GET without gzip = %d, Content-Encoding %q, body of %d bytes, want the script as it is",
			rec.Code, rec.Header().Get("Content-Encoding"), rec.Body.Len())
	}
}
