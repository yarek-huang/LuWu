package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// TestBootstrapCredentialIsSingleUse covers criterion 2: the credential from
// the trusted terminal can be exchanged exactly once.
func TestBootstrapCredentialIsSingleUse(t *testing.T) {
	h := newHarness(t, nil)

	resp, csrf := h.bootstrap(h.bootCred)
	if resp.status != http.StatusOK {
		t.Fatalf("first bootstrap: status=%d body=%s", resp.status, resp.body)
	}
	if csrf == "" {
		t.Fatal("first bootstrap returned no CSRF token")
	}
	cookies := resp.header.Values("Set-Cookie")
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	for _, want := range []string{"HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("session cookie missing %q: %s", want, cookie)
		}
	}
	if strings.Contains(cookie, "Secure") {
		t.Log("note: loopback HTTP cookie is not marked Secure by design")
	}

	// Second exchange with the same credential must fail and must not hand out
	// another session.
	resp2, csrf2 := h.bootstrap(h.bootCred)
	if resp2.status != http.StatusUnauthorized {
		t.Fatalf("reused bootstrap credential: status=%d want 401 body=%s", resp2.status, resp2.body)
	}
	if got := resp2.errorCode(); got != httpapi.CodeBootstrapTokenRejected {
		t.Errorf("reused credential error code = %q, want %q", got, httpapi.CodeBootstrapTokenRejected)
	}
	if csrf2 != "" {
		t.Error("reused bootstrap credential returned a CSRF token")
	}
	if len(resp2.header.Values("Set-Cookie")) != 0 {
		t.Error("reused bootstrap credential set a cookie")
	}

	// An unknown credential is refused the same way (no oracle).
	resp3, _ := h.bootstrap("not-a-real-credential")
	if resp3.status != http.StatusUnauthorized {
		t.Errorf("unknown credential: status=%d want 401", resp3.status)
	}
}

// TestBootstrapCredentialIsSingleUseUnderConcurrency fires many exchanges at
// once: exactly one may win.
func TestBootstrapCredentialIsSingleUseUnderConcurrency(t *testing.T) {
	h := newHarness(t, nil)
	credential, err := h.ctrl.IssueBootstrapToken(context.Background())
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}

	const attempts = 12
	statuses := make([]int, attempts)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			client := &http.Client{Timeout: 10 * time.Second}
			req, err := http.NewRequest(http.MethodPost, h.baseURL+"/api/v1/session/bootstrap",
				strings.NewReader(`{"token":"`+credential+`"}`))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", h.origin)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			statuses[i] = resp.StatusCode
		}(i)
	}
	close(start)
	wg.Wait()

	ok, denied := 0, 0
	for _, status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusUnauthorized:
			denied++
		}
	}
	if ok != 1 {
		t.Errorf("concurrent bootstrap successes = %d, want exactly 1 (statuses=%v)", ok, statuses)
	}
	if denied != attempts-1 {
		t.Errorf("concurrent bootstrap rejections = %d, want %d (statuses=%v)", denied, attempts-1, statuses)
	}
}

// TestUnauthenticatedRequestsAreRejected makes sure no business endpoint or
// stream answers without a session.
func TestUnauthenticatedRequestsAreRejected(t *testing.T) {
	h := newHarness(t, nil)

	cases := []struct {
		method, path string
		body         any
		want         int
		code         string
	}{
		{http.MethodGet, "/api/v1/projects", nil, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
		{http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
		{http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
		{http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"}, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
		{http.MethodGet, "/api/v1/events", nil, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
		{http.MethodPost, "/api/v1/control/activation", map[string]any{"confirm": true}, http.StatusUnauthorized, httpapi.CodeUnauthenticated},
	}
	for _, tc := range cases {
		resp := h.do(tc.method, tc.path, tc.body, h.writeHeaders("", "key-1"))
		if resp.status != tc.want {
			t.Errorf("%s %s: status=%d want %d body=%s", tc.method, tc.path, resp.status, tc.want, resp.body)
		}
		if got := resp.errorCode(); got != tc.code {
			t.Errorf("%s %s: code=%q want %q", tc.method, tc.path, got, tc.code)
		}
	}

	// A forged cookie is not a session.
	resp := h.do(http.MethodGet, "/api/v1/projects", nil,
		map[string]string{"Cookie": httpapi.CookieName + "=forged-value"})
	if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeSessionInvalid {
		t.Errorf("forged cookie: status=%d code=%q", resp.status, resp.errorCode())
	}
}

// TestWrongOriginIsRejected covers the exact Origin rule, including the DNS
// rebinding case where a hostile Host reaches the loopback port.
func TestWrongOriginIsRejected(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	t.Run("cross site origin", func(t *testing.T) {
		headers := h.writeHeaders(csrf, "key-origin-1")
		headers["Origin"] = "http://evil.example"
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("cross site origin: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

	t.Run("same site different port", func(t *testing.T) {
		headers := h.writeHeaders(csrf, "key-origin-2")
		headers["Origin"] = "http://127.0.0.1:1"
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("different port origin: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

	t.Run("missing origin", func(t *testing.T) {
		headers := h.writeHeaders(csrf, "key-origin-3")
		delete(headers, "Origin")
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginRequired {
			t.Fatalf("missing origin: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

	t.Run("null origin", func(t *testing.T) {
		headers := h.writeHeaders(csrf, "key-origin-4")
		headers["Origin"] = "null"
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("null origin: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

	t.Run("wrong scheme", func(t *testing.T) {
		// This listener is plain http on loopback, so an https page is a
		// different origin even with the same host and port.
		headers := h.writeHeaders(csrf, "key-origin-5")
		headers["Origin"] = "https://" + strings.TrimPrefix(h.origin, "http://")
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("https origin on an http listener: status=%d code=%q body=%s",
				resp.status, resp.errorCode(), resp.body)
		}
	})

	t.Run("repeated origin", func(t *testing.T) {
		// Two Origin values are ambiguous: a proxy, a middleware and the
		// handler can each read a different one.
		header := http.Header{}
		header.Set(httpapi.CSRFHeader, csrf)
		header.Set(httpapi.IdempotencyHeader, "key-origin-6")
		header.Add("Origin", h.origin)
		header.Add("Origin", h.origin)
		resp := h.doHeaders(nil, http.MethodPost, "/api/v1/projects", `{"name":"x"}`, header)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("repeated origin: status=%d code=%q body=%s", resp.status, resp.errorCode(), resp.body)
		}
		if count, _ := resp.errorField("origin_count").(float64); count != 2 {
			t.Errorf("repeated origin reports origin_count = %v, want 2", resp.errorField("origin_count"))
		}
	})

	t.Run("origin with a path", func(t *testing.T) {
		headers := h.writeHeaders(csrf, "key-origin-7")
		headers["Origin"] = h.origin + "/projects"
		resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("origin with a path: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

	t.Run("non loopback host", func(t *testing.T) {
		// DNS rebinding: the attacker's name resolves to 127.0.0.1, so the
		// Host header carries the attacker's domain.
		headers := h.writeHeaders(csrf, "key-host-1")
		headers["Host"] = "evil.example"
		resp := h.do(http.MethodGet, "/api/v1/projects", nil, headers)
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeHostNotAllowed {
			t.Fatalf("non loopback host: status=%d code=%q body=%s", resp.status, resp.errorCode(), resp.body)
		}
	})

	t.Run("bootstrap from foreign origin", func(t *testing.T) {
		credential, err := h.ctrl.IssueBootstrapToken(context.Background())
		if err != nil {
			t.Fatalf("issue credential: %v", err)
		}
		resp := h.do(http.MethodPost, "/api/v1/session/bootstrap",
			map[string]string{"token": credential},
			map[string]string{"Origin": "http://evil.example"})
		if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeOriginNotAllowed {
			t.Fatalf("bootstrap from foreign origin: status=%d code=%q", resp.status, resp.errorCode())
		}
		// The credential was not consumed by the refused attempt.
		good, _ := h.bootstrap(credential)
		if good.status != http.StatusOK {
			t.Errorf("credential unusable after a refused origin: status=%d", good.status)
		}
	})

	// Nothing above may have created a project.
	resp := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", resp.status, resp.body)
	}
	if projects, _ := resp.data()["projects"].([]any); len(projects) != 0 {
		t.Errorf("a rejected request created %d projects", len(projects))
	}
}

// TestCSRFIsRequiredAndBoundToTheSession covers the CSRF rule of §6.4.
func TestCSRFIsRequiredAndBoundToTheSession(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	missing := h.writeHeaders("", "key-csrf-1")
	resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, missing)
	if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeCSRFRequired {
		t.Fatalf("missing CSRF: status=%d code=%q", resp.status, resp.errorCode())
	}

	wrong := h.writeHeaders("not-the-token", "key-csrf-2")
	resp = h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, wrong)
	if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeCSRFInvalid {
		t.Fatalf("wrong CSRF: status=%d code=%q", resp.status, resp.errorCode())
	}

	// A CSRF token from another session must not work, even with a valid
	// cookie of the first session.
	credential, err := h.ctrl.IssueBootstrapToken(context.Background())
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}
	other := &http.Client{Timeout: 10 * time.Second}
	body := strings.NewReader(`{"token":"` + credential + `"}`)
	req, _ := http.NewRequest(http.MethodPost, h.baseURL+"/api/v1/session/bootstrap", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", h.origin)
	otherResp, err := other.Do(req)
	if err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	defer otherResp.Body.Close()
	var decoded struct {
		Data struct {
			CSRFToken string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(otherResp.Body).Decode(&decoded); err != nil {
		t.Fatalf("decode second bootstrap: %v", err)
	}
	foreign := h.writeHeaders(decoded.Data.CSRFToken, "key-csrf-3")
	resp = h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, foreign)
	if resp.status != http.StatusForbidden || resp.errorCode() != httpapi.CodeCSRFInvalid {
		t.Fatalf("foreign CSRF token: status=%d code=%q", resp.status, resp.errorCode())
	}

	// With the right pair the same request works.
	good := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "x"}, h.writeHeaders(csrf, "key-csrf-4"))
	if good.status != http.StatusCreated {
		t.Fatalf("valid request: status=%d body=%s", good.status, good.body)
	}
}

// TestStaleSessionIsRejected covers rotated, logged out, expired and idle
// sessions, plus tickets of a revoked session.
func TestStaleSessionIsRejected(t *testing.T) {
	t.Run("rotated session", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()

		resp := h.do(http.MethodPost, "/api/v1/session/rotate", nil, h.writeHeaders(csrf, ""))
		if resp.status != http.StatusOK {
			t.Fatalf("rotate: status=%d body=%s", resp.status, resp.body)
		}
		newCSRF, _ := resp.data()["csrf_token"].(string)
		if newCSRF == "" || newCSRF == csrf {
			t.Fatal("rotate did not issue a new CSRF token")
		}

		// The old cookie value must be dead even though it is still a valid
		// lookup key in the database.
		oldCookie := h.previousCookie()
		if oldCookie == "" {
			t.Fatal("harness did not record the previous cookie")
		}
		stale := h.do(http.MethodGet, "/api/v1/projects", nil, map[string]string{"Cookie": httpapi.CookieName + "=" + oldCookie})
		if stale.status != http.StatusUnauthorized || stale.errorCode() != httpapi.CodeSessionInvalid {
			t.Fatalf("old session after rotate: status=%d code=%q", stale.status, stale.errorCode())
		}
		// The new cookie works.
		fresh := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
		if fresh.status != http.StatusOK {
			t.Fatalf("new session: status=%d body=%s", fresh.status, fresh.body)
		}
	})

	t.Run("logged out session and its tickets", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		cookie := h.currentCookie()

		ticket := h.issueTicket(csrf)
		resp := h.do(http.MethodDelete, "/api/v1/session", nil, h.writeHeaders(csrf, ""))
		if resp.status != http.StatusOK {
			t.Fatalf("logout: status=%d body=%s", resp.status, resp.body)
		}

		stale := h.do(http.MethodGet, "/api/v1/projects", nil, map[string]string{"Cookie": httpapi.CookieName + "=" + cookie})
		if stale.status != http.StatusUnauthorized || stale.errorCode() != httpapi.CodeSessionInvalid {
			t.Fatalf("session after logout: status=%d code=%q", stale.status, stale.errorCode())
		}
		// The ticket issued before the logout is dead as well.
		status, _ := h.dialEventsWS(ticket)
		if status != http.StatusUnauthorized {
			t.Errorf("ticket of a logged out session: status=%d want 401", status)
		}
	})

	t.Run("expired session", func(t *testing.T) {
		h := newHarness(t, func(c *controlConfig) {
			c.SessionTTL = 5 * time.Minute
			c.IdleTTL = time.Hour
		})
		csrf := h.mustBootstrap()
		if resp := h.do(http.MethodGet, "/api/v1/projects", nil, nil); resp.status != http.StatusOK {
			t.Fatalf("before expiry: status=%d", resp.status)
		}
		h.clock.Advance(6 * time.Minute)
		resp := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeSessionExpired {
			t.Fatalf("after expiry: status=%d code=%q", resp.status, resp.errorCode())
		}
		_ = csrf
	})

	t.Run("idle session", func(t *testing.T) {
		h := newHarness(t, func(c *controlConfig) {
			c.SessionTTL = 24 * time.Hour
			c.IdleTTL = 3 * time.Minute
		})
		h.mustBootstrap()
		h.clock.Advance(4 * time.Minute)
		resp := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeSessionExpired {
			t.Fatalf("idle session: status=%d code=%q", resp.status, resp.errorCode())
		}
	})

}

// TestWSTicketIsSingleUse covers the ticketing rules: a short lived ticket
// works once, a duplicate is refused, and Origin is checked again.
func TestWSTicketIsSingleUse(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	// A business event so the stream has something to deliver.
	if resp := h.createProject(csrf, "key-ws-1", "streamed"); resp.status != http.StatusCreated {
		t.Fatalf("seed project: status=%d body=%s", resp.status, resp.body)
	}

	ticket := h.issueTicket(csrf)
	if ticket == "" {
		t.Fatal("no ticket issued")
	}

	conn, resp, err := h.dialEvents(ticket)
	if err != nil {
		t.Fatalf("first handshake: %v (response=%v)", err, resp)
	}
	defer conn.CloseNow()

	// The stream announces readiness and then delivers the backlog.
	msg := readStreamMessage(t, conn)
	if msg.Type != "ready" {
		t.Fatalf("first message type = %q, want ready", msg.Type)
	}
	event := readStreamMessage(t, conn)
	if event.Type != "event" || event.Event == nil || event.Event.Kind != "project.created" {
		t.Fatalf("expected the seeded business event, got %+v", event)
	}

	// Reusing the same ticket must fail before the upgrade.
	status, body := h.dialEventsWS(ticket)
	if status != http.StatusUnauthorized {
		t.Fatalf("duplicate ticket: status=%d want 401 body=%s", status, body)
	}
	if !strings.Contains(body, httpapi.CodeTicketRejected) {
		t.Errorf("duplicate ticket error code missing in %s", body)
	}

	// An expired ticket is refused too.
	expired := h.issueTicket(csrf)
	h.clock.Advance(31 * time.Second)
	if status, _ := h.dialEventsWS(expired); status != http.StatusUnauthorized {
		t.Errorf("expired ticket: status=%d want 401", status)
	}

	// Unknown ticket, missing Origin and foreign Origin are all refused.
	if status, _ := h.dialEventsWS("forged-ticket-value"); status != http.StatusUnauthorized {
		t.Errorf("unknown ticket: status=%d want 401", status)
	}
	fresh := h.issueTicket(csrf)
	status, body = h.dialEventsWSOptions(fresh, "")
	if status != http.StatusForbidden || !strings.Contains(body, httpapi.CodeOriginRequired) {
		t.Errorf("missing Origin on WS: status=%d body=%s", status, body)
	}
	status, body = h.dialEventsWSOptions(fresh, "http://evil.example")
	if status != http.StatusForbidden || !strings.Contains(body, httpapi.CodeOriginNotAllowed) {
		t.Errorf("foreign Origin on WS: status=%d body=%s", status, body)
	}
	// The refused handshakes must not have consumed the ticket: a legitimate
	// handshake still works.
	conn2, resp2, err := h.dialEvents(fresh)
	if err != nil {
		t.Fatalf("handshake after refused origins: %v (response=%v)", err, resp2)
	}
	conn2.CloseNow()

	// A terminal ticket is bound to a session of a terminal source. This build
	// wires no source, so the request is refused outright rather than handing
	// out a ticket for a terminal that does not exist (#20 changed this from
	// "needs a Run" to "no terminal runtime wired", which is the same refusal
	// seen from the ticket endpoint).
	ticketResp := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "terminal"},
		h.writeHeaders(csrf, "key-ws-terminal"))
	if ticketResp.status != http.StatusServiceUnavailable || ticketResp.errorCode() != httpapi.CodeTerminalUnavailable {
		t.Errorf("terminal ticket: status=%d code=%q", ticketResp.status, ticketResp.errorCode())
	}
}

// streamMessage mirrors the browser protocol message of the event stream.
type streamMessage struct {
	Type   string       `json:"type"`
	Seq    int64        `json:"seq,omitempty"`
	Cursor int64        `json:"cursor,omitempty"`
	Event  *streamEvent `json:"event,omitempty"`
}

// streamEvent mirrors one delivered business event.
type streamEvent struct {
	Seq       int64          `json:"seq"`
	Kind      string         `json:"kind"`
	ObjectID  *string        `json:"object_id"`
	Payload   map[string]any `json:"payload"`
	CreatedAt int64          `json:"created_at"`
}

// readStreamMessage reads one JSON message from the event stream.
func readStreamMessage(t *testing.T, conn *websocket.Conn) streamMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read stream message: %v", err)
	}
	var msg streamMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("decode stream message: %v (%s)", err, data)
	}
	return msg
}

// TestAuditTrailAndLogsContainNoCredentials is the "日志无凭据" criterion: a
// full happy path plus a series of refusals must leave no credential in the
// structured log or in the audit table.
func TestAuditTrailAndLogsContainNoCredentials(t *testing.T) {
	h := newHarness(t, nil)

	bootstrapResp, csrf := h.bootstrap(h.bootCred)
	if bootstrapResp.status != http.StatusOK {
		t.Fatalf("bootstrap: status=%d", bootstrapResp.status)
	}
	sessionCookie := h.currentCookie()
	if sessionCookie == "" {
		t.Fatal("no session cookie recorded")
	}

	created := h.createProject(csrf, "key-log-1", "secret-free")
	if created.status != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.status, created.body)
	}
	projectID(t, created)

	// A few refused requests, including ones that carry credentials.
	badHeaders := h.writeHeaders("wrong-csrf", "key-log-2")
	badHeaders["Origin"] = "http://evil.example"
	h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "nope"}, badHeaders)
	h.do(http.MethodPost, "/api/v1/session/bootstrap", map[string]string{"token": h.bootCred},
		map[string]string{"Origin": h.origin})

	ticket := h.issueTicket(csrf)
	conn, resp, err := h.dialEvents(ticket)
	if err != nil {
		t.Fatalf("ws handshake: %v (resp=%v)", err, resp)
	}
	conn.CloseNow()
	h.dialEventsWS(ticket) // duplicate ticket: logged as a 401

	secrets := map[string]string{
		"引导凭据":      h.bootCred,
		"会话 Cookie": sessionCookie,
		"CSRF 令牌":   csrf,
		"WS ticket": ticket,
	}
	logs := h.logBuf.String()
	if logs == "" {
		t.Fatal("no log output captured; the log assertion would be blind")
	}
	for name, secret := range secrets {
		if secret == "" {
			t.Errorf("%s is empty, cannot verify", name)
			continue
		}
		if strings.Contains(logs, secret) {
			t.Errorf("structured log leaks %s", name)
		}
	}
	for _, key := range []string{`"cookie"`, `"authorization"`, `"ticket"`, `"csrf_token"`, `"token"`} {
		if strings.Contains(strings.ToLower(logs), key) {
			t.Errorf("structured log contains a credential field %s", key)
		}
	}
	// The access log must not contain the raw query either (the ticket
	// travels in `?ticket=`).
	if strings.Contains(logs, "ticket=") {
		t.Error("structured log contains a query string with a ticket")
	}

	// The audit trail is queryable and equally clean.
	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "", 200)
	if err != nil {
		t.Fatalf("read audit events: %v", err)
	}
	if len(records) == 0 {
		t.Fatal("no audit records; the audit assertion would be blind")
	}
	actions := map[string]bool{}
	for _, rec := range records {
		actions[rec.Action] = true
		for name, secret := range secrets {
			if strings.Contains(rec.Summary, secret) {
				t.Errorf("audit summary for %s leaks %s", rec.Action, name)
			}
		}
	}
	for _, want := range []string{
		audit.ActionInstallCreated,
		audit.ActionSessionBootstrap,
		audit.ActionProjectCreate,
		audit.ActionTicketIssue,
	} {
		if !actions[want] {
			t.Errorf("audit trail is missing %s", want)
		}
	}
}
