package httpapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// sessionID reads the current session id from the session endpoint.
func (h *harness) sessionID() string {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/session", nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("session info: status=%d body=%s", resp.status, resp.body)
	}
	id, _ := resp.data()["session_id"].(string)
	if id == "" {
		h.t.Fatalf("session info returned no session_id: %s", resp.body)
	}
	return id
}

// unconsumedTicketCount counts tickets that have not been burned yet, so a test
// can prove that a refused handshake left the ticket alone.
func (h *harness) unconsumedTicketCount() int {
	h.t.Helper()
	var n int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT count(*) FROM ws_tickets WHERE consumed_at IS NULL`).Scan(&n); err != nil {
		h.t.Fatalf("count tickets: %v", err)
	}
	return n
}

// expectStreamClosed reads until the server closes the stream. An event
// delivered after the session died fails the test: the stream must stop
// sending before it stops talking.
func expectStreamClosed(t *testing.T, conn *websocket.Conn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var msg streamMessage
		if jErr := json.Unmarshal(data, &msg); jErr != nil {
			t.Fatalf("decode stream message: %v (%s)", jErr, data)
		}
		if msg.Type == "event" {
			t.Fatalf("stream delivered an event after its session ended: %s", data)
		}
	}
}

// assertPolicyClose requires the stream to end with a policy violation, which
// is how the service tells the browser the session is gone.
func assertPolicyClose(t *testing.T, err error) {
	t.Helper()
	if got := websocket.CloseStatus(err); got != websocket.StatusPolicyViolation {
		t.Fatalf("stream close status = %v (err=%v), want %v",
			got, err, websocket.StatusPolicyViolation)
	}
}

// TestWSHandshakeRequiresTheOwningSessionCookie is the counter example of the
// review: the ticket in the URL is only half of the handshake. A ticket on its
// own must never open a stream, and a refusal must never burn the ticket.
func TestWSHandshakeRequiresTheOwningSessionCookie(t *testing.T) {
	t.Run("no cookie at all", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		ticket := h.issueTicket(csrf)

		status, body := h.dialRawWS(ticket, "", []string{h.origin})
		if status != http.StatusUnauthorized {
			t.Fatalf("handshake without a cookie: status=%d want 401 body=%s", status, body)
		}
		if !strings.Contains(body, httpapi.CodeUnauthenticated) {
			t.Errorf("cookie-less handshake code missing in %s", body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("unconsumed tickets after a refused handshake = %d, want 1", n)
		}
		// The refusal left the ticket usable by its owner.
		conn, resp, err := h.dialEvents(ticket)
		if err != nil {
			t.Fatalf("owner handshake after a cookie-less attempt: %v (resp=%v)", err, resp)
		}
		defer conn.CloseNow()
		if msg := readStreamMessage(t, conn); msg.Type != "ready" {
			t.Fatalf("first message = %q, want ready", msg.Type)
		}
	})

	t.Run("forged cookie", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		ticket := h.issueTicket(csrf)

		status, body := h.dialRawWS(ticket, "not-a-session", []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, httpapi.CodeSessionInvalid) {
			t.Fatalf("handshake with a forged cookie: status=%d body=%s", status, body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("unconsumed tickets after a refused handshake = %d, want 1", n)
		}
	})

	t.Run("foreign session cookie", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		other := h.newSession(t)
		ticket := h.issueTicket(csrf)

		// A live session of the same actor is still the wrong session: the
		// ticket was issued to the first one.
		status, body := h.dialRawWS(ticket, other.cookie, []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, httpapi.CodeSessionInvalid) {
			t.Fatalf("foreign session handshake: status=%d body=%s", status, body)
		}
		if !strings.Contains(body, "session_mismatch") {
			t.Errorf("rejection reason missing in %s", body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("unconsumed tickets after a refused handshake = %d, want 1", n)
		}
		// The owner is unaffected by the failed attempt.
		conn, resp, err := h.dialEvents(ticket)
		if err != nil {
			t.Fatalf("owner handshake after a foreign attempt: %v (resp=%v)", err, resp)
		}
		conn.CloseNow()

		// And the mirror image: the second session's own ticket is refused when
		// it is presented with the first session's cookie.
		ownTicket, _ := h.issueTicketAs(other.client, other.csrf, "key-other-ticket")["ticket"].(string)
		if ownTicket == "" {
			t.Fatal("second session got no ticket")
		}
		status, body = h.dialRawWS(ownTicket, h.currentCookie(), []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, "session_mismatch") {
			t.Fatalf("second session ticket with the first session cookie: status=%d body=%s", status, body)
		}
	})
}

// TestWSHandshakeRefusesDeadSessions covers the session rules at handshake
// time: rotation, logout and an idle window all make the ticket worthless even
// while the ticket itself is still unexpired.
func TestWSHandshakeRefusesDeadSessions(t *testing.T) {
	t.Run("rotated session", func(t *testing.T) {
		h := newHarness(t, nil)
		oldCSRF := h.mustBootstrap()
		oldCookie := h.currentCookie()

		rotate := h.do(http.MethodPost, "/api/v1/session/rotate", nil, h.writeHeaders(oldCSRF, ""))
		if rotate.status != http.StatusOK {
			t.Fatalf("rotate: status=%d body=%s", rotate.status, rotate.body)
		}
		newCSRF, _ := rotate.data()["csrf_token"].(string)

		// A fresh ticket for the live session, presented with the cookie that
		// rotation retired.
		ticket := h.issueTicket(newCSRF)
		status, body := h.dialRawWS(ticket, oldCookie, []string{h.origin})
		if status != http.StatusUnauthorized {
			t.Fatalf("handshake with a rotated-out cookie: status=%d want 401 body=%s", status, body)
		}
		// With the live cookie the same ticket still works.
		conn, resp, err := h.dialEvents(ticket)
		if err != nil {
			t.Fatalf("handshake with the live cookie: %v (resp=%v)", err, resp)
		}
		conn.CloseNow()
	})

	t.Run("logged out session", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		cookie := h.currentCookie()
		ticket := h.issueTicket(csrf)

		if resp := h.do(http.MethodDelete, "/api/v1/session", nil, h.writeHeaders(csrf, "")); resp.status != http.StatusOK {
			t.Fatalf("logout: status=%d body=%s", resp.status, resp.body)
		}
		status, body := h.dialRawWS(ticket, cookie, []string{h.origin})
		if status != http.StatusUnauthorized {
			t.Fatalf("handshake after logout: status=%d want 401 body=%s", status, body)
		}
	})

	t.Run("revoked session leaves the ticket unburned", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		cookie := h.currentCookie()
		ticket := h.issueTicket(csrf)
		sessionID := h.sessionID()

		// Revoke the session on its own, the way a revocation that does not
		// cascade would look: the ticket row stays unconsumed.
		err := h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := h.ctrl.Store().RevokeSession(ctx, tx, sessionID, h.clock.Now().UnixMilli(), "test")
			return err
		})
		if err != nil {
			t.Fatalf("revoke session: %v", err)
		}

		status, body := h.dialRawWS(ticket, cookie, []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, httpapi.CodeSessionInvalid) {
			t.Fatalf("handshake with a revoked session: status=%d body=%s", status, body)
		}
		if !strings.Contains(body, "session_revoked") {
			t.Errorf("rejection reason missing in %s", body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("a refused handshake burned a ticket: unconsumed = %d, want 1", n)
		}
	})

	t.Run("idle session", func(t *testing.T) {
		h := newHarness(t, func(c *controlConfig) {
			c.SessionTTL = 24 * time.Hour
			c.IdleTTL = 3 * time.Minute
			// The ticket outlives the idle window, so only the session rule can
			// refuse this handshake.
			c.TicketTTL = 10 * time.Minute
		})
		csrf := h.mustBootstrap()
		ticket := h.issueTicket(csrf)

		h.clock.Advance(4 * time.Minute)
		status, body := h.dialRawWS(ticket, h.currentCookie(), []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, httpapi.CodeSessionExpired) {
			t.Fatalf("handshake with an idle session: status=%d body=%s", status, body)
		}
		if !strings.Contains(body, "session_idle") {
			t.Errorf("rejection reason missing in %s", body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("an idle refusal burned a ticket: unconsumed = %d, want 1", n)
		}
	})

	t.Run("session of a previous installation", func(t *testing.T) {
		// The restored copy is covered end to end in recovery_test.go; here the
		// cookie is simply valid for another installation's session row.
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		sessionID := h.sessionID()
		cookie := h.currentCookie()
		ticket := h.issueTicket(csrf)

		err := h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				`UPDATE browser_sessions SET installation_id = 'previous-installation' WHERE id = ?`, sessionID)
			return err
		})
		if err != nil {
			t.Fatalf("detach session from the installation: %v", err)
		}
		status, body := h.dialRawWS(ticket, cookie, []string{h.origin})
		if status != http.StatusUnauthorized || !strings.Contains(body, httpapi.CodeSessionInvalid) {
			t.Fatalf("handshake with a foreign installation session: status=%d body=%s", status, body)
		}
		if n := h.unconsumedTicketCount(); n != 1 {
			t.Errorf("unconsumed tickets = %d, want 1", n)
		}
	})
}

// TestWSHandshakeOriginRules covers the Origin rules at the stream gate: the
// scheme must be the one the service is listening on and the header must not
// be repeated. A refused handshake leaves the ticket intact.
func TestWSHandshakeOriginRules(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	ticket := h.issueTicket(csrf)
	cookie := h.currentCookie()
	httpsOrigin := "https://" + strings.TrimPrefix(h.origin, "http://")

	cases := []struct {
		name    string
		origins []string
		code    string
	}{
		{"missing origin", nil, httpapi.CodeOriginRequired},
		{"wrong scheme", []string{httpsOrigin}, httpapi.CodeOriginNotAllowed},
		{"repeated origin", []string{h.origin, h.origin}, httpapi.CodeOriginNotAllowed},
		{"two different origins", []string{h.origin, httpsOrigin}, httpapi.CodeOriginNotAllowed},
		{"foreign origin", []string{"http://evil.example"}, httpapi.CodeOriginNotAllowed},
	}
	for _, tc := range cases {
		status, body := h.dialRawWS(ticket, cookie, tc.origins)
		if status != http.StatusForbidden {
			t.Errorf("%s: status=%d want 403 body=%s", tc.name, status, body)
			continue
		}
		if !strings.Contains(body, tc.code) {
			t.Errorf("%s: code %q missing in %s", tc.name, tc.code, body)
		}
	}
	if n := h.unconsumedTicketCount(); n != 1 {
		t.Errorf("unconsumed tickets after refused origins = %d, want 1", n)
	}
	// The ticket survived every refused handshake.
	conn, resp, err := h.dialEvents(ticket)
	if err != nil {
		t.Fatalf("handshake after refused origins: %v (resp=%v)", err, resp)
	}
	conn.CloseNow()
}

// TestOpenStreamStopsWhenTheSessionDies covers the second half of the finding:
// a stream that is already open must stop delivering events promptly once the
// session behind it is gone.
func TestOpenStreamStopsWhenTheSessionDies(t *testing.T) {
	// newProjectAs creates a project with another session, which is how the
	// test produces a business event while the watched session is dead.
	newProjectAs := func(t *testing.T, h *harness, other *browserSession, key string) {
		t.Helper()
		header := http.Header{}
		header.Set("Origin", h.origin)
		header.Set("Content-Type", "application/json")
		header.Set(httpapi.CSRFHeader, other.csrf)
		header.Set(httpapi.IdempotencyHeader, key)
		resp := h.doHeaders(other.client, http.MethodPost, "/api/v1/projects",
			`{"name":"after the session died"}`, header)
		if resp.status != http.StatusCreated {
			t.Fatalf("second session create: status=%d body=%s", resp.status, resp.body)
		}
	}

	t.Run("logout", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		conn, resp, err := h.dialEvents(h.issueTicket(csrf))
		if err != nil {
			t.Fatalf("handshake: %v (resp=%v)", err, resp)
		}
		defer conn.CloseNow()
		if msg := readStreamMessage(t, conn); msg.Type != "ready" {
			t.Fatalf("first message = %q, want ready", msg.Type)
		}
		other := h.newSession(t)

		if res := h.do(http.MethodDelete, "/api/v1/session", nil, h.writeHeaders(csrf, "")); res.status != http.StatusOK {
			t.Fatalf("logout: status=%d body=%s", res.status, res.body)
		}
		newProjectAs(t, h, other, "key-stream-logout")
		assertPolicyClose(t, expectStreamClosed(t, conn))
	})

	t.Run("rotation", func(t *testing.T) {
		h := newHarness(t, nil)
		csrf := h.mustBootstrap()
		conn, resp, err := h.dialEvents(h.issueTicket(csrf))
		if err != nil {
			t.Fatalf("handshake: %v (resp=%v)", err, resp)
		}
		defer conn.CloseNow()
		if msg := readStreamMessage(t, conn); msg.Type != "ready" {
			t.Fatalf("first message = %q, want ready", msg.Type)
		}
		rotate := h.do(http.MethodPost, "/api/v1/session/rotate", nil, h.writeHeaders(csrf, ""))
		if rotate.status != http.StatusOK {
			t.Fatalf("rotate: status=%d body=%s", rotate.status, rotate.body)
		}
		newCSRF, _ := rotate.data()["csrf_token"].(string)
		newProjectAs(t, h, &browserSession{client: h.client, csrf: newCSRF}, "key-stream-rotate")
		assertPolicyClose(t, expectStreamClosed(t, conn))
	})

	t.Run("idle timeout", func(t *testing.T) {
		h := newHarness(t, func(c *controlConfig) {
			c.SessionTTL = 24 * time.Hour
			c.IdleTTL = 3 * time.Minute
			c.TicketTTL = 10 * time.Minute
		})
		csrf := h.mustBootstrap()
		conn, resp, err := h.dialEvents(h.issueTicket(csrf))
		if err != nil {
			t.Fatalf("handshake: %v (resp=%v)", err, resp)
		}
		defer conn.CloseNow()
		if msg := readStreamMessage(t, conn); msg.Type != "ready" {
			t.Fatalf("first message = %q, want ready", msg.Type)
		}
		// An open stream does not count as activity: once the idle window has
		// passed the session is gone. The other session is opened only after
		// the advance, so it is fresh and can still raise a business event.
		h.clock.Advance(4 * time.Minute)
		other := h.newSession(t)
		newProjectAs(t, h, other, "key-stream-idle")
		assertPolicyClose(t, expectStreamClosed(t, conn))
	})
}
