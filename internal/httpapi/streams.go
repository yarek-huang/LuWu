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
}

type ticketView struct {
	TicketID  string `json:"ticket_id"`
	Ticket    string `json:"ticket"`
	Kind      string `json:"kind"`
	ExpiresAt int64  `json:"expires_at"`
	Path      string `json:"path"`
}

// handleIssueTicket issues one single use WebSocket ticket bound to the
// current browser session. The ticket is short lived and never replaces the
// cookie; it is presented once in the handshake URL and burned immediately.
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

	s.runIdempotent(w, r, sc, "stream.ticket_issue", body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		switch kind {
		case StreamEvents:
		case StreamTerminal:
			// Terminal tickets bind to a Run; runs are not part of this slice.
			return result{}, newError(http.StatusUnprocessableEntity, CodeUnsupportedStreamTarget,
				"终端流转 ticket 需要 Run 对象，尚未提供").with("kind", kind)
		default:
			return result{}, newError(http.StatusUnprocessableEntity, CodeUnsupportedStreamTarget,
				"不支持的流类型").with("kind", kind)
		}

		plain, digest, err := newToken()
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		ticketID := uuid.NewString()
		expiresAt := now + s.deps.TicketTTL.Milliseconds()
		if err := s.deps.Store.InsertTicket(ctx, tx, sqlite.Ticket{
			ID:               ticketID,
			BrowserSessionID: sc.session.ID,
			Kind:             kind,
			Hash:             digest,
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
		return result{
			status: http.StatusCreated,
			data: map[string]any{"ticket": ticketView{
				TicketID:  ticketID,
				Ticket:    plain,
				Kind:      kind,
				ExpiresAt: expiresAt,
				Path:      EventsPath,
			}},
		}, nil
	})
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

// handleEventsWS upgrades to the business event stream.
//
// Handshake rules (§6.4): a same origin request, a single use ticket bound to a
// still valid browser session. A missing Origin, a foreign Origin, an unknown
// ticket, an expired ticket, a ticket whose session was revoked and a repeated
// ticket are all refused before the upgrade.
func (s *Server) handleEventsWS(w http.ResponseWriter, r *http.Request) {
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	rejected := newError(http.StatusUnauthorized, CodeTicketRejected, "ticket 无效、已使用或已过期")

	ticketPlain := r.URL.Query().Get("ticket")
	if ticketPlain == "" {
		writeError(w, r, rejected)
		return
	}
	after, _, apiErr := eventQuery(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	ctx := r.Context()
	now := s.nowMS()
	ticket, err := s.deps.Store.TicketByHash(ctx, s.deps.Store.Read(), hashCode(ticketPlain))
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			writeError(w, r, rejected)
			return
		}
		writeError(w, r, storeError(err))
		return
	}
	if ticket.Kind != StreamEvents || ticket.ConsumedAt != nil || now >= ticket.ExpiresAt {
		writeError(w, r, rejected)
		return
	}
	// The ticket is only as good as the session behind it.
	sess, err := s.deps.Store.SessionByID(ctx, s.deps.Store.Read(), ticket.BrowserSessionID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			writeError(w, r, rejected)
			return
		}
		writeError(w, r, storeError(err))
		return
	}
	if sess.RevokedAt != nil || now >= sess.ExpiresAt {
		writeError(w, r, rejected)
		return
	}

	ticketID := ticket.ID
	consumed := false
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ok, err := s.deps.Store.ConsumeTicket(ctx, tx, ticketID, now)
		if err != nil {
			return err
		}
		consumed = ok
		return nil
	}); err != nil {
		writeError(w, r, storeError(err))
		return
	}
	if !consumed {
		// Another handshake won the single use race.
		writeError(w, r, rejected)
		return
	}
	state(r).actorID = sess.ActorID

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// The ticket is burnt on purpose: a failed upgrade must not leave a
		// ticket that can be retried with another origin.
		s.deps.Logger.Warn("ws_upgrade_failed", "request_id", requestID(r))
		return
	}
	defer conn.CloseNow()

	streamCtx := conn.CloseRead(ctx)
	if err := s.pumpEvents(streamCtx, conn, after); err != nil && !errors.Is(err, context.Canceled) {
		s.deps.Logger.Info("ws_stream_ended", "request_id", requestID(r))
	}
	_ = conn.Close(websocket.StatusNormalClosure, "stream closed")
}

// pumpEvents sends the backlog after the cursor and then follows new events
// until the client goes away.
func (s *Server) pumpEvents(ctx context.Context, conn *websocket.Conn, cursor int64) error {
	if err := s.writeMessage(ctx, conn, streamMessage{Type: "ready", Cursor: cursor}); err != nil {
		return err
	}
	ticker := time.NewTicker(s.deps.StreamPoll)
	defer ticker.Stop()

	for {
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
