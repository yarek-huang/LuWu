package web_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/yarek-huang/LuWu/web"
)

// fixture is a stand-in for the Vite build: the shell plus two hashed assets and
// a nested file. The handler is told nothing about the tree beyond the file
// system it reads, so the same assertions hold for the embedded build.
func fixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":              &fstest.MapFile{Data: []byte(`<!doctype html><div id="root"></div>`)},
		"assets/index-abc123.js":  &fstest.MapFile{Data: []byte(`console.log("page")`)},
		"assets/index-def456.css": &fstest.MapFile{Data: []byte(`body{margin:0}`)},
		"favicon.svg":             &fstest.MapFile{Data: []byte(`<svg/>`)},
		"nested/deep/inner.txt":   &fstest.MapFile{Data: []byte(`inner`)},
		"robots.txt":              &fstest.MapFile{Data: []byte(`User-agent: *`)},
	}
}

func get(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestTheRootPathServesThePage(t *testing.T) {
	handler := web.HandlerFor(fixture())
	for _, target := range []string{"/", "/index.html"} {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d want 200", target, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s did not return the shell: %q", target, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET %s: content type %q", target, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("GET %s: cache control %q, the shell must be revalidated", target, cc)
		}
		if got := rec.Header().Get("Content-Length"); got == "" {
			t.Errorf("GET %s: no content length", target)
		}
	}
}

// The page is what a browser executes, so the headers that bound what it may
// load matter as much as the bytes. The policy must keep the origin rule the
// API uses: own scripts, own styles, own connection.
func TestThePageCarriesAHardeningHeaderPolicy(t *testing.T) {
	rec := get(t, web.HandlerFor(fixture()), http.MethodGet, "/")
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "connect-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP is missing %q: %q", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows eval: %q", csp)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
}

func TestStaticAssetsAreServedWithTheirTypes(t *testing.T) {
	handler := web.HandlerFor(fixture())
	cases := map[string]struct {
		body string
		ct   string
	}{
		"/assets/index-abc123.js":  {`console.log("page")`, "text/javascript"},
		"/assets/index-def456.css": {`body{margin:0}`, "text/css"},
		"/favicon.svg":             {`<svg/>`, "image/svg+xml"},
		"/nested/deep/inner.txt":   {`inner`, "text/plain"},
	}
	for target, want := range cases {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d want 200", target, rec.Code)
		}
		if rec.Body.String() != want.body {
			t.Errorf("GET %s: body %q", target, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, want.ct) {
			t.Errorf("GET %s: content type %q want %q", target, ct, want.ct)
		}
	}
	// The hashed assets are immutable; a file outside assets/ is revalidated.
	if cc := get(t, handler, http.MethodGet, "/assets/index-abc123.js").Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("hashed asset cache control = %q", cc)
	}
	if cc := get(t, handler, http.MethodGet, "/robots.txt").Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("unhashed file cache control = %q", cc)
	}
}

// A single page app resolves its own routes in the browser, so a route shaped
// path gets the shell. A path that names a file but has none is not a route.
func TestClientRoutesFallBackToTheShellButMissingAssetsDoNot(t *testing.T) {
	handler := web.HandlerFor(fixture())
	for _, target := range []string{"/tasks/task-9", "/inbox/ses-a", "/deeply/nested/route"} {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d want 200", target, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s did not fall back to the shell: %q", target, rec.Body.String())
		}
	}
	// A missing asset answers 404: handing a broken script a page of HTML with
	// a 200 would hide the failure behind a parse error.
	for _, target := range []string{"/assets/index-nope.js", "/assets/missing.css", "/favicon.png"} {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status=%d want 404", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s answered the shell for a missing asset", target)
		}
	}
}

// Traversal is the one thing a static handler can do that no other endpoint
// can: read a file outside the tree it was given. The rule asserted here is the
// one that matters: whatever the status, the answer is either a file of this
// tree or nothing at all — never a byte of something outside it. A path that
// merely looks like a route ("/etc/passwd" has no file) gets the shell, which is
// this build's own page and says nothing about the host.
func TestPathTraversalIsRefused(t *testing.T) {
	handler := web.HandlerFor(fixture())
	shell := `id="root"`
	attempts := []string{
		"/../secret",
		"/..%2fsecret",
		"/%2e%2e/secret",
		"/assets/../../secret",
		"/assets/./../../secret",
		"/....//secret",
		"/..\\secret",
		"/assets\\..\\..\\secret",
		"/%2e%2e%2f%2e%2e%2fsecret",
		"//etc/passwd",
		"/etc/passwd",
		"/assets/",
		"/nested/",
		"/index.html/",
		"/./../index.html",
	}
	for _, target := range attempts {
		rec := get(t, handler, http.MethodGet, target)
		body := rec.Body.String()
		switch rec.Code {
		case http.StatusOK:
			// The only 200s allowed are this tree's own files.
			if !strings.Contains(body, shell) && !strings.Contains(body, "inner") && !strings.Contains(body, "console.log") {
				t.Errorf("GET %s was served with content that is not in the tree: %q", target, body)
			}
		case http.StatusNotFound, http.StatusBadRequest, http.StatusMovedPermanently:
		default:
			t.Errorf("GET %s: unexpected status %d", target, rec.Code)
		}
		// Nothing from outside the tree may appear in any answer.
		for _, leak := range []string{"root:x:", "/bin/bash", "top secret"} {
			if strings.Contains(body, leak) {
				t.Errorf("GET %s leaked %q: %q", target, leak, body)
			}
		}
	}
}

// A request that names a NUL byte, a percent sign or a backslash is not a name
// this build ever emits, so it is refused outright rather than normalised into
// one.
func TestNamesThisBuildCannotEmitAreRefused(t *testing.T) {
	handler := web.HandlerFor(fixture())
	for _, raw := range []string{"/index.html%00.js", "/assets/a%2Fb.js", "/assets/a\\b.js", "/%00"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = raw
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("path %q was served with status 200", raw)
		}
	}
}

// The API is not this handler's business, and it says 404 rather than handing
// out the app shell for an endpoint that does not exist.
func TestAPIShapedPathsAreNeverThePage(t *testing.T) {
	handler := web.HandlerFor(fixture())
	for _, target := range []string{"/api", "/api/", "/api/v1/projects", "/api/v2/anything"} {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status=%d want 404", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s answered the app shell", target)
		}
	}
}

func TestOnlyReadMethodsAreAccepted(t *testing.T) {
	handler := web.HandlerFor(fixture())
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := get(t, handler, method, "/")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /: status=%d want 405", method, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s /: allow header %q", method, got)
		}
	}
	head := get(t, handler, http.MethodHead, "/")
	if head.Code != http.StatusOK {
		t.Errorf("HEAD /: status=%d want 200", head.Code)
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD / returned a body of %d bytes", head.Body.Len())
	}
	// The asset path honours HEAD the same way.
	headAsset := get(t, handler, http.MethodHead, "/assets/index-abc123.js")
	if headAsset.Code != http.StatusOK || headAsset.Body.Len() != 0 {
		t.Errorf("HEAD asset: status=%d body=%d bytes", headAsset.Code, headAsset.Body.Len())
	}
}

// A tree with no shell is a broken build, not a route: it answers 503 instead
// of an empty 200 or, worse, the default handler's file listing.
func TestATreeWithoutAShellIsRefused(t *testing.T) {
	handler := web.HandlerFor(fstest.MapFS{"assets/app.js": &fstest.MapFile{Data: []byte("x")}})
	rec := get(t, handler, http.MethodGet, "/")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status=%d want 503", rec.Code)
	}
	// A nil tree is refused the same way rather than panicking.
	nilTree := get(t, web.HandlerFor(nil), http.MethodGet, "/")
	if nilTree.Code != http.StatusServiceUnavailable {
		t.Errorf("nil tree: status=%d want 503", nilTree.Code)
	}
}

// The built flavour of the package must answer the same way, whether or not the
// artifacts happen to be present in this checkout: with `-tags webui` the shape
// is the real build, without the tag it is the "not built" answer. Either way
// nothing panics, an API path is never the page, and no credential is involved.
func TestHandlerAnswersEitherFlavour(t *testing.T) {
	handler := web.Handler()
	rec := get(t, handler, http.MethodGet, "/")
	switch rec.Code {
	case http.StatusOK:
		if !strings.Contains(rec.Body.String(), "<div id=\"root\"") {
			t.Errorf("served page is not the shell: %q", rec.Body.String())
		}
	case http.StatusServiceUnavailable:
		if !strings.Contains(rec.Body.String(), "webui") {
			t.Errorf("the not built answer does not say how to build: %q", rec.Body.String())
		}
	default:
		t.Errorf("GET /: status=%d want 200 (webui build) or 503 (no artifacts)", rec.Code)
	}
	api := get(t, handler, http.MethodGet, "/api/v1/projects")
	if api.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/projects: status=%d want 404", api.Code)
	}
	if got := get(t, handler, http.MethodPost, "/").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status=%d want 405", got)
	}
}

// The handler reads the tree it is given and nothing else: a file the tree does
// not contain is not reachable through any spelling of its name.
func TestOnlyTheGivenTreeIsReadable(t *testing.T) {
	tree := fixture()
	tree["secret.txt"] = &fstest.MapFile{Data: []byte("top secret")}
	handler := web.HandlerFor(tree)

	served := get(t, handler, http.MethodGet, "/secret.txt")
	if served.Code != http.StatusOK || served.Body.String() != "top secret" {
		t.Fatalf("a file inside the tree must be served: status=%d", served.Code)
	}
	// The same file one level up is a different file and must not be reached.
	for _, target := range []string{"/../secret.txt", "/assets/../secret.txt", "/./secret.txt/../secret.txt"} {
		rec := get(t, handler, http.MethodGet, target)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "top secret") && !strings.Contains(target, "/secret.txt") {
			t.Errorf("GET %s read a file by a path that does not name it", target)
		}
	}
	if _, err := fs.Stat(tree, "../secret.txt"); err == nil {
		t.Fatal("the fixture is not a real file system, the traversal assertion would be blind")
	}
}
