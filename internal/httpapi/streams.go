package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Stream kinds. Only the business event stream exists in this slice; the
// terminal stream reuses the same ticket table with kind "terminal" once runs
// are modeled.
const (
	StreamEvents   = "events"
	StreamTerminal = "terminal"
)

// EventsPath is the WebSocket path the browser connects to with a ticket.
const EventsPath = "/api/v1/events/ws"

type ticketRequest struct {
	Kind string `json:"kind"`
	// SessionID is the terminal session a terminal stream ticket is bound to.
	// Its presence is checked again in the handshake, so a ticket for one
	// session cannot open another.
	SessionID string `json:"session_id"`
}

type ticketView struct {
	TicketID string `json:"ticket_id"`
	// Ticket is the one time credential. It is not stored anywhere: it is
	// derived from the instance key, so a replay within the same session can
	// hand the same value back while the ticket is still live (see
	// ticketCredential). Once the ticket has been consumed or has expired the
	// field is omitted and the client has to ask again with a new key.
	Ticket    string `json:"ticket,omitempty"`
	Kind      string `json:"kind"`
	ExpiresAt int64  `json:"expires_at"`
	Path      string `json:"path"`
}

// redacted drops the one time credential. It is the form the idempotency
// record keeps, so the generic result store never holds a usable ticket.
func (v ticketView) redacted() ticketView {
	v.Ticket = ""
	return v
}

// sessionScopedOperation narrows an idempotency record to one browser session.
// The idempotency key namespace is per actor, and the personal installation
// has a single actor, so without this scope a second session presenting the
// same key would be served the first session's record — and, before the
// credential was kept out of the result store, its ticket.
func sessionScopedOperation(operation, sessionID string) string {
	return operation + "|session=" + sessionID
}

// handleIssueTicket issues one single use WebSocket ticket bound to the
// current browser session. The ticket is short lived and never replaces the
// cookie; it is presented once in the handshake URL and burned immediately.
//
// The plaintext ticket is derived, not stored (see ticketCredential): the
// store keeps only its digest. A retry of the very same request inside the
// same live session therefore gets the very same ticket back while it is
// still live, and a retry after the ticket was consumed or expired gets the
// ticket record without a credential — the answer never mints a second ticket
// under the same key.
func (s *Server) handleIssueTicket(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	var req ticketRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = StreamEvents
	}

	// The ticket is a session bound credential, so the idempotency record is
	// scoped to this session: a retry from the same session replays, another
	// session gets its own ticket.
	s.runIdempotent(w, r, sc, idemRequest{
		operation: sessionScopedOperation("stream.ticket_issue", sc.session.ID),
		target:    kind,
		// A replay re-derives the credential of the ticket it already issued,
		// but only while that ticket is still live for this very session.
		reissue: s.reissueTicket(sc.session.ID),
	}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		var target *string
		path := EventsPath
		switch kind {
		case StreamEvents:
		case StreamTerminal:
			// A terminal ticket is bound to one session of the wired terminal
			// source. With no source wired the request is refused before the
			// body is even looked at: this build has no terminal runtime, and it
			// says so instead of handing out a ticket for a terminal that does
			// not exist.
			bridge, apiErr := s.terminalBridgeOrError()
			if apiErr != nil {
				return result{}, apiErr
			}
			sessionID := strings.TrimSpace(req.SessionID)
			if sessionID == "" {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
					"终端流 ticket 必须指定 session_id").with("kind", kind)
			}
			// The session check reads only the source: registering a session
			// would be a write inside this transaction.
			if !bridge.HasSession(sessionID) {
				return result{}, newError(http.StatusNotFound, CodeTerminalNotFound,
					"终端会话不存在")
			}
			target = &sessionID
			path = TerminalPath + "?session_id=" + sessionID
		default:
			return result{}, newError(http.StatusUnprocessableEntity, CodeUnsupportedStreamTarget,
				"不支持的流类型").with("kind", kind)
		}

		now := s.nowMS()
		ticketID := uuid.NewString()
		expiresAt := now + s.deps.TicketTTL.Milliseconds()
		// The credential is the HMAC of the session and this random ticket id
		// under the instance key, so it exists in no table, log line or backup.
		plain := s.ticketCredential(sc.session.ID, ticketID)
		if err := s.deps.Store.InsertTicket(ctx, tx, sqlite.Ticket{
			ID:               ticketID,
			BrowserSessionID: sc.session.ID,
			Kind:             kind,
			TargetID:         target,
			Hash:             s.ticketDigest(plain),
			CreatedAt:        now,
			ExpiresAt:        expiresAt,
		}); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  ticketID,
			Action:    audit.ActionTicketIssue,
			Result:    audit.ResultOK,
			Summary:   "签发一次性 WS ticket，类型 " + kind,
		}, now); err != nil {
			return result{}, err
		}
		view := ticketView{
			TicketID:  ticketID,
			Ticket:    plain,
			Kind:      kind,
			ExpiresAt: expiresAt,
			Path:      path,
		}
		return result{
			status: http.StatusCreated,
			data:   map[string]any{"ticket": view},
			// The idempotency record keeps the credential-free form, so the
			// generic result store never holds a usable ticket. A replay
			// rebuilds the plaintext from the instance key instead.
			storedData: map[string]any{"ticket": view.redacted()},
		}, nil
	})
}

// reissueTicket builds the replay hook of the ticket endpoint. A replay of the
// same request inside the same live session gets the same ticket value back,
// because the value is derived from the instance key rather than stored. The
// hook answers with ok=false, letting the credential-free record through, once
// the ticket has been consumed or has expired: a spent or dead ticket is never
// re-issued under the old key.
func (s *Server) reissueTicket(sessionID string) func(ctx context.Context, tx *sql.Tx, saved storedResult) (any, bool, error) {
	return func(ctx context.Context, tx *sql.Tx, saved storedResult) (any, bool, error) {
		var doc struct {
			Ticket ticketView `json:"ticket"`
		}
		if err := json.Unmarshal(saved.Data, &doc); err != nil || doc.Ticket.TicketID == "" {
			return nil, false, nil
		}
		row, err := s.deps.Store.TicketByID(ctx, tx, doc.Ticket.TicketID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil, false, nil
			}
			return nil, false, err
		}
		// The same conditions the handshake will apply: the ticket belongs to
		// this session, no handshake has burned it, and it has not expired. A
		// ticket that fails any of them is never handed out again.
		if row.BrowserSessionID != sessionID || row.Kind != doc.Ticket.Kind ||
			row.ConsumedAt != nil || s.nowMS() >= row.ExpiresAt {
			return nil, false, nil
		}
		view := doc.Ticket
		view.Ticket = s.ticketCredential(row.BrowserSessionID, row.ID)
		return map[string]any{"ticket": view}, true, nil
	}
}

// eventView is the API shape of a business event.
type eventView struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	ObjectID  *string         `json:"object_id"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt int64           `json:"created_at"`
}

func viewOfEvent(ev sqlite.BusinessEvent) eventView {
	payload := json.RawMessage(ev.Payload)
	if !json.Valid(payload) {
		payload = json.RawMessage(`{}`)
	}
	return eventView{
		Seq:       ev.Seq,
		Kind:      ev.Kind,
		ObjectID:  ev.ObjectID,
		Payload:   payload,
		CreatedAt: ev.CreatedAt,
	}
}

// handleEvents returns persisted business events after a cursor.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	after, limit, apiErr := eventQuery(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	events, err := s.deps.Store.EventsAfter(r.Context(), s.deps.Store.Read(), after, limit)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]eventView, 0, len(events))
	cursor := after
	for _, ev := range events {
		views = append(views, viewOfEvent(ev))
		cursor = ev.Seq
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"events": views, "cursor": cursor},
	}, false)
}

func eventQuery(r *http.Request) (after int64, limit int, apiErr *apiError) {
	q := r.URL.Query()
	if raw := q.Get("after"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return 0, 0, newError(http.StatusBadRequest, CodeInvalidRequest, "after 必须是非负整数")
		}
		after = v
	}
	limit = 100
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 || v > 500 {
			return 0, 0, newError(http.StatusBadRequest, CodeInvalidRequest, "limit 必须在 1..500 之间")
		}
		limit = v
	}
	return after, limit, nil
}

// streamMessage is one WebSocket message. The browser protocol carries its own
// message types; runtime sequence numbers are never exposed as a cursor.
type streamMessage struct {
	Type   string     `json:"type"`
	Seq    int64      `json:"seq,omitempty"`
	Cursor int64      `json:"cursor,omitempty"`
	Event  *eventView `json:"event,omitempty"`
	Detail string     `json:"detail,omitempty"`
}

// errStreamSessionEnded signals that an open stream lost the session it
// belongs to and must stop delivering events.
var errStreamSessionEnded = errors.New("httpapi: stream session ended")

// handshakeError maps a store rejection onto the API contract. A ticket
// problem and a session problem keep distinct codes, so a client knows whether
// to ask for a fresh ticket or to authenticate again.
func handshakeError(rejection sqlite.HandshakeRejection) *apiError {
	switch rejection {
	case sqlite.HandshakeSessionUnknown, sqlite.HandshakeSessionMismatch,
		sqlite.HandshakeSessionRevoked, sqlite.HandshakeInstallationStale:
		return newError(http.StatusUnauthorized, CodeSessionInvalid, "会话无效或不属于该 ticket").
			with("reason", string(rejection))
	case sqlite.HandshakeSessionExpired, sqlite.HandshakeSessionIdle:
		return newError(http.StatusUnauthorized, CodeSessionExpired, "会话已过期或空闲过久").
			with("reason", string(rejection))
	default:
		return newError(http.StatusUnauthorized, CodeTicketRejected, "ticket 无效、已使用或已过期").
			with("reason", string(rejection))
	}
}

// handleEventsWS upgrades to the business event stream.
//
// Handshake rules (§6.4): a same origin request carrying exactly one Origin,
// the session cookie, and a single use ticket bound to that very session. The
// ticket alone is never enough: it travels in a URL and can outlive the page
// that asked for it, so the handshake also has to prove the session with its
// cookie. Missing cookie, a foreign session, a rotated or logged out session,
// an idle session, an unknown ticket, an expired ticket and a repeated ticket
// are all refused before the upgrade, and a refused handshake never burns a
// ticket.
func (s *Server) handleEventsWS(w http.ResponseWriter, r *http.Request) {
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	ticketPlain := r.URL.Query().Get("ticket")
	if ticketPlain == "" {
		writeError(w, r, newError(http.StatusUnauthorized, CodeTicketRejected, "缺少 ticket"))
		return
	}
	// Half of the handshake is the cookie: without it the ticket proves
	// nothing about who is connecting.
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		writeError(w, r, newError(http.StatusUnauthorized, CodeUnauthenticated,
			"WS 握手必须携带签发票据的会话 Cookie"))
		return
	}
	after, _, apiErr := eventQuery(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	ctx := r.Context()
	now := s.nowMS()

	var handshake sqlite.TicketHandshake
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		out, err := s.deps.Store.ConsumeTicketForSession(ctx, tx, sqlite.TicketHandshakeRequest{
			TicketHash: s.ticketDigest(ticketPlain),
			CookieHash: s.sessionDigest(cookie.Value),
			Kind:       StreamEvents,
			Now:        now,
			IdleTTLMS:  s.idleTTLMS(),
		})
		handshake = out
		return err
	})
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	if handshake.Rejection != sqlite.HandshakeAccepted || !handshake.Consumed {
		// The refusal happened before the burn, so the ticket is still the
		// owner's to use.
		rejection := handshake.Rejection
		if rejection == sqlite.HandshakeAccepted {
			rejection = sqlite.HandshakeTicketSpent
		}
		writeError(w, r, handshakeError(rejection))
		return
	}
	session := handshake.Session
	state(r).actorID = session.ActorID

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// The ticket is burnt on purpose: a failed upgrade must not leave a
		// ticket that can be retried.
		s.deps.Logger.Warn("ws_upgrade_failed", "request_id", requestID(r))
		return
	}
	defer conn.CloseNow()

	streamCtx := conn.CloseRead(ctx)
	sessionID := session.ID
	alive := func() bool {
		ok, err := s.deps.Store.SessionAlive(streamCtx, s.deps.Store.Read(), sessionID, s.nowMS(), s.idleTTLMS())
		if err != nil {
			// An unverifiable stream is not allowed to keep delivering.
			return false
		}
		return ok
	}

	switch err := s.pumpEvents(streamCtx, conn, after, alive); {
	case errors.Is(err, errStreamSessionEnded):
		// Logout, rotation or an idle timeout ends the stream instead of
		// letting it outlive the session that opened it.
		s.deps.Logger.Info("ws_stream_session_ended", "request_id", requestID(r))
		_ = conn.Close(websocket.StatusPolicyViolation, "session_invalid")
	case err != nil && !errors.Is(err, context.Canceled):
		s.deps.Logger.Info("ws_stream_ended", "request_id", requestID(r))
		_ = conn.Close(websocket.StatusNormalClosure, "stream closed")
	default:
		_ = conn.Close(websocket.StatusNormalClosure, "stream closed")
	}
}

// idleTTLMS is the idle window of a session in milliseconds.
func (s *Server) idleTTLMS() int64 { return s.deps.IdleTTL.Milliseconds() }

// pumpEvents sends the backlog after the cursor and then follows new events
// until the client goes away or the session behind the stream dies. alive is
// consulted before the handshake is announced and before every delivery, so a
// dead session stops receiving events promptly instead of at the next
// reconnect.
func (s *Server) pumpEvents(ctx context.Context, conn *websocket.Conn, cursor int64, alive func() bool) error {
	if !alive() {
		return errStreamSessionEnded
	}
	if err := s.writeMessage(ctx, conn, streamMessage{Type: "ready", Cursor: cursor}); err != nil {
		return err
	}
	ticker := time.NewTicker(s.deps.StreamPoll)
	defer ticker.Stop()

	for {
		if !alive() {
			return errStreamSessionEnded
		}
		events, err := s.deps.Store.EventsAfter(ctx, s.deps.Store.Read(), cursor, 100)
		if err != nil {
			return err
		}
		for _, ev := range events {
			view := viewOfEvent(ev)
			if err := s.writeMessage(ctx, conn, streamMessage{Type: "event", Seq: ev.Seq, Event: &view}); err != nil {
				return err
			}
			cursor = ev.Seq
		}
		if len(events) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Server) writeMessage(ctx context.Context, conn *websocket.Conn, msg streamMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, body)
}
