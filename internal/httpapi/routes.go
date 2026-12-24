package httpapi

import "net/http"

// routes registers every endpoint of the v1 API. All paths live under /api/v1
// and every state changing route authenticates the session, checks Origin and
// CSRF, then runs its idempotent body.
func (s *Server) routes(rt *router) {
	rt.handle("GET /api/v1/health", s.handleHealth)

	// Session lifecycle. These are authentication plumbing, not business
	// actions, so they are exempt from Idempotency-Key.
	rt.handle("POST /api/v1/session/bootstrap", s.handleBootstrap)
	rt.handle("GET /api/v1/session", s.handleSessionInfo)
	rt.handle("POST /api/v1/session/rotate", s.handleSessionRotate)
	rt.handle("DELETE /api/v1/session", s.handleSessionLogout)

	// Business objects.
	rt.handle("GET /api/v1/projects", s.handleListProjects)
	rt.handle("POST /api/v1/projects", s.handleCreateProject)
	rt.handle("GET /api/v1/projects/{id}", s.handleGetProject)
	rt.handle("PATCH /api/v1/projects/{id}", s.handleRenameProject)
	rt.handle("GET /api/v1/projects/{id}/repositories", s.handleListRepositories)
	rt.handle("POST /api/v1/projects/{id}/repositories", s.handleCreateRepository)

	// Event stream and its single use WebSocket ticket.
	rt.handle("GET /api/v1/events", s.handleEvents)
	rt.handle("POST /api/v1/streams/tickets", s.handleIssueTicket)
	rt.handle("GET /api/v1/events/ws", s.handleEventsWS)

	// Recovery mode exit.
	rt.handle("POST /api/v1/control/activation", s.handleActivate)

	// Anything else under the API prefix gets the unified error envelope.
	rt.mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, newError(http.StatusNotFound, CodeNotFound, "接口不存在"))
	})
}
