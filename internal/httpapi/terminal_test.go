package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/terminal"
	"github.com/yarek-huang/LuWu/internal/terminal/simterm"
)

// terminalHarness wires a simulated terminal source into the real control
// service, so every terminal request goes through the same authentication,
// Origin, CSRF and ticket gate a browser hits. Nothing real is started: the
// source is the in-memory simulation of package simterm.
func newTerminalHarness(t *testing.T, tune func(*terminal.Options), opts ...simterm.Option) (*harness, *simterm.Source, *simterm.Terminal) {
	t.Helper()
	src := simterm.New()
	term := src.Add("ses-1", append([]simterm.Option{simterm.WithName("中文任务终端")}, opts...)...)
	h := newHarness(t, func(cfg *control.Config) {
		cfg.TerminalSource = src
		if tune != nil {
			tune(&cfg.TerminalOptions)
		}
	})
	return h, src, term
}

// terminalTicket issues a terminal stream ticket for a session.
func (h *harness) terminalTicket(csrf, sessionID string) map[string]any {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/streams/tickets",
		map[string]string{"kind": "terminal", "session_id": sessionID},
		h.writeHeaders(csrf, "term-ticket-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("terminal ticket: status=%d body=%s", resp.status, resp.body)
	}
	ticket, _ := resp.data()["ticket"].(map[string]any)
	if ticket == nil {
		h.t.Fatalf("terminal ticket returned no ticket: %s", resp.body)
	}
	return ticket
}

// dialTerminal performs the terminal WebSocket handshake.
func (h *harness) dialTerminal(ticket, sessionID, connID string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{}
	header.Set("Origin", h.origin)
	q := url.Values{}
	q.Set("ticket", ticket)
	q.Set("session_id", sessionID)
	if connID != "" {
		q.Set("connection_id", connID)
	}
	wsURL := "ws" + strings.TrimPrefix(h.baseURL, "http") + httpapi.TerminalPath + "?" + q.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header, HTTPClient: h.client})
}

// mustDialTerminal attaches and returns the connection plus its two contract
// messages.
func (h *harness) mustDialTerminal(csrf, sessionID, connID string) (*websocket.Conn, terminal.ServerMessage, terminal.ServerMessage) {
	h.t.Helper()
	ticket := h.terminalTicket(csrf, sessionID)
	conn, resp, err := h.dialTerminal(ticket["ticket"].(string), sessionID, connID)
	if err != nil {
		var body string
		if resp != nil {
			raw, _ := io.ReadAll(resp.Body)
			body = string(raw)
		}
		h.t.Fatalf("terminal handshake: %v (response=%s)", err, body)
	}
	h.t.Cleanup(func() { conn.CloseNow() })
	first := h.readTerminalMessage(conn)
	second := h.readTerminalMessage(conn)
	if first.Type != terminal.MsgAttached || second.Type != terminal.MsgScreen {
		h.t.Fatalf("attach contract: %+v then %+v", first, second)
	}
	return conn, first, second
}

// readTerminalMessage reads one server message with a bounded wait.
func (h *harness) readTerminalMessage(conn *websocket.Conn) terminal.ServerMessage {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, body, err := conn.Read(ctx)
	if err != nil {
		h.t.Fatalf("read terminal message: %v", err)
	}
	var msg terminal.ServerMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		h.t.Fatalf("decode terminal message: %v", err)
	}
	return msg
}

// readTerminalType reads until a message of the given type arrives.
func (h *harness) readTerminalType(conn *websocket.Conn, kind string) (terminal.ServerMessage, bool) {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		_, body, err := conn.Read(ctx)
		cancel()
		if err != nil {
			continue
		}
		var msg terminal.ServerMessage
		if json.Unmarshal(body, &msg) != nil {
			continue
		}
		if msg.Type == kind {
			return msg, true
		}
	}
	return terminal.ServerMessage{}, false
}

// sendTerminalFrame sends one browser frame.
func (h *harness) sendTerminalFrame(conn *websocket.Conn, msg terminal.ClientMessage) {
	h.t.Helper()
	body, err := json.Marshal(msg)
	if err != nil {
		h.t.Fatalf("encode frame: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, body); err != nil {
		h.t.Fatalf("write frame: %v", err)
	}
}

func TestTerminalEndpointsAreRefusedWithoutASource(t *testing.T) {
	// 未接入终端运行时默认拒绝：这一构建没有真实运行时，不能假装有终端。
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	resp := h.do(http.MethodGet, "/api/v1/terminal-sessions", nil, nil)
	if resp.status != http.StatusServiceUnavailable || resp.errorCode() != httpapi.CodeTerminalUnavailable {
		t.Errorf("list sessions: status=%d code=%q", resp.status, resp.errorCode())
	}
	resp = h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-1", nil, nil)
	if resp.status != http.StatusServiceUnavailable || resp.errorCode() != httpapi.CodeTerminalUnavailable {
		t.Errorf("get session: status=%d code=%q", resp.status, resp.errorCode())
	}
	resp = h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	if resp.status != http.StatusServiceUnavailable || resp.errorCode() != httpapi.CodeTerminalUnavailable {
		t.Errorf("inbox: status=%d code=%q", resp.status, resp.errorCode())
	}
	resp = h.do(http.MethodPost, "/api/v1/streams/tickets",
		map[string]string{"kind": "terminal", "session_id": "ses-1"},
		h.writeHeaders(csrf, "term-key-1"))
	if resp.status != http.StatusServiceUnavailable || resp.errorCode() != httpapi.CodeTerminalUnavailable {
		t.Errorf("ticket: status=%d code=%q", resp.status, resp.errorCode())
	}
	// The WebSocket path refuses before any handshake is attempted.
	conn, dialResp, err := h.dialTerminal("anything", "ses-1", "")
	if err == nil {
		conn.CloseNow()
		t.Fatal("terminal ws handshake succeeded without a wired source")
	}
	if dialResp == nil {
		t.Fatalf("no response: %v", err)
	}
	defer dialResp.Body.Close()
	body, _ := io.ReadAll(dialResp.Body)
	if dialResp.StatusCode != http.StatusServiceUnavailable ||
		!strings.Contains(string(body), httpapi.CodeTerminalUnavailable) {
		t.Errorf("terminal ws without a source: status=%d body=%s", dialResp.StatusCode, body)
	}
}

func TestTerminalStreamIsReadOnlyUntilControlIsGranted(t *testing.T) {
	// 验收条件 1：默认只读，仅一个连接可写；旧输入权、只读自动回复和断线重放
	// 都不得到达节点。
	h, _, term := newTerminalHarness(t, nil)
	csrf := h.mustBootstrap()

	conn, attached, screen := h.mustDialTerminal(csrf, "ses-1", "conn-a")
	if attached.Writable {
		t.Fatal("a fresh attachment is writable; it must start read-only")
	}
	if screen.CreditBytes != terminal.InitialCreditBytes {
		t.Fatalf("screen credit=%d, want %d", screen.CreditBytes, terminal.InitialCreditBytes)
	}
	connID := attached.ConnectionID
	if connID == "" {
		t.Fatal("attached message carries no connection id")
	}

	// Input before any grant is refused, and the node sees nothing.
	h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: connID, Data: []byte("不该到达\r"),
	})
	denial, ok := h.readTerminalType(conn, terminal.MsgError)
	if !ok || denial.Code != terminal.DenyNotWriter {
		t.Fatalf("read-only input denial: %+v", denial)
	}
	if got := term.ReceivedText(); got != "" {
		t.Fatalf("node received %q from a read-only connection", got)
	}

	// The explicit grant opens the write authority for this connection.
	grant := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/control",
		map[string]any{"connection_id": connID, "expected_epoch": 0, "takeover": false},
		h.writeHeaders(csrf, ""))
	if grant.status != http.StatusOK {
		t.Fatalf("take control: status=%d body=%s", grant.status, grant.body)
	}
	control, _ := grant.data()["control"].(map[string]any)
	epoch := uint64(control["control_epoch"].(float64))
	if epoch == 0 {
		t.Fatalf("grant epoch=%v", control["control_epoch"])
	}
	msg, ok := h.readTerminalType(conn, terminal.MsgControlChanged)
	if !ok || !msg.Writable || msg.ControlEpoch != epoch {
		t.Fatalf("control_changed: %+v", msg)
	}

	// The writer's Chinese input reaches the node exactly once and is streamed
	// back through the bridge.
	h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: connID,
		ControlEpoch: epoch, Data: []byte("你好，LuWu\r"),
	})
	data, ok := h.readTerminalType(conn, terminal.MsgData)
	if !ok {
		t.Fatal("no output was streamed back")
	}
	if !strings.Contains(string(data.Data), "你好") {
		t.Fatalf("streamed output=%q, want the echoed Chinese input", data.Data)
	}
	if got := term.ReceivedText(); got != "你好，LuWu\r" {
		t.Fatalf("node received %q", got)
	}
	// Acknowledging the bytes returns credit to the node (§6.2: credit is
	// counted in bytes written into xterm, not in UTF-16 characters).
	h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgConsumed, SessionID: "ses-1", ConnectionID: connID, Bytes: len(data.Data),
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && term.CreditTotal() != len(data.Data) {
		time.Sleep(10 * time.Millisecond)
	}
	if term.CreditTotal() != len(data.Data) {
		t.Fatalf("node credit=%d, want %d", term.CreditTotal(), len(data.Data))
	}

	// A second window is read-only; taking over needs an explicit confirmation
	// and leaves the old epoch worthless.
	conn2, attached2, _ := h.mustDialTerminal(csrf, "ses-1", "conn-b")
	connID2 := attached2.ConnectionID
	h.sendTerminalFrame(conn2, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: connID2,
		ControlEpoch: epoch, Data: []byte("抢写\r"),
	})
	if denial, ok := h.readTerminalType(conn2, terminal.MsgError); !ok || denial.Code != terminal.DenyNotWriter {
		t.Fatalf("second window denial: %+v", denial)
	}
	held := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/control",
		map[string]any{"connection_id": connID2, "expected_epoch": epoch, "takeover": false},
		h.writeHeaders(csrf, ""))
	if held.status != http.StatusConflict || held.errorCode() != httpapi.CodeControlHeld {
		t.Fatalf("takeover without confirmation: status=%d code=%q", held.status, held.errorCode())
	}
	taken := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/control",
		map[string]any{"connection_id": connID2, "expected_epoch": epoch, "takeover": true},
		h.writeHeaders(csrf, ""))
	if taken.status != http.StatusOK {
		t.Fatalf("confirmed takeover: status=%d body=%s", taken.status, taken.body)
	}
	control2, _ := taken.data()["control"].(map[string]any)
	epoch2 := uint64(control2["control_epoch"].(float64))
	if epoch2 <= epoch {
		t.Fatalf("epoch did not advance: %d -> %d", epoch, epoch2)
	}
	// The old window's frame with the old epoch is refused.
	h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: connID,
		ControlEpoch: epoch, Data: []byte("旧输入权\r"),
	})
	if denial, ok := h.readTerminalType(conn, terminal.MsgError); !ok || denial.Code != terminal.DenyEpochRevoked {
		t.Fatalf("old epoch denial: %+v", denial)
	}
	if got := term.ReceivedText(); got != "你好，LuWu\r" {
		t.Fatalf("node received %q: a revoked window reached it", got)
	}

	// Disconnecting and reattaching restores read-only, and nothing is replayed.
	conn2.CloseNow()
	conn3, attached3, _ := h.mustDialTerminal(csrf, "ses-1", "conn-c")
	if attached3.Writable {
		t.Fatal("a reconnected window is writable without asking")
	}
	h.sendTerminalFrame(conn3, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: attached3.ConnectionID,
		ControlEpoch: epoch2, Data: []byte("断线重放\r"),
	})
	if denial, ok := h.readTerminalType(conn3, terminal.MsgError); !ok || denial.Code != terminal.DenyNotWriter {
		t.Fatalf("reconnected window denial: %+v", denial)
	}
	if got := term.ReceivedText(); got != "你好，LuWu\r" {
		t.Fatalf("node received %q after reconnect", got)
	}
	if term.InputFrames() != 1 {
		t.Fatalf("node saw %d input frames, want 1", term.InputFrames())
	}
	// Losing the connection revoked the authority: the session is read-only
	// again and the next grant starts from epoch 0 as the browser sees it.
	waitFor(t, func() bool {
		view := h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-1", nil, nil)
		control, _ := view.data()["session"].(map[string]any)["control"].(map[string]any)
		return control != nil && control["writable"] == false
	})
	grant3 := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/control",
		map[string]any{"connection_id": attached3.ConnectionID, "expected_epoch": 0, "takeover": false},
		h.writeHeaders(csrf, ""))
	if grant3.status != http.StatusOK {
		t.Fatalf("re-grant after reconnect: status=%d body=%s", grant3.status, grant3.body)
	}
	// Releasing leaves the session read-only again.
	release := h.do(http.MethodDelete,
		"/api/v1/terminal-sessions/ses-1/control?connection_id="+url.QueryEscape(attached3.ConnectionID),
		nil, h.writeHeaders(csrf, ""))
	if release.status != http.StatusOK {
		t.Fatalf("release control: status=%d body=%s", release.status, release.body)
	}
	view := h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-1", nil, nil)
	control = view.data()["session"].(map[string]any)["control"].(map[string]any)
	if control["writable"].(bool) {
		t.Fatalf("session still writable after release: %v", control)
	}
}

func TestTerminalTicketIsBoundToItsSession(t *testing.T) {
	// 一次性票据在握手时才校验目标：一张给别的会话的票既不burn也不放行。
	h, src, _ := newTerminalHarness(t, nil)
	src.Add("ses-2", simterm.WithName("另一个终端"))
	csrf := h.mustBootstrap()

	ticket := h.terminalTicket(csrf, "ses-1")
	plain := ticket["ticket"].(string)
	if !strings.Contains(ticket["path"].(string), "session_id=ses-1") {
		t.Fatalf("ticket path=%v", ticket["path"])
	}
	// Presenting ses-1's ticket for ses-2 is refused and does not burn it.
	conn, resp, err := h.dialTerminal(plain, "ses-2", "")
	if err == nil {
		conn.CloseNow()
		t.Fatal("a ticket for ses-1 opened ses-2")
	}
	if resp == nil {
		t.Fatalf("no response: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(raw), "ticket_target_mismatch") {
		t.Fatalf("target mismatch body=%s", raw)
	}
	// The very same ticket still works for its own session.
	conn2, resp2, err := h.dialTerminal(plain, "ses-1", "")
	if err != nil {
		var body string
		if resp2 != nil {
			b, _ := io.ReadAll(resp2.Body)
			body = string(b)
		}
		t.Fatalf("ticket was burned by the refused handshake: %v (%s)", err, body)
	}
	defer conn2.CloseNow()
	first := h.readTerminalMessage(conn2)
	if first.Type != terminal.MsgAttached || first.SessionID != "ses-1" {
		t.Fatalf("attach after reuse: %+v", first)
	}
	// Reusing it a second time fails: it is single use.
	conn3, resp3, err := h.dialTerminal(plain, "ses-1", "")
	if err == nil {
		conn3.CloseNow()
		t.Fatal("a spent ticket was accepted again")
	}
	if resp3 == nil || resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("spent ticket: response=%v err=%v", resp3, err)
	}
}

func TestInboxDedupReadAndRecurrenceThroughTheAPI(t *testing.T) {
	// 验收条件 3：同一阻塞去重，已读不解除阻塞，解除后移出待处理，复发重新提醒。
	h, _, term := newTerminalHarness(t, nil)
	csrf := h.mustBootstrap()

	// 四类事实与阻塞报告走两条独立通道（Source.Facts 与 Source.Blocks），
	// 桥接端按到达顺序落库，跨通道先后没有保证：先报的事实可能后于阻塞落库。
	// 所以先报阻塞、等它成为待处理项，再补四类事实，并等它们收敛到这条收件箱项上。
	term.Block("agent_permission", "occ-1", "等待权限确认")

	waitFor(t, func() bool {
		resp := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
		if resp.status != http.StatusOK {
			return false
		}
		items, _ := resp.data()["items"].([]any)
		return len(items) == 1
	})

	// Facts of the four kinds are recorded separately.
	term.Report("connection", terminal.StatusConnectionOnline, "", "node_observed")
	term.Report("process", terminal.StatusProcessRunning, "", "node_observed")
	term.Report("agent", terminal.StatusAgentBlocked, "permission", "program_report")
	term.Report("delivery", terminal.StatusDeliveryNone, "", "human")

	// The four kinds converge on the same inbox item the block sits on. The wait
	// names all four with the status each was reported with: waiting for two of
	// them would let the other two still be unreported when the assertions run.
	waitFor(t, func() bool {
		resp := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
		if resp.status != http.StatusOK {
			return false
		}
		items, _ := resp.data()["items"].([]any)
		if len(items) != 1 {
			return false
		}
		item, ok := items[0].(map[string]any)
		if !ok {
			return false
		}
		session, ok := item["session"].(map[string]any)
		if !ok {
			return false
		}
		facts, ok := session["facts"].(map[string]any)
		if !ok {
			return false
		}
		for kind, want := range map[string]string{
			"connection": terminal.StatusConnectionOnline,
			"process":    terminal.StatusProcessRunning,
			"agent":      terminal.StatusAgentBlocked,
			"delivery":   terminal.StatusDeliveryNone,
		} {
			fact, ok := facts[kind].(map[string]any)
			if !ok || fact["status"] != want {
				return false
			}
		}
		return true
	})

	inbox := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	items, _ := inbox.data()["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("inbox items=%d body=%s", len(items), inbox.body)
	}
	item := items[0].(map[string]any)
	block := item["block"].(map[string]any)
	blockID := block["block_id"].(string)
	if block["state"].(string) != "open" || block["pending"].(bool) != true {
		t.Fatalf("first block: %v", block)
	}
	if block["occurrence_no"].(float64) != 1 {
		t.Fatalf("occurrence_no=%v", block["occurrence_no"])
	}
	// The inbox carries the four kinds of the session the block sits on.
	session := item["session"].(map[string]any)
	facts := session["facts"].(map[string]any)
	for _, kind := range []string{"connection", "process", "agent", "delivery"} {
		if _, ok := facts[kind].(map[string]any); !ok {
			t.Fatalf("inbox item has no %s fact: %v", kind, facts)
		}
	}
	if facts["agent"].(map[string]any)["status"].(string) != terminal.StatusAgentBlocked {
		t.Fatalf("agent fact=%v", facts["agent"])
	}
	if facts["process"].(map[string]any)["status"].(string) != terminal.StatusProcessRunning {
		t.Fatalf("process fact=%v", facts["process"])
	}
	if facts["connection"].(map[string]any)["status"].(string) != terminal.StatusConnectionOnline {
		t.Fatalf("connection fact=%v", facts["connection"])
	}
	if facts["delivery"].(map[string]any)["status"].(string) != terminal.StatusDeliveryNone {
		t.Fatalf("delivery fact=%v", facts["delivery"])
	}

	// The same episode reported again changes nothing.
	term.Block("agent_permission", "occ-1", "等待权限确认")
	time.Sleep(150 * time.Millisecond)
	again := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	if got, _ := again.data()["items"].([]any); len(got) != 1 {
		t.Fatalf("repeated report created %d inbox items", len(got))
	}
	// Exactly one reminder event was persisted.
	events := h.do(http.MethodGet, "/api/v1/events?after=0&limit=200", nil, nil)
	stored, _ := events.data()["events"].([]any)
	blocked := 0
	for _, raw := range stored {
		ev := raw.(map[string]any)
		if ev["kind"].(string) == "terminal.blocked" {
			blocked++
		}
	}
	if blocked != 1 {
		t.Fatalf("terminal.blocked events=%d, want one reminder", blocked)
	}

	// Marking it read does not lift it.
	read := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/read",
		map[string]any{}, h.writeHeaders(csrf, "read-1"))
	if read.status != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", read.status, read.body)
	}
	if read.data()["read_lifts"].(bool) || !read.data()["still_pending"].(bool) {
		t.Fatalf("read response: %s", read.body)
	}
	afterRead := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	if got, _ := afterRead.data()["items"].([]any); len(got) != 1 {
		t.Fatal("a read block left the inbox")
	}
	readBlock := afterRead.data()["items"].([]any)[0].(map[string]any)["block"].(map[string]any)
	if readBlock["state"].(string) != "read" || readBlock["pending"].(bool) != true {
		t.Fatalf("block after read: %v", readBlock)
	}

	// Resolving needs a reason and moves it out of the pending set.
	noReason := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/resolve",
		map[string]any{}, h.writeHeaders(csrf, "resolve-0"))
	if noReason.status != http.StatusUnprocessableEntity {
		t.Fatalf("resolve without a reason: status=%d body=%s", noReason.status, noReason.body)
	}
	resolve := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/resolve",
		map[string]string{"reason": "用户已在终端里确认权限"}, h.writeHeaders(csrf, "resolve-1"))
	if resolve.status != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", resolve.status, resolve.body)
	}
	afterResolve := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	if got, _ := afterResolve.data()["items"].([]any); len(got) != 0 {
		t.Fatalf("a resolved block is still pending: %s", afterResolve.body)
	}
	// It stays in the session's block list as history.
	history := h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-1/blocks", nil, nil)
	if list, _ := history.data()["blocks"].([]any); len(list) != 1 {
		t.Fatalf("block history: %s", history.body)
	}
	// Resolving twice is refused: a recurrence is a new occurrence.
	second := h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/resolve",
		map[string]string{"reason": "重复解除"}, h.writeHeaders(csrf, "resolve-2"))
	if second.status != http.StatusConflict {
		t.Fatalf("second resolve: status=%d body=%s", second.status, second.body)
	}

	// A recurrence reminds again and keeps the old episode as history.
	term.Block("agent_permission", "occ-2", "等待权限确认（复发）")
	waitFor(t, func() bool {
		resp := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
		list, _ := resp.data()["items"].([]any)
		return len(list) == 1
	})
	recurred := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	recurredBlock := recurred.data()["items"].([]any)[0].(map[string]any)["block"].(map[string]any)
	if recurredBlock["occurrence_no"].(float64) != 2 {
		t.Fatalf("recurrence occurrence_no=%v", recurredBlock["occurrence_no"])
	}
	events = h.do(http.MethodGet, "/api/v1/events?after=0&limit=200", nil, nil)
	stored, _ = events.data()["events"].([]any)
	blocked, recurrence := 0, 0
	for _, raw := range stored {
		ev := raw.(map[string]any)
		if ev["kind"].(string) != "terminal.blocked" {
			continue
		}
		blocked++
		payload := ev["payload"].(map[string]any)
		if payload["recurrence"].(bool) {
			recurrence++
		}
		if payload["read_lifts"].(bool) {
			t.Fatal("a reminder claims that reading lifts the block")
		}
	}
	if blocked != 2 || recurrence != 1 {
		t.Fatalf("terminal.blocked events=%d (recurrences=%d), want 2 with one recurrence", blocked, recurrence)
	}
	// The four kinds and their history are readable per session.
	factsResp := h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-1/facts", nil, nil)
	if factsResp.status != http.StatusOK {
		t.Fatalf("facts: status=%d body=%s", factsResp.status, factsResp.body)
	}
	fourKinds := factsResp.data()["facts"].(map[string]any)["facts"].(map[string]any)
	if fourKinds["delivery"].(map[string]any)["status"].(string) != terminal.StatusDeliveryNone {
		t.Fatalf("delivery fact=%v", fourKinds["delivery"])
	}
	recorded, _ := factsResp.data()["facts"].(map[string]any)["history"].([]any)
	if len(recorded) < 4 {
		t.Fatalf("fact history has %d rows, want one per observation", len(recorded))
	}
}

func TestTerminalFramesAreNeverStoredOrLogged(t *testing.T) {
	// 输入不落日志也不落库：审计只记拒绝原因，不记终端内容。
	h, _, term := newTerminalHarness(t, nil)
	csrf := h.mustBootstrap()
	conn, attached, _ := h.mustDialTerminal(csrf, "ses-1", "conn-a")
	secret := "输入内容不应出现在日志里"
	h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: "ses-1", ConnectionID: attached.ConnectionID,
		Data: []byte(secret),
	})
	if denial, ok := h.readTerminalType(conn, terminal.MsgError); !ok || denial.Code != terminal.DenyNotWriter {
		t.Fatalf("denial: %+v", denial)
	}
	// The refusal is audited by reason only.
	waitFor(t, func() bool {
		return strings.Contains(h.auditDump(), terminal.DenyNotWriter)
	})
	if strings.Contains(h.auditDump(), secret) {
		t.Fatal("the refused frame's bytes reached the audit trail")
	}
	if strings.Contains(h.logBuf.String(), secret) {
		t.Fatal("the refused frame's bytes reached the log")
	}
	// And the node never saw them.
	if term.InputFrames() != 0 {
		t.Fatalf("node received %d input frames", term.InputFrames())
	}
}

// waitFor polls a condition with a bounded wait.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached in time")
}

// auditDump renders the audit trail for assertions that it holds no screen and
// no input.
func (h *harness) auditDump() string {
	h.t.Helper()
	rows, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "", 500)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row.Action)
		b.WriteString("|")
		b.WriteString(row.Summary)
		b.WriteString("\n")
	}
	return b.String()
}

// encodeFrameData is the browser side encoding: raw bytes, base64 in JSON.
func encodeFrameData(p []byte) string { return base64.StdEncoding.EncodeToString(p) }
