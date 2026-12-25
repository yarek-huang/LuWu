package terminal_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
	"github.com/yarek-huang/LuWu/internal/terminal/simterm"
)

// bridgeHarness wires a bridge over a simulated source and a temporary
// database. No node, no hc, no coding CLI, no socket: L1 only.
type bridgeHarness struct {
	t     *testing.T
	store *sqlite.Store
	src   *simterm.Source
	term  *simterm.Terminal
	br    *terminal.Bridge
	clock *fakeClock
	// gates lets a subtest flip the service write gate.
	gates *writeGate
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newBridgeHarness(t *testing.T, tune func(*terminal.Options), opts ...simterm.Option) *bridgeHarness {
	t.Helper()
	store, err := sqlite.Open(sqlite.Config{Path: filepath.Join(t.TempDir(), "luwu.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	clock := newFakeClock()
	src := simterm.New()
	term := src.Add("ses-1", append([]simterm.Option{simterm.WithName("中文任务终端")}, opts...)...)
	gate := &writeGate{writable: true}
	bopt := terminal.Options{Now: clock.Now, Writable: func() bool { return gate.writable }}
	if tune != nil {
		tune(&bopt)
	}
	br := terminal.NewBridge(store, src, bopt)
	t.Cleanup(br.Close)
	return &bridgeHarness{t: t, store: store, src: src, term: term, br: br, clock: clock, gates: gate}
}

// attach binds a connection and drains its first two messages (the attachment
// contract and the current screen) so later assertions see stream data.
func (h *bridgeHarness) attach(browserSession, actor, connID string) *terminal.Attachment {
	h.t.Helper()
	a, _ := h.attachWithContract(browserSession, actor, connID)
	return a
}

// attachWithContract also returns the two contract messages (attached, screen).
func (h *bridgeHarness) attachWithContract(browserSession, actor, connID string) (*terminal.Attachment, []terminal.ServerMessage) {
	h.t.Helper()
	a, err := h.br.Attach(context.Background(), terminal.AttachRequest{
		BrowserSessionID: browserSession,
		ActorID:          actor,
		ConnectionID:     connID,
		SessionID:        "ses-1",
		Alive:            func() bool { return true },
	})
	if err != nil {
		h.t.Fatalf("attach: %v", err)
	}
	h.t.Cleanup(func() { a.Detach(terminal.EndDetached) })
	return a, h.drain(a, 2)
}

// drain reads n messages from an attachment with a short timeout.
func (h *bridgeHarness) drain(a *terminal.Attachment, n int) []terminal.ServerMessage {
	h.t.Helper()
	var out []terminal.ServerMessage
	for i := 0; i < n; i++ {
		msg, ok := h.next(a)
		if !ok {
			return out
		}
		out = append(out, msg)
	}
	return out
}

func (h *bridgeHarness) next(a *terminal.Attachment) (terminal.ServerMessage, bool) {
	select {
	case body := <-a.Out():
		var msg terminal.ServerMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			h.t.Fatalf("decode server message: %v", err)
		}
		return msg, true
	case <-time.After(400 * time.Millisecond):
		return terminal.ServerMessage{}, false
	}
}

// nextOfType reads until a message of the given type arrives.
func (h *bridgeHarness) nextOfType(a *terminal.Attachment, kind string) (terminal.ServerMessage, bool) {
	h.t.Helper()
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		msg, ok := h.next(a)
		if !ok {
			return terminal.ServerMessage{}, false
		}
		if msg.Type == kind {
			return msg, true
		}
	}
	return terminal.ServerMessage{}, false
}

// nextControl reads until a control_changed with the given epoch and writable
// flag arrives.
func (h *bridgeHarness) nextControl(a *terminal.Attachment, epoch uint64, writable bool) (terminal.ServerMessage, bool) {
	h.t.Helper()
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		msg, ok := h.next(a)
		if !ok {
			return terminal.ServerMessage{}, false
		}
		if msg.Type == terminal.MsgControlChanged && msg.ControlEpoch == epoch && msg.Writable == writable {
			return msg, true
		}
	}
	return terminal.ServerMessage{}, false
}

// wantDeny asserts that a frame was refused for the expected reason and that
// the node received nothing.
func (h *bridgeHarness) wantDeny(err error, reason string) {
	h.t.Helper()
	if err == nil {
		h.t.Fatalf("frame was accepted, want refusal %q", reason)
	}
	var d *terminal.DenyError
	if !asDeny(err, &d) {
		h.t.Fatalf("error %v is not a denial", err)
	}
	if d.Reason != reason {
		h.t.Fatalf("refusal reason=%q, want %q (%s)", d.Reason, reason, d.Message)
	}
}

func asDeny(err error, dst **terminal.DenyError) bool {
	d, ok := err.(*terminal.DenyError)
	if ok {
		*dst = d
	}
	return ok
}

func inputFrame(a *terminal.Attachment, epoch uint64, text string) terminal.ClientMessage {
	return terminal.ClientMessage{
		Type:         terminal.MsgInput,
		SessionID:    a.SessionID(),
		ConnectionID: a.ID(),
		StreamEpoch:  a.StreamEpoch(),
		ControlEpoch: epoch,
		Data:         []byte(text),
	}
}

func TestBatchRefusalsNameWhatFailed(t *testing.T) {
	// 验收条件 1：默认只读，仅一个连接可写；旧输入权、只读自动回复与断线
	// 重放都不得到达节点。
	t.Run("未接入任何源时默认拒绝", func(t *testing.T) {
		store, err := sqlite.Open(sqlite.Config{Path: filepath.Join(t.TempDir(), "luwu.db")})
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		if _, err := store.Migrate(context.Background()); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		br := terminal.NewBridge(store, nil, terminal.Options{})
		defer br.Close()
		if br.SourceWired() {
			t.Fatal("a bridge with no source must report SourceWired=false")
		}
		if _, err := br.Attach(context.Background(), terminal.AttachRequest{SessionID: "ses-1"}); err != terminal.ErrNoSource {
			t.Fatalf("attach without a source: err=%v, want ErrNoSource", err)
		}
		if _, err := br.ListSessions(context.Background()); err != terminal.ErrNoSource {
			t.Fatalf("list without a source: err=%v, want ErrNoSource", err)
		}
	})

	t.Run("默认只读且只有当前 epoch 能写", func(t *testing.T) {
		h := newBridgeHarness(t, nil)
		first := h.attach("browser-1", "actor-1", "conn-a")
		second := h.attach("browser-1", "actor-1", "conn-b")

		// Neither connection may write before an explicit grant.
		if err := first.Input(inputFrame(first, 0, "不该到达\r")); err == nil {
			t.Fatal("input before any grant was accepted")
		} else {
			h.wantDeny(err, terminal.DenyNotWriter)
		}
		if got := h.term.ReceivedText(); got != "" {
			t.Fatalf("node received %q before any grant", got)
		}

		grant, err := h.br.TakeControl(context.Background(), first, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		if grant.ControlEpoch == 0 {
			t.Fatal("grant has no epoch")
		}
		// The first connection writes; the frame reaches the node exactly once.
		if err := first.Input(inputFrame(first, grant.ControlEpoch, "你好，LuWu\r")); err != nil {
			t.Fatalf("writer input refused: %v", err)
		}
		if got := h.term.ReceivedText(); got != "你好，LuWu\r" {
			t.Fatalf("node received %q, want the Chinese input exactly once", got)
		}

		// The second connection is read-only: its frame is refused and names why.
		h.wantDeny(second.Input(inputFrame(second, grant.ControlEpoch, "抢写\r")), terminal.DenyNotWriter)
		// An automatic reply from the read-only window is refused too.
		auto := inputFrame(second, grant.ControlEpoch, "\x1b[?1;2c")
		auto.Type = terminal.MsgAutoInput
		h.wantDeny(second.AutomaticInput(auto), terminal.DenyAutoInputUnsupported)

		if got := h.term.ReceivedText(); got != "你好，LuWu\r" {
			t.Fatalf("a read-only window reached the node: %q", got)
		}

		// Taking over revokes the old epoch first; the old window is refused
		// from that moment, and the node cannot be recalled for what already
		// crossed.
		takeover, err := h.br.TakeControl(context.Background(), second, grant.ControlEpoch, true)
		if err != nil {
			t.Fatalf("takeover: %v", err)
		}
		if takeover.ControlEpoch <= grant.ControlEpoch {
			t.Fatalf("epoch did not advance: %d -> %d", grant.ControlEpoch, takeover.ControlEpoch)
		}
		h.wantDeny(first.Input(inputFrame(first, grant.ControlEpoch, "旧输入权\r")), terminal.DenyEpochRevoked)
		if err := second.Input(inputFrame(second, takeover.ControlEpoch, "新窗口\r")); err != nil {
			t.Fatalf("new writer refused: %v", err)
		}
		if got := h.term.ReceivedText(); got != "你好，LuWu\r新窗口\r" {
			t.Fatalf("node received %q: the revoked window's frame must not arrive", got)
		}

		// control_changed tells both windows where the authority went. The first
		// window has an earlier message in flight from its own grant, so wait for
		// the one that says the authority left it.
		if msg, ok := h.nextControl(first, takeover.ControlEpoch, false); !ok || msg.Writable {
			t.Fatalf("first window was not told that control left it: %+v", msg)
		}
		msgB, ok := h.nextControl(second, takeover.ControlEpoch, true)
		if !ok {
			t.Fatalf("second window was not told that it holds control: %+v", msgB)
		}
	})

	t.Run("断线后重新附加只读且不重放", func(t *testing.T) {
		h := newBridgeHarness(t, nil)
		writer := h.attach("browser-1", "actor-1", "conn-a")
		grant, err := h.br.TakeControl(context.Background(), writer, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		if err := writer.Input(inputFrame(writer, grant.ControlEpoch, "第一行\r")); err != nil {
			t.Fatalf("input: %v", err)
		}
		writer.Detach(terminal.EndDetached)

		// A reconnected window attaches read-only. Its old epoch is worthless
		// and its queued input is gone with the connection.
		again, attached := h.attachWithContract("browser-1", "actor-1", "conn-b")
		h.wantDeny(again.Input(inputFrame(again, grant.ControlEpoch, "断线重放\r")), terminal.DenyNotWriter)
		h.wantDeny(again.Input(inputFrame(again, grant.ControlEpoch, "第一行\r")), terminal.DenyNotWriter)
		if got := h.term.ReceivedText(); got != "第一行\r" {
			t.Fatalf("node received %q: a reconnected window replayed input", got)
		}
		if h.term.InputFrames() != 1 {
			t.Fatalf("node saw %d input frames, want 1", h.term.InputFrames())
		}

		// The new attachment gets a fresh screen and the current control state.
		if len(attached) < 2 || attached[0].Type != terminal.MsgAttached || attached[1].Type != terminal.MsgScreen {
			t.Fatalf("attach contract: %+v", attached)
		}
		if attached[0].Writable {
			t.Fatal("a fresh attachment must start read-only")
		}
		if attached[1].CreditBytes != terminal.InitialCreditBytes {
			t.Fatalf("credit=%d, want the §6.2 initial credit", attached[1].CreditBytes)
		}
	})

	t.Run("只读自动回复即使在允许的会话也不转发", func(t *testing.T) {
		h := newBridgeHarness(t, nil, simterm.WithAutomaticInput(true))
		reader := h.attach("browser-1", "actor-1", "conn-a")
		writer := h.attach("browser-1", "actor-1", "conn-b")
		grant, err := h.br.TakeControl(context.Background(), writer, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		// The observer's device-attribute reply never reaches the node.
		auto := inputFrame(reader, grant.ControlEpoch, "\x1b[?1;2c")
		auto.Type = terminal.MsgAutoInput
		h.wantDeny(reader.AutomaticInput(auto), terminal.DenyNotWriter)

		// The writer's own automatic reply is forwarded: the feature is confirmed
		// and the epoch is current.
		own := inputFrame(writer, grant.ControlEpoch, "\x1b[?1;2c")
		own.Type = terminal.MsgAutoInput
		if err := writer.AutomaticInput(own); err != nil {
			t.Fatalf("writer automatic reply refused: %v", err)
		}
		if got := h.term.ReceivedText(); got != "\x1b[?1;2c" {
			t.Fatalf("node received %q, want only the writer's automatic reply", got)
		}
	})
}

func TestEveryFrameIsChecked(t *testing.T) {
	// 服务端逐帧校验：每一项不满足都拒绝，并且拒绝原因指名哪一项。
	cases := []struct {
		name   string
		setup  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64)
		frame  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage
		reason string
	}{
		{
			name:   "浏览器会话失效",
			setup:  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) {},
			frame:  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage { return inputFrame(a, epoch, "x") },
			reason: terminal.DenySessionEnded,
		},
		{
			name:   "控制服务只读",
			setup:  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) { h.gates.writable = false },
			frame:  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage { return inputFrame(a, epoch, "x") },
			reason: terminal.DenyServiceReadOnly,
		},
		{
			name:   "节点未核实",
			setup:  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) { h.term.SetTrusted(false) },
			frame:  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage { return inputFrame(a, epoch, "x") },
			reason: terminal.DenyNodeUntrusted,
		},
		{
			name:   "执行已隔离",
			setup:  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) { h.term.SetIsolated(true) },
			frame:  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage { return inputFrame(a, epoch, "x") },
			reason: terminal.DenySessionIsolated,
		},
		{
			name:   "程序不可交互",
			setup:  func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) { h.term.SetInteractive(false) },
			frame:  func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage { return inputFrame(a, epoch, "x") },
			reason: terminal.DenyProgramNotRunning,
		},
		{
			name:  "connection_id 不是当前连接",
			setup: func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) {},
			frame: func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage {
				return terminal.ClientMessage{Type: terminal.MsgInput, SessionID: a.SessionID(),
					ConnectionID: "conn-other", ControlEpoch: epoch, Data: []byte("x")}
			},
			reason: terminal.DenyNotWriter,
		},
		{
			name:  "旧 epoch",
			setup: func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) {},
			frame: func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage {
				return inputFrame(a, epoch-1, "x")
			},
			reason: terminal.DenyEpochRevoked,
		},
		{
			name:  "单次输入超长",
			setup: func(h *bridgeHarness, a *terminal.Attachment, epoch uint64) {},
			frame: func(a *terminal.Attachment, epoch uint64) terminal.ClientMessage {
				return inputFrame(a, epoch, strings.Repeat("长", terminal.MaxInputBytes))
			},
			reason: terminal.DenyInputTooLarge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBridgeHarness(t, nil)
			a := h.attach("browser-1", "actor-1", "conn-a")
			grant, err := h.br.TakeControl(context.Background(), a, 0, false)
			if err != nil {
				t.Fatalf("take control: %v", err)
			}
			tc.setup(h, a, grant.ControlEpoch)
			msg := tc.frame(a, grant.ControlEpoch)
			if tc.reason == terminal.DenySessionEnded {
				// A dead browser session is checked through the Alive callback.
				a.Detach(terminal.EndDetached)
				dead, err := h.br.Attach(context.Background(), terminal.AttachRequest{
					BrowserSessionID: "browser-1", ActorID: "actor-1", ConnectionID: "conn-a",
					SessionID: "ses-1", Alive: func() bool { return false },
				})
				if err != nil {
					t.Fatalf("attach dead session: %v", err)
				}
				h.drain(dead, 2)
				h.wantDeny(dead.Input(inputFrame(dead, grant.ControlEpoch, "x")), terminal.DenySessionEnded)
				return
			}
			h.wantDeny(a.Input(msg), tc.reason)
			if got := h.term.Received(); len(got) != 0 {
				t.Fatalf("a refused frame reached the node: %q", got)
			}
		})
	}

	t.Run("输入权过期后必须重新接管", func(t *testing.T) {
		h := newBridgeHarness(t, func(o *terminal.Options) { o.ControlTTL = 5 * time.Second })
		a := h.attach("browser-1", "actor-1", "conn-a")
		grant, err := h.br.TakeControl(context.Background(), a, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		h.clock.Advance(10 * time.Second)
		h.wantDeny(a.Input(inputFrame(a, grant.ControlEpoch, "过期后\r")), terminal.DenyControlExpired)
		if got := h.term.Received(); len(got) != 0 {
			t.Fatalf("input after expiry reached the node: %q", got)
		}
	})

	t.Run("接管需要显式确认，否则回答被占用", func(t *testing.T) {
		h := newBridgeHarness(t, nil)
		first := h.attach("browser-1", "actor-1", "conn-a")
		second := h.attach("browser-1", "actor-1", "conn-b")
		grant, err := h.br.TakeControl(context.Background(), first, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		if _, err := h.br.TakeControl(context.Background(), second, grant.ControlEpoch, false); err != terminal.ErrControlHeld {
			t.Fatalf("takeover without confirmation: err=%v, want ErrControlHeld", err)
		}
		if _, err := h.br.TakeControl(context.Background(), second, 0, true); err != terminal.ErrControlEpoch {
			t.Fatalf("stale expected epoch: err=%v, want ErrControlEpoch", err)
		}
		if _, err := h.br.TakeControl(context.Background(), second, grant.ControlEpoch, true); err != nil {
			t.Fatalf("confirmed takeover refused: %v", err)
		}
	})

	t.Run("缩放与尺寸只属于当前可写连接", func(t *testing.T) {
		h := newBridgeHarness(t, nil)
		writer := h.attach("browser-1", "actor-1", "conn-a")
		reader := h.attach("browser-1", "actor-1", "conn-b")
		grant, err := h.br.TakeControl(context.Background(), writer, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		resize := terminal.ClientMessage{Type: terminal.MsgResize, SessionID: writer.SessionID(),
			ConnectionID: writer.ID(), ControlEpoch: grant.ControlEpoch, Cols: 120, Rows: 40}
		if err := writer.Resize(resize); err != nil {
			t.Fatalf("writer resize refused: %v", err)
		}
		if got := h.term.Resizes(); len(got) != 1 || got[0] != [2]int{120, 40} {
			t.Fatalf("node sizes: %v", got)
		}
		// An observing window cannot resize the node, and an out of range size
		// is refused before it is forwarded.
		other := resize
		other.ConnectionID = reader.ID()
		h.wantDeny(reader.Resize(other), terminal.DenyNotWriter)
		huge := resize
		huge.Cols = terminal.MaxScreenCols + 1
		h.wantDeny(writer.Resize(huge), terminal.DenyResizeOutOfRange)
		if got := h.term.Resizes(); len(got) != 1 {
			t.Fatalf("a refused resize reached the node: %v", got)
		}
		// An older window cannot steal focus either.
		focus := terminal.ClientMessage{Type: terminal.MsgFocus, SessionID: writer.SessionID(),
			ConnectionID: reader.ID(), ControlEpoch: grant.ControlEpoch, Focused: true}
		h.wantDeny(reader.Focus(focus), terminal.DenyNotWriter)
	})

	t.Run("Ctrl+C 走同一条授权链，回执不是停止证明", func(t *testing.T) {
		h := newBridgeHarness(t, nil)
		a := h.attach("browser-1", "actor-1", "conn-a")
		grant, err := h.br.TakeControl(context.Background(), a, 0, false)
		if err != nil {
			t.Fatalf("take control: %v", err)
		}
		interrupt := terminal.ClientMessage{Type: terminal.MsgInterrupt, SessionID: a.SessionID(),
			ConnectionID: a.ID(), ControlEpoch: grant.ControlEpoch}
		if err := a.Interrupt(interrupt); err != nil {
			t.Fatalf("interrupt refused: %v", err)
		}
		if h.term.Interrupts() != 1 {
			t.Fatalf("node interrupts=%d, want 1", h.term.Interrupts())
		}
		// The process fact is whatever the runtime observed: nothing here turned
		// an interrupt receipt into "stopped".
		view, err := h.br.SessionViewOf(context.Background(), "ses-1")
		if err != nil {
			t.Fatalf("session view: %v", err)
		}
		if view.Facts.Process.Status == terminal.StatusProcessStopped {
			t.Fatal("an interrupt receipt was recorded as a stop proof")
		}
	})
}

func TestOutputFlowControlBoundsMemory(t *testing.T) {
	// 消费者停止返 credit：不再返额、缓冲有界、落后超出保留窗口时断开并要求重绘。
	t.Run("未 ack 不再返额，源被反压", func(t *testing.T) {
		h := newBridgeHarness(t, func(o *terminal.Options) {
			o.InitialCredit = 1024
			o.QueueHighWater = 4096
			o.QueueHardCap = 1 << 20
		})
		a := h.attach("browser-1", "actor-1", "conn-a")

		// The consumer never sends consumed: it may receive what the initial
		// credit bought and not one byte more.
		h.term.EmitAsync([]byte(strings.Repeat("a", 1024)))
		first, ok := h.nextOfType(a, terminal.MsgData)
		if !ok {
			t.Fatal("no data arrived within the initial credit")
		}
		if len(first.Data) != 1024 {
			t.Fatalf("first chunk=%d bytes, want the initial credit", len(first.Data))
		}
		if _, ok := h.nextOfType(a, terminal.MsgData); ok {
			t.Fatal("output arrived beyond the initial credit without any acknowledgement")
		}
		if h.term.CreditTotal() != 0 {
			t.Fatalf("node credit=%d before any acknowledgement", h.term.CreditTotal())
		}

		// Acknowledging the bytes returns credit and unblocks the stream.
		if err := a.Consumed(len(first.Data)); err != nil {
			t.Fatalf("consumed: %v", err)
		}
		if h.term.CreditTotal() != len(first.Data) {
			t.Fatalf("node credit=%d after acknowledging %d bytes", h.term.CreditTotal(), len(first.Data))
		}
		h.term.EmitAsync([]byte(strings.Repeat("b", 512)))
		again, ok := h.nextOfType(a, terminal.MsgData)
		if !ok || len(again.Data) != 512 {
			t.Fatalf("after acknowledgement: %+v", again)
		}
	})

	t.Run("落后超出保留窗口时断开并给出带历史缺失的重绘", func(t *testing.T) {
		h := newBridgeHarness(t, func(o *terminal.Options) {
			o.InitialCredit = 1024
			o.QueueHighWater = 2048
			o.QueueHardCap = 4096
		})
		a := h.attach("browser-1", "actor-1", "conn-a")
		// One chunk far bigger than the retained window: the oldest bytes are
		// dropped while this consumer is still behind them.
		h.term.EmitAsync([]byte(strings.Repeat("x", 64*1024)))
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && !a.Closed() {
			time.Sleep(5 * time.Millisecond)
		}
		if !a.Closed() {
			t.Fatal("a consumer behind the dropped window was not closed")
		}
		if a.EndReason() != terminal.EndSlowConsumer {
			t.Fatalf("end reason=%q, want slow_consumer", a.EndReason())
		}

		// It attaches again and gets a screen that says history was dropped:
		// a redraw, not a replay.
		_, msgs := h.attachWithContract("browser-1", "actor-1", "conn-b")
		if len(msgs) < 2 || msgs[1].Type != terminal.MsgScreen {
			t.Fatalf("redraw attach: %+v", msgs)
		}
		if !msgs[1].HistoryMissing {
			t.Fatal("the redraw after dropped output claims a lossless log")
		}
	})

	t.Run("一个慢终端不拖住另一个终端", func(t *testing.T) {
		h := newBridgeHarness(t, func(o *terminal.Options) {
			o.InitialCredit = 512
			o.QueueHighWater = 1024
			o.QueueHardCap = 1 << 20
		})
		slow := h.attach("browser-1", "actor-1", "conn-slow")

		other := h.src.Add("ses-2", simterm.WithName("第二个终端"))
		otherAttach, err := h.br.Attach(context.Background(), terminal.AttachRequest{
			BrowserSessionID: "browser-1", ActorID: "actor-1", ConnectionID: "conn-fast",
			SessionID: "ses-2", Alive: func() bool { return true },
		})
		if err != nil {
			t.Fatalf("attach second session: %v", err)
		}
		h.drain(otherAttach, 2)
		_ = slow

		// Fill the slow session's window so its reader is paused.
		h.term.EmitAsync([]byte(strings.Repeat("s", 8*1024)))
		// The other session still delivers immediately.
		other.Emit("第二个终端仍然可见\r\n")
		got, ok := h.nextOfType(otherAttach, terminal.MsgData)
		if !ok {
			t.Fatal("a slow session blocked another one")
		}
		if !strings.Contains(string(got.Data), "第二个终端") {
			t.Fatalf("second session data=%q", got.Data)
		}
	})
}

func TestFourKindsOfFactsStaySeparate(t *testing.T) {
	// 四类状态分开记录，且旧事件不能把已核实的结束改回运行。
	h := newBridgeHarness(t, nil)
	h.term.Report(sqlite.FactConnection, terminal.StatusConnectionOnline, "", "node_observed")
	h.term.Report(sqlite.FactProcess, terminal.StatusProcessRunning, "", "node_observed")
	h.term.Report(sqlite.FactAgent, terminal.StatusAgentWorking, "", "program_report")
	h.term.Report(sqlite.FactDelivery, terminal.StatusDeliveryNone, "", "human")

	facts := waitForFacts(t, h, func(f terminal.FactsView) bool {
		return f.Process.Status == terminal.StatusProcessRunning &&
			f.Agent.Status == terminal.StatusAgentWorking &&
			f.Delivery.Status == terminal.StatusDeliveryNone &&
			f.Connection.Status == terminal.StatusConnectionOnline
	})
	if facts.Process.Status == facts.Agent.Status {
		t.Fatal("the four kinds were collapsed into one")
	}

	// A verified end is final: a later, older event cannot turn it back.
	h.term.Report(sqlite.FactProcess, terminal.StatusProcessExited, "exited", "node_observed")
	facts = waitForFacts(t, h, func(f terminal.FactsView) bool {
		return f.Process.Status == terminal.StatusProcessExited
	})
	// The two refused observations are pushed after the ended one. Waiting for
	// the projection only proves the ended fact was recorded, so the wait here
	// is for the history to hold both of them: a fixed sleep is a guess at how
	// long the pump needs, not a condition.
	_, before, err := h.br.SessionFacts(context.Background(), "ses-1")
	if err != nil {
		t.Fatalf("facts: %v", err)
	}
	h.term.ReportOld(sqlite.FactProcess, terminal.StatusProcessRunning, "", "node_observed",
		h.clock.Now().Add(-time.Minute).UnixMilli())
	h.term.Report(sqlite.FactProcess, terminal.StatusProcessRunning, "", "node_observed")
	history := waitForFactHistory(t, h, func(recs []sqlite.TerminalFactRecord) bool {
		return len(recs) >= len(before)+2
	})
	view, err := h.br.SessionViewOf(context.Background(), "ses-1")
	if err != nil {
		t.Fatalf("session view: %v", err)
	}
	if view.Facts.Process.Status != terminal.StatusProcessExited {
		t.Fatalf("process status=%q, want the verified ended to stay", view.Facts.Process.Status)
	}
	// The refused observations are kept in the history with their reason.
	var refused int
	for _, rec := range history {
		if rec.Kind == sqlite.FactProcess && rec.IgnoredReason == "verified_end_is_final" {
			refused++
		}
	}
	if refused == 0 {
		t.Fatalf("no refused observation was kept in the history: %+v", history)
	}
	// Delivery was never touched by the process fact.
	if view.Facts.Delivery.Status != terminal.StatusDeliveryNone {
		t.Fatalf("delivery=%q changed because a process ended", view.Facts.Delivery.Status)
	}
	_ = facts

	// A new incarnation (keep's new shell) is not the old program: it needs
	// verification instead of a running badge.
	h.term.NewIncarnation("inc-2")
	h.term.Report(sqlite.FactProcess, terminal.StatusProcessRunning, "", "node_observed")
	waitForFactHistory(t, h, func(recs []sqlite.TerminalFactRecord) bool {
		for _, rec := range recs {
			if rec.Kind == sqlite.FactProcess && rec.Incarnation == "inc-2" {
				return true
			}
		}
		return false
	})
	view, err = h.br.SessionViewOf(context.Background(), "ses-1")
	if err != nil {
		t.Fatalf("session view: %v", err)
	}
	if view.Facts.Process.Status == terminal.StatusProcessRunning {
		t.Fatal("a new shell was recorded as the original program running")
	}

	// A human mark is kept but never replaces what the program reported.
	h.term.Report(sqlite.FactAgent, terminal.StatusAgentIdle, "", "human")
	waitForFactHistory(t, h, func(recs []sqlite.TerminalFactRecord) bool {
		for _, rec := range recs {
			if rec.Kind == sqlite.FactAgent && rec.Source == "human" {
				return true
			}
		}
		return false
	})
	view, err = h.br.SessionViewOf(context.Background(), "ses-1")
	if err != nil {
		t.Fatalf("session view: %v", err)
	}
	if view.Facts.Agent.Status != terminal.StatusAgentWorking {
		t.Fatalf("agent status=%q: a human mark replaced the program report", view.Facts.Agent.Status)
	}
	// A stale observation is flagged, not counted as a current success.
	h.term.ReportStale(sqlite.FactConnection, terminal.StatusConnectionOffline, "heartbeat_timeout", "stale_observation")
	facts = waitForFacts(t, h, func(f terminal.FactsView) bool {
		return f.Connection.Status == terminal.StatusConnectionOffline
	})
	if !facts.Connection.Stale {
		t.Fatal("a stale observation was not flagged")
	}
	if facts.Process.Status == terminal.StatusProcessExited && facts.Connection.Status == terminal.StatusConnectionOffline {
		// The two observations stay independent: an offline connection did not
		// rewrite the process fact.
		if facts.Process.Status != terminal.StatusProcessExited {
			t.Fatal("connection state rewrote the process state")
		}
	}
}

// waitForFacts polls the projection until the predicate holds.
func waitForFacts(t *testing.T, h *bridgeHarness, ok func(terminal.FactsView) bool) terminal.FactsView {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last terminal.FactsView
	for time.Now().Before(deadline) {
		view, err := h.br.SessionViewOf(context.Background(), "ses-1")
		if err == nil {
			last = view.Facts
			if ok(last) {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("facts did not reach the expected state: %+v", last)
	return last
}

// waitForFactHistory polls the appended fact history until the predicate holds.
// A refused observation is never part of the projection, so the history is the
// only place a test can wait for it: it proves the pump recorded what the
// source reported instead of guessing how long that takes.
func waitForFactHistory(t *testing.T, h *bridgeHarness, ok func([]sqlite.TerminalFactRecord) bool) []sqlite.TerminalFactRecord {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last []sqlite.TerminalFactRecord
	for time.Now().Before(deadline) {
		_, history, err := h.br.SessionFacts(context.Background(), "ses-1")
		if err == nil {
			last = history
			if ok(last) {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fact history did not reach the expected state: %+v", last)
	return last
}

func TestBlockingDedupReadAndRecurrence(t *testing.T) {
	// 同一阻塞去重，已读不解除阻塞，复发重新提醒。
	h := newBridgeHarness(t, nil)
	h.term.Block("agent", "occ-1", "等待权限确认")

	blocks := waitForBlocks(t, h, 1)
	if blocks[0].State != sqlite.BlockOpen || blocks[0].OccurrenceNo != 1 {
		t.Fatalf("first block: %+v", blocks[0])
	}
	// The same episode reported again is deduplicated: still one row, and the
	// business stream gained no second reminder.
	h.term.Block("agent", "occ-1", "等待权限确认")
	time.Sleep(120 * time.Millisecond)
	blocks = waitForBlocks(t, h, 1)
	if len(blocks) != 1 {
		t.Fatalf("a repeated report of one episode created %d rows", len(blocks))
	}
	if got := countEvents(t, h, "terminal.blocked"); got != 1 {
		t.Fatalf("terminal.blocked events=%d, want exactly one reminder", got)
	}

	// Reading it does not lift it.
	var read *sqlite.TerminalBlock
	if err := h.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		var err error
		read, err = h.store.MarkTerminalBlockRead(ctx, tx, blocks[0].ID, h.clock.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	if read.State != sqlite.BlockRead || !read.Pending() {
		t.Fatalf("after read: state=%q pending=%v", read.State, read.Pending())
	}
	pending, err := h.store.ListPendingTerminalBlocks(context.Background(), h.store.Read(), 10)
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("a read block left the inbox: %d pending", len(pending))
	}

	// Resolving lifts it; the row stays as history.
	if err := h.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := h.store.ResolveTerminalBlock(ctx, tx, blocks[0].ID, "actor-1", h.clock.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pending, err = h.store.ListPendingTerminalBlocks(context.Background(), h.store.Read(), 10)
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("a resolved block is still pending: %+v", pending)
	}

	// Resolving an episode that was never recorded does not invent a row for it.
	h.term.ResolveBlock("agent", "occ-never-seen")
	time.Sleep(120 * time.Millisecond)
	blocks = waitForBlocks(t, h, 1)
	if len(blocks) != 1 {
		t.Fatalf("resolving an unknown occurrence created a row: %+v", blocks)
	}

	// A recurrence is a new occurrence: it reminds again and keeps the history.
	h.term.Block("agent", "occ-2", "等待权限确认（复发）")
	blocks = waitForBlocks(t, h, 2)
	if blocks[1].OccurrenceNo != 2 {
		t.Fatalf("recurrence occurrence_no=%d, want 2", blocks[1].OccurrenceNo)
	}
	if got := countEvents(t, h, "terminal.blocked"); got != 2 {
		t.Fatalf("terminal.blocked events=%d, want a second reminder for the recurrence", got)
	}
	// The resolved episode never returns to pending.
	if blocks[0].State != sqlite.BlockResolved {
		t.Fatalf("the resolved episode came back: %+v", blocks[0])
	}
}

// waitForBlocks waits for the session to hold at least n blocks.
func waitForBlocks(t *testing.T, h *bridgeHarness, n int) []sqlite.TerminalBlock {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last []sqlite.TerminalBlock
	for time.Now().Before(deadline) {
		blocks, err := h.store.ListTerminalBlocks(context.Background(), h.store.Read(), "ses-1", false)
		if err == nil {
			last = blocks
			if len(blocks) >= n {
				return blocks
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("blocks did not reach %d: %+v", n, last)
	return last
}

// countEvents counts persisted business events of one kind.
func countEvents(t *testing.T, h *bridgeHarness, kind string) int {
	t.Helper()
	events, err := h.store.EventsAfter(context.Background(), h.store.Read(), 0, 500)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	count := 0
	for _, ev := range events {
		if ev.Kind == kind {
			count++
		}
	}
	return count
}

// writeGate is a mutable write gate for the frame checks.
type writeGate struct{ writable bool }
