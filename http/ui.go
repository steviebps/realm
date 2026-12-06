package http

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

// uiContentSecurityPolicy lets the UI load only its own scripts, styles,
// and fonts, and talk only to this server: an injected script or a planted
// link to another site's code does not run. The UI has no inline scripts or
// style elements; its icon is a data: URL.
const uiContentSecurityPolicy = cspStyles + cspRest

// docsContentSecurityPolicy is the UI's policy for the API reference
// (docsPage), with the inline styles its viewer sets.
const docsContentSecurityPolicy = cspStyles + " 'unsafe-inline'" + cspRest

// The two policies differ only in their styles.
const (
	cspStyles = "default-src 'self'; script-src 'self'; style-src 'self'"
	cspRest   = "; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; " +
		"form-action 'self'; frame-ancestors 'none'"
)

// docsPage is the API reference in the UI's build output, served at
// docsPath too (see serveDocs).
const docsPage = "docs.html"

// immutable is the Cache-Control of the UI's assets, whose names hold a
// hash of their content: a changed file has a new name.
const immutable = "public, max-age=31536000, immutable"

// uiHandler serves the single-page UI in fsys (its build output): a file as
// it is, and index.html for every other path, each a route the app renders
// itself. Routes are served in place, because http.FileServer would redirect
// "/ui/prod/a%3Fb/" to "/ui/prod/a?b", dropping the trailing slash and the
// encoding of the chamber name, so a reload would open another chamber.
// Its scripts and styles are gzipped once, here (see gzipAssets), rather
// than on every request. Mount it with the "/ui/" prefix stripped, behind a
// gzip middleware that compresses the rest and says the responses vary by
// Accept-Encoding: it leaves a response that has a Content-Encoding as it is.
func uiHandler(fsys fs.FS) http.Handler {
	files := http.FileServer(http.FS(fsys))
	zipped := gzipAssets(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", uiContentSecurityPolicy)
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			// the root, whose index.html the file server serves
			files.ServeHTTP(w, r)
			return
		}
		if info, err := fs.Stat(fsys, name); err == nil && !info.IsDir() {
			switch {
			case name == docsPage:
				h.Set("Content-Security-Policy", docsContentSecurityPolicy)
			case strings.HasPrefix(name, "assets/"):
				h.Set("Cache-Control", immutable)
				if file, ok := zipped[name]; ok && acceptsGzip(r) {
					h.Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
					file.serve(w, r)
					return
				}
			}
			files.ServeHTTP(w, r)
			return
		}
		index, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
}

// gzipAssets gzips the scripts and styles among the UI's assets in fsys,
// keyed by name: among them the API reference's viewer, which is 4.8 MB.
// The assets never change while the server runs (their names hold a hash
// of their content), so they are compressed once, when the server starts.
func gzipAssets(fsys fs.FS) map[string]servedFile {
	zipped := map[string]servedFile{}
	_ = fs.WalkDir(fsys, "assets", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			// a build without assets has nothing to compress
			return nil
		}
		if ext := path.Ext(name); ext != ".js" && ext != ".css" {
			// the fonts are compressed already
			return nil
		}
		if content, err := fs.ReadFile(fsys, name); err == nil {
			zipped[name] = gzipFile(content)
		}
		return nil
	})
	return zipped
}
