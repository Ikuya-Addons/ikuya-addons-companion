package ui

import (
	"embed"
	"io/fs"
	"net/url"
	"path"
	"strings"
)

//go:embed assets
var assetFS embed.FS

// assets is the embedded page, rooted at its own folder.
var assets = func() fs.FS {
	sub, err := fs.Sub(assetFS, "assets")
	if err != nil {
		panic(err)
	}
	return sub
}()

// csp lets the page load only its own files, run only its own script and
// make no request of any kind.
const csp = "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; " +
	"connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".txt":  "text/plain; charset=utf-8",
}

// serve answers a request for a page asset. No network is involved: the
// window hands every request for the virtual origin to this function.
func serve(rawURL string) (status int, reason, headers string, body []byte) {
	h := func(ct string) string {
		return "Content-Type: " + ct + "\nContent-Security-Policy: " + csp +
			"\nCache-Control: no-store\nX-Content-Type-Options: nosniff"
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host != strings.TrimPrefix(origin, "https://") {
		return 403, "Forbidden", h("text/plain; charset=utf-8"), []byte("blocked")
	}
	p := strings.TrimPrefix(path.Clean("/"+u.Path), "/")
	if p == "" {
		p = "index.html"
	}
	ct, known := contentTypes[path.Ext(p)]
	data, err := fs.ReadFile(assets, p)
	if err != nil || !known || !fs.ValidPath(p) {
		return 404, "Not Found", h("text/plain; charset=utf-8"), []byte("not found")
	}
	return 200, "OK", h(ct), data
}
