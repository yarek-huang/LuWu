package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/web"
)

// webFixture is a stand-in for the Vite build served through the real
// controller, so the assertions below go through the same middleware the
// browser does: request id, access log, Host check, router, page handler.
func webFixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":             &fstest.MapFile{Data: []byte(`<!doctype html><div id="root"></div><script type="module" src="/assets/index-abc123.js"></script>`)},
		"assets/index-abc123.js": &fstest.MapFile{Data: []byte(`console.log("page")`)},
		"assets/index-def456.css": &fstest.MapFile{
			Data: []byte(`body{margin:0}`),
		},
	}
}

// newWebHarness starts a control service with a fixture tree mounted as the
// same origin page.
func newWebHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(cfg *control.Config) { cfg.Web = web.HandlerFor(webFixture()) })
}

// TestSameOriginPageAndAssetsAreServed covers the root page, the assets and the
// single page fallback through the whole stack.
func TestSameOriginPageAndAssetsAreServed(t *testing.T) {
	h := newWebHarness(t)

	root := h.do(http.MethodGet, "/", nil, nil)
	if root.status != http.StatusOK {
		t.Fatalf("GET /: status=%d body=%s", root.status, root.body)
	}
	if ct := root.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET /: content type %q", ct)
	}
	if !strings.Contains(string(root.body), `id="root"`) {
		t.Errorf("GET / is not the shell: %s", root.body)
	}
	if root.header.Get("Content-Security-Policy") == "" {
		t.Error("the page carries no content security policy")
	}
	// The page needs no session: it is the shell that asks for one. It carries
	// no credential, no cookie and no CSRF token of its own.
	if len(root.header.Values("Set-Cookie")) > 0 {
		t.Error("serving the page set a cookie")
	}
	if strings.Contains(string(root.body), "csrf") {
		t.Errorf("the shell contains a CSRF token: %s", root.body)
	}

	asset := h.do(http.MethodGet, "/assets/index-abc123.js", nil, nil)
	if asset.status != http.StatusOK {
		t.Fatalf("GET asset: status=%d", asset.status)
	}
	if ct := asset.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("asset content type %q", ct)
	}
	if cc := asset.header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("hashed asset cache control %q", cc)
	}

	// A browser route resolved by the single page app gets the shell.
	route := h.do(http.MethodGet, "/tasks/task-9?session=ses-a", nil, nil)
	if route.status != http.StatusOK || !strings.Contains(string(route.body), `id="root"`) {
		t.Errorf("GET a client route: status=%d body=%s", route.status, route.body)
	}

	// A path that names an asset but has none is a 404, not the shell.
	missing := h.do(http.MethodGet, "/assets/index-nope.js", nil, nil)
	if missing.status != http.StatusNotFound {
		t.Errorf("GET a missing asset: status=%d want 404", missing.status)
	}
}

// TestPageIsBehindTheSameHostAndOriginRulesAsTheAPI is the security half of
// "同源": the page is reachable only through the same Host check, and mounting
// it changes nothing about the API's own boundaries.
func TestPageIsBehindTheSameHostAndOriginRulesAsTheAPI(t *testing.T) {
	h := newWebHarness(t)

	// DNS rebinding: a hostile name that resolves to loopback is refused before
	// any HTML goes out.
	if resp := h.do(http.MethodGet, "/", nil, map[string]string{"Host": "evil.example"}); resp.status != http.StatusForbidden {
		t.Errorf("GET / with a foreign Host: status=%d want 403", resp.status)
	}
	// Same for an asset: the page handler is not a hole in the Host check.
	if resp := h.do(http.MethodGet, "/assets/index-abc123.js", nil, map[string]string{"Host": "evil.example"}); resp.status != http.StatusForbidden {
		t.Errorf("GET asset with a foreign Host: status=%d want 403", resp.status)
	}

	// The API is unchanged by the page being mounted: no session, no answer.
	for _, path := range []string{"/api/v1/session", "/api/v1/projects", "/api/v1/inbox", "/api/v1/terminal-sessions"} {
		resp := h.do(http.MethodGet, path, nil, nil)
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeUnauthenticated {
			t.Errorf("GET %s: status=%d code=%q, want 401/%s", path, resp.status, resp.errorCode(), httpapi.CodeUnauthenticated)
		}
		if !resp.isJSON() {
			t.Errorf("GET %s did not answer JSON", path)
		}
	}
	// A write without a session, Origin or CSRF is refused exactly as before.
	if resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "nope"}, nil); resp.status != http.StatusUnauthorized {
		t.Errorf("POST /api/v1/projects without a session: status=%d want 401", resp.status)
	}
	csrf := h.mustBootstrap()
	crossSite := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "nope"},
		map[string]string{"Origin": "http://evil.example", httpapi.CSRFHeader: csrf, httpapi.IdempotencyHeader: "web-1"})
	if crossSite.status != http.StatusForbidden || crossSite.errorCode() != httpapi.CodeOriginNotAllowed {
		t.Errorf("cross site write with the page mounted: status=%d code=%q", crossSite.status, crossSite.errorCode())
	}
	noCSRF := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "nope"},
		map[string]string{"Origin": h.origin, httpapi.IdempotencyHeader: "web-2"})
	if noCSRF.status != http.StatusForbidden || noCSRF.errorCode() != httpapi.CodeCSRFRequired {
		t.Errorf("write without CSRF with the page mounted: status=%d code=%q", noCSRF.status, noCSRF.errorCode())
	}
}

// TestAPIPathsNeverReachThePage is the boundary between the two: an endpoint
// that does not exist is a JSON 404 from the router, never the app shell, so a
// mistyped API call cannot be answered with HTML.
func TestAPIPathsNeverReachThePage(t *testing.T) {
	h := newWebHarness(t)
	for _, path := range []string{"/api/v1/nope", "/api/v1", "/api/", "/api/v2/projects", "/api/anything"} {
		resp := h.do(http.MethodGet, path, nil, nil)
		if !resp.isJSON() {
			t.Errorf("GET %s answered %q, not JSON", path, resp.body)
		}
		if strings.Contains(string(resp.body), `id="root"`) {
			t.Errorf("GET %s answered the app shell", path)
		}
		if resp.errorCode() != httpapi.CodeNotFound {
			t.Errorf("GET %s: code=%q want %s", path, resp.errorCode(), httpapi.CodeNotFound)
		}
	}
	// An unsupported method on the page path is a 405, not a 404 or the shell.
	if resp := h.do(http.MethodPost, "/", map[string]string{"name": "x"}, nil); resp.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status=%d want 405", resp.status)
	}
}

// TestPageMountDoesNotWeakenTheStreamGate is the WebSocket half of "保留 WS
// 安全": the ticket handshake still needs the session cookie that owns the
// ticket, and the page being served from the same origin grants nothing.
func TestPageMountDoesNotWeakenTheStreamGate(t *testing.T) {
	h := newWebHarness(t)
	csrf := h.mustBootstrap()
	ticket := h.issueTicket(csrf)

	// No cookie: the ticket alone is not enough, exactly as before. Serving the
	// page from the same origin grants nothing here.
	if status, body := h.dialRawWS(ticket, "", []string{h.origin}); status != http.StatusUnauthorized {
		t.Errorf("handshake without the session cookie: status=%d body=%s, want 401", status, body)
	}
	// A refused handshake does not burn the ticket, so its owner still gets
	// exactly one stream out of it and the replay after that is refused.
	conn, _, err := h.dialEvents(ticket)
	if err != nil {
		t.Fatalf("the ticket was burned by a refused handshake: %v", err)
	}
	conn.CloseNow()
	if status, _ := h.dialEventsWS(ticket); status != http.StatusUnauthorized {
		t.Errorf("replayed ticket: status=%d want 401", status)
	}
}

// TestTraversalIsRefusedThroughTheWholeStack: the mux cleans and redirects, and
// the page handler refuses; neither reaches a file outside the tree, and the
// data directory the service is running on is never served.
func TestTraversalIsRefusedThroughTheWholeStack(t *testing.T) {
	h := newWebHarness(t)
	for _, path := range []string{
		"/../luwu.db",
		"/assets/../../luwu.db",
		"/%2e%2e/luwu.db",
		"/..%2f..%2fluwu.db",
		"/assets/index-abc123.js/../../luwu.db",
	} {
		resp := h.do(http.MethodGet, path, nil, nil)
		if strings.Contains(string(resp.body), "SQLite format") {
			t.Errorf("GET %s served the control database", path)
		}
		if resp.status == http.StatusOK && strings.Contains(string(resp.body), "luwu") {
			t.Errorf("GET %s was served: %s", path, resp.body)
		}
	}
	// The control database is a real file next to the process; if the assertion
	// above were blind, this would still be true.
	if resp := h.do(http.MethodGet, "/luwu.db", nil, nil); resp.status == http.StatusOK {
		t.Errorf("GET /luwu.db: status=200, the data directory is being served")
	}
}

// TestNoFrontendArtifactsStillServesTheAPIs is the default build's guarantee:
// with no embedded artifacts the page path answers 503 with the build command,
// and every API endpoint keeps working — which is what lets the Go tests run
// without a Node toolchain.
func TestNoFrontendArtifactsStillServesTheAPIs(t *testing.T) {
	h := newHarness(t, nil) // no Web injected: the build's own handler is used
	page := h.do(http.MethodGet, "/", nil, nil)
	switch page.status {
	case http.StatusOK:
		// A `-tags webui` build with artifacts present.
		if !strings.Contains(string(page.body), `id="root"`) {
			t.Errorf("GET /: not the shell: %s", page.body)
		}
	case http.StatusServiceUnavailable:
		if !strings.Contains(string(page.body), "webui") {
			t.Errorf("the answer does not say how to build the page: %s", page.body)
		}
	default:
		t.Errorf("GET /: status=%d, want 200 or 503", page.status)
	}
	csrf := h.mustBootstrap()
	if created := h.createProject(csrf, "no-webui-key", "api-only"); created.status != http.StatusCreated {
		t.Errorf("the API stopped working without frontend artifacts: status=%d body=%s", created.status, created.body)
	}
}
