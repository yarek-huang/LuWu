// Package web serves the built React page of the control service on the same
// origin as its API.
//
// Two build flavours, chosen by the `webui` tag:
//
//   - without the tag (the default) the package embeds nothing and answers the
//     page path with a 503 that says how to build the artifacts. Go tests, the
//     API and every command keep working with no Node toolchain in sight;
//   - with `-tags webui` the package embeds `dist/` (produced by
//     `npm --prefix web run build`) and serves the page, its hashed assets and
//     the single page fallback.
//
// Nothing in this package authenticates, authorises or holds a credential. It
// only turns a path into a file of an embedded, read only file system.
package web

import (
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// Headers of the page. The policy is the same origin shape the API uses: the
// page may load its own scripts, styles and fonts, open a WebSocket back to
// this host, and nothing else. `style-src` allows inline styles because the
// components set inline style objects and the terminal widget writes a style
// element of its own.
const (
	pageCSP = "default-src 'self'; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; " +
		"font-src 'self'; " +
		"connect-src 'self'; " +
		"frame-ancestors 'none'; " +
		"base-uri 'none'; " +
		"form-action 'self'"
)

// indexFile is the single page entry of the Vite build.
const indexFile = "index.html"

// HandlerFor builds the page handler over a file system. It is exported so the
// controller and the tests can serve an in-memory or injected tree: `webui.go`
// passes the embedded dist, and a test passes an fs.FS of its own.
//
// The handler answers exactly three shapes of request:
//
//   - a path that names an existing regular file (the hashed assets) is served
//     as that file, immutable, because its name carries its content digest;
//   - a path that names nothing, and does not look like a file, gets
//     index.html: the single page app resolves its own routes in the browser;
//   - everything else — a missing asset, a directory, an API shaped path, a
//     path that tries to leave the tree — is a 404.
func HandlerFor(fsys fs.FS) http.Handler {
	if fsys == nil {
		fsys = emptyFS{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "该资源只支持 GET", http.StatusMethodNotAllowed)
			return
		}
		// An API shaped path is never the page. The router already keeps them
		// apart; this is the second lock on the same door, for the case where
		// the handler is mounted directly.
		if looksLikeAPI(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		name, ok := cleanAssetPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}

		if name != "" && name != indexFile {
			if data, served := readFile(fsys, name); served {
				writeAsset(w, r, name, data)
				return
			}
			// A path that names a file but has none is a missing asset, not a
			// route: answering it with the app shell would hand a broken
			// script a page of HTML with a 200.
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
		}

		data, served := readFile(fsys, indexFile)
		if !served {
			// A handler built over a tree without a page is a broken build,
			// not a missing route.
			http.Error(w, "前端页面缺失", http.StatusServiceUnavailable)
			return
		}
		writePage(w, r, data)
	})
}

// writePage answers with the single page shell.
func writePage(w http.ResponseWriter, r *http.Request, data []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	// The shell names the current asset hashes, so a stale copy would load
	// stale scripts. Revalidate every time.
	h.Set("Cache-Control", "no-store")
	writeBody(w, r, data)
}

// writeAsset answers with one static asset. Its file name carries its content
// digest, so it can be cached for as long as it exists.
func writeAsset(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	h := w.Header()
	h.Set("Content-Type", contentTypeOf(name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if strings.HasPrefix(name, "assets/") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-store")
	}
	writeBody(w, r, data)
}

// writeBody writes the bytes, honouring HEAD.
func writeBody(w http.ResponseWriter, r *http.Request, data []byte) {
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

// contentTypeOf maps the asset extensions a Vite build emits. Anything
// unknown is served as opaque bytes rather than guessed, so the browser will
// not run a file that was not meant to be a script or a page.
func contentTypeOf(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".ico":
		return "image/x-icon"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".wasm":
		return "application/wasm"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

// cleanAssetPath turns a request path into the relative name of a file inside
// the tree, and refuses anything that could leave it.
//
// The refusal is structural rather than a blocklist of tricks: the path is
// cleaned, must stay relative, must contain no `..` segment, no backslash, no
// NUL and no percent sign (an encoded separator is not a name this build ever
// emits), and is then resolved against a file system that only holds the build
// output. `fs.FS` itself rejects any name that is not a valid relative path, so
// a traversal attempt has two independent gates to pass and neither is open.
func cleanAssetPath(requestPath string) (string, bool) {
	if requestPath == "" || requestPath[0] != '/' {
		return "", false
	}
	raw := requestPath[1:]
	if strings.ContainsAny(raw, "\\\x00%") {
		return "", false
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == "/" {
		return "", true
	}
	if strings.HasPrefix(cleaned, "..") || strings.Contains(cleaned, "/..") {
		return "", false
	}
	if strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	// A name with a trailing slash names a directory: the build has no
	// directory index of its own, so it is refused instead of listed.
	if strings.HasSuffix(raw, "/") {
		return "", false
	}
	return cleaned, true
}

// readFile reads one regular file from the tree. A directory, a file system
// that has no such file and an unreadable name all answer false: nothing about
// the tree's shape leaks to the caller.
func readFile(fsys fs.FS, name string) ([]byte, bool) {
	info, err := fs.Stat(fsys, name)
	if err != nil || info.IsDir() {
		return nil, false
	}
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, false
	}
	return data, true
}

// looksLikeAPI reports whether a path belongs to the API surface. The page
// handler must never answer one: a missing endpoint is a JSON 404 from the
// router, and mounting the page directly must not turn that into HTML.
func looksLikeAPI(requestPath string) bool {
	trimmed := strings.TrimPrefix(path.Clean(requestPath), "/")
	return trimmed == "api" || strings.HasPrefix(trimmed, "api/")
}

// emptyFS is a tree with no files at all, used when a caller passes nil.
type emptyFS struct{}

func (emptyFS) Open(name string) (fs.File, error) { return nil, fs.ErrNotExist }
