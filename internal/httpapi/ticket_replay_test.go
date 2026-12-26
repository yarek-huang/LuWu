package httpapi_test

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// assertDirectoryHasNoSecret walks a directory tree and fails when a secret
// shows up in any file in it. A backup directory is scanned with the same
// assertion as the live data directory.
func assertDirectoryHasNoSecret(t *testing.T, dir, secret, what string) {
	t.Helper()
	if secret == "" {
		t.Fatalf("%s is empty, the assertion would be blind", what)
	}
	scanned := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("%s is stored in %s", what, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", dir, err)
	}
	if scanned == 0 {
		t.Fatalf("no files scanned in %s, the assertion would be blind", dir)
	}
}

// ticketRowCount counts every ticket row, consumed or not.
func (h *harness) ticketRowCount() int {
	h.t.Helper()
	var n int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		"SELECT count(*) FROM ws_tickets").Scan(&n); err != nil {
		h.t.Fatalf("count tickets: %v", err)
	}
	return n
}

// TestTicketReplayReissuesTheSameLiveTicket is the counter example of the
// second review round: a replay of the very same ticket request inside the
// same live session must hand the same ticket back, not a credential-free
// stub — the client cannot open a stream without it. The value is derived from
// the instance key, so nothing on disk ever holds it, and consumption stays
// single use: the moment the ticket is burned or expires, the replay answers
// without a credential and never mints a new ticket under the old key.
func TestTicketReplayReissuesTheSameLiveTicket(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const key = "key-ticket-replay"

	issue := func() response {
		return h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
			h.writeHeaders(csrf, key))
	}

	first := issue()
	if first.status != http.StatusCreated {
		t.Fatalf("issue ticket: status=%d body=%s", first.status, first.body)
	}
	view, _ := first.data()["ticket"].(map[string]any)
	plain, _ := view["ticket"].(string)
	ticketID, _ := view["ticket_id"].(string)
	expiresAt, _ := view["expires_at"].(float64)
	if plain == "" || ticketID == "" {
		t.Fatalf("ticket response is incomplete: %s", first.body)
	}

	// The credential is a credential: it exists in the answer and in memory,
	// never in the store, the log or the write ahead log.
	assertNotOnDisk(t, h, plain, "the plaintext WS ticket")
	for _, stored := range storedOperationResults(t, h) {
		if bytes.Contains([]byte(stored), []byte(plain)) {
			t.Errorf("the generic result store holds the plaintext ticket: %s", stored)
		}
	}

	// Same session, same key, same body: the same live ticket comes back.
	for i := 0; i < 2; i++ {
		replay := issue()
		if replay.status != http.StatusOK {
			t.Fatalf("replay %d: status=%d want 200 body=%s", i, replay.status, replay.body)
		}
		if replayed, _ := replay.json["replayed"].(bool); !replayed {
			t.Errorf("replay %d is not flagged with replayed=true", i)
		}
		if got := replay.requestID(); got != first.requestID() {
			t.Errorf("replay %d request_id = %q, want the original %q", i, got, first.requestID())
		}
		replayView, _ := replay.data()["ticket"].(map[string]any)
		if got, _ := replayView["ticket_id"].(string); got != ticketID {
			t.Errorf("replay %d ticket_id = %q, want %q", i, got, ticketID)
		}
		if got, _ := replayView["ticket"].(string); got != plain {
			t.Errorf("replay %d ticket = %q, want the same live ticket %q", i, got, plain)
		}
		if got, _ := replayView["expires_at"].(float64); got != expiresAt {
			t.Errorf("replay %d expires_at = %v, want %v", i, got, expiresAt)
		}
		if n := h.ticketRowCount(); n != 1 {
			t.Fatalf("ticket rows after replay %d = %d, want 1", i, n)
		}
	}

	// The reissued ticket is the same single use credential: one handshake.
	conn, resp, err := h.dialEvents(plain)
	if err != nil {
		t.Fatalf("handshake with the reissued ticket: %v (resp=%v)", err, resp)
	}
	conn.CloseNow()
	if status, _ := h.dialEventsWS(plain); status != http.StatusUnauthorized {
		t.Errorf("second handshake with the same ticket: status=%d want 401", status)
	}

	// Burnt: the replay now answers with the record but no credential, and no
	// fresh ticket is minted under the same key.
	afterBurn := issue()
	if afterBurn.status != http.StatusOK {
		t.Fatalf("replay after consumption: status=%d body=%s", afterBurn.status, afterBurn.body)
	}
	burnedView, _ := afterBurn.data()["ticket"].(map[string]any)
	if got, _ := burnedView["ticket_id"].(string); got != ticketID {
		t.Errorf("replay after consumption ticket_id = %q, want %q", got, ticketID)
	}
	if _, present := burnedView["ticket"]; present {
		t.Errorf("a consumed ticket was re-issued: %s", afterBurn.body)
	}
	if n := h.ticketRowCount(); n != 1 {
		t.Errorf("ticket rows after the consumed replay = %d, want 1", n)
	}
}

// TestTicketReplayStopsWhenTheTicketExpires is the expiry half of the rule: a
// ticket that ran out of time is never re-issued, and it stays unusable for
// the handshake while the row is still there.
func TestTicketReplayStopsWhenTheTicketExpires(t *testing.T) {
	h := newHarness(t, func(c *controlConfig) {
		c.TicketTTL = 30 * time.Second
		c.IdleTTL = 30 * time.Minute
		c.SessionTTL = time.Hour
	})
	csrf := h.mustBootstrap()
	const key = "key-ticket-expiry"

	issue := func() response {
		return h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
			h.writeHeaders(csrf, key))
	}
	first := issue()
	if first.status != http.StatusCreated {
		t.Fatalf("issue ticket: status=%d body=%s", first.status, first.body)
	}
	view, _ := first.data()["ticket"].(map[string]any)
	plain, _ := view["ticket"].(string)

	// Live: the replay still hands the same ticket back.
	live := issue()
	if got, _ := live.data()["ticket"].(map[string]any)["ticket"].(string); got != plain {
		t.Fatalf("replay of a live ticket = %q, want %q", got, plain)
	}

	h.clock.Advance(31 * time.Second)

	expired := issue()
	if expired.status != http.StatusOK {
		t.Fatalf("replay after expiry: status=%d body=%s", expired.status, expired.body)
	}
	expiredView, _ := expired.data()["ticket"].(map[string]any)
	if _, present := expiredView["ticket"]; present {
		t.Errorf("an expired ticket was re-issued: %s", expired.body)
	}
	if n := h.ticketRowCount(); n != 1 {
		t.Errorf("ticket rows after the expiry replay = %d, want 1", n)
	}
	// The expired row is still refused by the handshake.
	if status, _ := h.dialEventsWS(plain); status != http.StatusUnauthorized {
		t.Errorf("handshake with the expired ticket: status=%d want 401", status)
	}
}

// TestTicketDerivationDoesNotSurviveARestart covers the other half of the
// instance key rule: WS tickets stay keyed by the per process instance key, so
// a restarted service refuses the previous process's ticket and cannot derive
// the old ticket value again.
//
// Browser sessions are the deliberate exception: their digest is keyed by the
// installation session key (session.key), so an ordinary restart keeps the
// operator logged in. What kills a session is a revocation — revoke-all
// rotates that key, and a restored copy gets a new installation and a new key.
func TestTicketDerivationDoesNotSurviveARestart(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	oldCookie := h.currentCookie()
	const key = "key-ticket-restart"

	first := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
		h.writeHeaders(csrf, key))
	if first.status != http.StatusCreated {
		t.Fatalf("issue ticket: status=%d body=%s", first.status, first.body)
	}
	view, _ := first.data()["ticket"].(map[string]any)
	oldTicket, _ := view["ticket"].(string)
	oldTicketID, _ := view["ticket_id"].(string)
	if oldTicket == "" || oldTicketID == "" {
		t.Fatalf("ticket response is incomplete: %s", first.body)
	}

	// A backup taken while the ticket is live holds neither the value nor the
	// keys that derive it, so a restored copy cannot reproduce it either.
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := control.CreateBackup(context.Background(), h.dataDir, backupDir,
		control.Config{Now: h.clock.Now}); err != nil {
		t.Fatalf("create backup: %v", err)
	}
	assertDirectoryHasNoSecret(t, backupDir, oldTicket, "the plaintext WS ticket in a backup")

	// Restart the service on the same data directory: same database, new
	// process, new instance key.
	if err := h.ctrl.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}
	restarted := newHarnessAt(t, h.dataDir, nil)
	if got := restarted.ctrl.Installation().Mode; got != "active" {
		t.Fatalf("an ordinary restart changed the mode to %q", got)
	}

	// The browser session survives an ordinary restart: the session key is on
	// disk and the installation identity did not change.
	stillThere := restarted.do(http.MethodGet, "/api/v1/session", nil,
		map[string]string{"Cookie": httpapi.CookieName + "=" + oldCookie})
	if stillThere.status != http.StatusOK {
		t.Fatalf("old cookie after an ordinary restart: status=%d code=%q body=%s",
			stillThere.status, stillThere.errorCode(), stillThere.body)
	}
	// The ticket does not: its digest was keyed by the previous process's
	// instance key, which never touched the disk.
	if status, _ := restarted.dialRawWS(oldTicket, oldCookie, []string{restarted.origin}); status != http.StatusUnauthorized {
		t.Errorf("old ticket after a restart: status=%d want 401", status)
	}

	// A new session asking with the same idempotency key gets a different
	// ticket: the old value is not reproducible outside the process that
	// minted it.
	csrf2 := restarted.mustBootstrap()
	again := restarted.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
		restarted.writeHeaders(csrf2, key))
	if again.status != http.StatusCreated {
		t.Fatalf("ticket after the restart: status=%d want 201 body=%s", again.status, again.body)
	}
	newView, _ := again.data()["ticket"].(map[string]any)
	newTicket, _ := newView["ticket"].(string)
	if newTicket == "" {
		t.Fatalf("restarted service returned no ticket: %s", again.body)
	}
	if newTicket == oldTicket {
		t.Error("the restarted service reproduced the previous process's ticket value")
	}
	if got, _ := newView["ticket_id"].(string); got == oldTicketID {
		t.Errorf("the restarted service reused the ticket id %q", got)
	}
	assertDirectoryHasNoSecret(t, restarted.dataDir, newTicket, "the plaintext WS ticket of the new process")

	// Revoking every session rotates the session key: the old cookie dies on
	// the spot, even though its row was issued by this same process.
	if _, err := restarted.ctrl.RevokeAllSessions(context.Background(), ""); err != nil {
		t.Fatalf("revoke all sessions: %v", err)
	}
	revoked := restarted.do(http.MethodGet, "/api/v1/session", nil,
		map[string]string{"Cookie": httpapi.CookieName + "=" + oldCookie})
	if revoked.status != http.StatusUnauthorized {
		t.Fatalf("old cookie after revoke-all: status=%d want 401 body=%s", revoked.status, revoked.body)
	}

	// And a restored copy issues its own session key: the cookie of the
	// original never works there either.
	if _, target := h.backupAndRestore(t); target != "" {
		restored := newHarnessAt(t, target, nil)
		stale := restored.do(http.MethodGet, "/api/v1/session", nil,
			map[string]string{"Cookie": httpapi.CookieName + "=" + oldCookie})
		if stale.status != http.StatusUnauthorized {
			t.Errorf("old cookie on a restored copy: status=%d want 401", stale.status)
		}
	}
}
