package httpapi

import "net/http"

// handleWeb serves the built React page and its static assets on the API's own
// origin. Same origin is the point: the page carries no credential of its own,
// it talks to /api/v1 with the HttpOnly session cookie the browser already
// holds, and every write still goes through the Origin, CSRF and idempotency
// chain. Nothing here authenticates or authorises anything.
//
// The Host check that guards the API guards this too — the middleware wraps the
// whole mux — so a page served to a DNS rebinding host is refused before a
// single byte of HTML goes out. The router keeps the API boundary separate:
// handlers for /api/v1/ and /api/ are registered, so a request that looks like
// an API call never reaches this. The web package refuses such a path as well,
// because the handler is also reachable on its own (see web/serve.go).
func (s *Server) handleWeb(w http.ResponseWriter, r *http.Request) {
	s.deps.Web.ServeHTTP(w, r)
}
