package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/acceptance"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
	"github.com/yarek-huang/LuWu/internal/terminal/simterm"
)

// L1 跨模块验收 (#18–#20 连接处)。
//
// 这三张票单看各自都成立，#18 的验收、#19 的派发、#20 的终端桥只有接在一起才
// 回答一个产品的真实问题：一条派发出来的执行，它的终端由浏览器显示、被运行隔离
// 停住、被阻塞卡住验收，而这一切都只按「服务端核实的回执」来认定。
//
// 用例全部走 HTTP 与 WebSocket：数据目录是临时目录，仓库是一次性 Git 仓库，节点
// 传输是 L1 模拟（sim.Core + 固定发行版客户端），终端源是内存夹具 simterm。没有
// 启动任何产品、开发服务器、编码 CLI 或 SSH，也没有任何远端写入。

// ---------------------------------------------------------------------------
// 夹具：派发夹具 + 终端源，同属一个控制服务
// ---------------------------------------------------------------------------

// newLinkFixture builds the dispatch fixture with a simulated terminal source
// wired into the same control service, so a dispatched run and the terminal
// that shows it live in one instance.
func newLinkFixture(t *testing.T) (*dispatchFixture, *simterm.Source) {
	t.Helper()
	src := simterm.New()
	f := newDispatchFixtureOn(t, func(cfg *controlConfig) { cfg.TerminalSource = src })
	return f, src
}

// launchRun confirms one dispatch of the fixture's assignment and returns the
// run id. The simulated node answers, so the launch receipt is acknowledged.
func (f *dispatchFixture) launchRun(key string) string {
	f.t.Helper()
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, key, preflightID, digest)
	if resp.status != http.StatusAccepted {
		f.t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	run := f.getRun(runID)
	if fmt.Sprint(run["phase"]) != sqlite.RunPhaseAcknowledged {
		f.t.Fatalf("阶段 = %v，期望 acknowledged：绑定只认已核实的启动回执", run["phase"])
	}
	if active, _ := run["active"].(bool); !active {
		f.t.Fatalf("已核实的执行必须继续占用分工: %v", run)
	}
	return runID
}

// receiptTerminal is the terminal record the simulated node started. It is what
// the acknowledged launch receipt named: address, creation time and pid.
func (f *dispatchFixture) receiptTerminal() sim.Terminal {
	f.t.Helper()
	term, ok := f.simTerminal()
	if !ok {
		f.t.Fatal("模拟节点上没有终端记录")
	}
	if term.Pid == nil {
		f.t.Fatal("模拟终端的启动回执没有 pid，无法绑定到具体进程")
	}
	return term
}

// addSimTerminal registers a simulated terminal that reports one node and one
// process. It is the terminal a browser window would attach to.
func (f *dispatchFixture) addSimTerminal(src *simterm.Source, sessionID, nodeID string, term sim.Terminal) *simterm.Terminal {
	f.t.Helper()
	return src.Add(sessionID,
		simterm.WithName("跨模块任务终端"),
		simterm.WithIdentity(nodeID, term.Address, term.CreatedMs, int64(*term.Pid)))
}

// bindTerminal asks the service to bind one session to the execution whose
// acknowledged receipt names it. The body carries the session id and nothing
// else: everything else is server side fact.
func (f *dispatchFixture) bindTerminal(runID, sessionID, key string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/terminal-bindings",
		map[string]string{"session_id": sessionID}, f.h.writeHeaders(f.csrf, key))
}

// mustBindTerminal binds the session and returns the stored binding view.
func (f *dispatchFixture) mustBindTerminal(runID, sessionID, key string) map[string]any {
	f.t.Helper()
	resp := f.bindTerminal(runID, sessionID, key)
	if resp.status != http.StatusCreated {
		f.t.Fatalf("绑定终端: status=%d body=%s", resp.status, resp.body)
	}
	binding, ok := resp.data()["binding"].(map[string]any)
	if !ok {
		f.t.Fatalf("绑定响应没有 binding: %s", resp.body)
	}
	return binding
}

// storedBinding reads the binding row straight from storage: a refused request
// must have written nothing.
func (f *dispatchFixture) storedBinding(sessionID string) (*sqlite.TerminalBinding, error) {
	f.t.Helper()
	return f.h.ctrl.Store().TerminalBindingBySession(context.Background(),
		f.h.ctrl.Store().Read(), sessionID)
}

// attachWritable attaches a browser connection to a session and takes the write
// authority, returning the connection, its connection id and its epoch.
func (f *dispatchFixture) attachWritable(sessionID, connID string) (*websocket.Conn, string, uint64) {
	f.t.Helper()
	conn, attached, _ := f.h.mustDialTerminal(f.csrf, sessionID, connID)
	cid := attached.ConnectionID
	grant := f.h.do(http.MethodPost, "/api/v1/terminal-sessions/"+sessionID+"/control",
		map[string]any{"connection_id": cid, "expected_epoch": 0, "takeover": false},
		f.h.writeHeaders(f.csrf, ""))
	if grant.status != http.StatusOK {
		f.t.Fatalf("接管输入权: status=%d body=%s", grant.status, grant.body)
	}
	control, _ := grant.data()["control"].(map[string]any)
	epoch := uint64(control["control_epoch"].(float64))
	if msg, ok := f.h.readTerminalType(conn, terminal.MsgControlChanged); !ok || !msg.Writable || msg.ControlEpoch != epoch {
		f.t.Fatalf("control_changed: %+v", msg)
	}
	return conn, cid, epoch
}

// sendInput sends one browser input frame and reads the answer: the echoed data
// for an accepted frame, or the denial code for a refused one.
func (f *dispatchFixture) sendInput(conn *websocket.Conn, sessionID, connID string, epoch uint64, text string) terminal.ServerMessage {
	f.t.Helper()
	f.h.sendTerminalFrame(conn, terminal.ClientMessage{
		Type: terminal.MsgInput, SessionID: sessionID, ConnectionID: connID,
		ControlEpoch: epoch, Data: []byte(text),
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_, body, err := conn.Read(ctx)
		cancel()
		if err != nil {
			continue
		}
		var msg terminal.ServerMessage
		if json.Unmarshal(body, &msg) != nil {
			continue
		}
		if msg.Type == terminal.MsgError || msg.Type == terminal.MsgData {
			return msg
		}
	}
	f.t.Fatal("输入帧没有回执")
	return terminal.ServerMessage{}
}

// inboxItems lists the pending blocking conditions.
func (f *dispatchFixture) inboxItems() []any {
	f.t.Helper()
	resp := f.h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	if resp.status != http.StatusOK {
		f.t.Fatalf("收件箱: status=%d body=%s", resp.status, resp.body)
	}
	items, _ := resp.data()["items"].([]any)
	return items
}

// ---------------------------------------------------------------------------
// #19 → #20：一次派发的 Run 绑定到显示它的终端
// ---------------------------------------------------------------------------

// TestADispatchedRunBindsTheTerminalThatShowsIt 报告派发与终端之间的受信任连接：
// 启动回执已核实之后，服务端把终端会话绑定到这条 Run，绑定里的 run、分工、任务、
// 节点与进程全部取自服务端事实；浏览器只说 session_id。
func TestADispatchedRunBindsTheTerminalThatShowsIt(t *testing.T) {
	f, src := newLinkFixture(t)
	runID := f.launchRun("link-bind")
	term := f.receiptTerminal()

	// 没有任何已核实的回执时，绑定无处可依：未知的会话被拒绝，且不建行。
	unknown := f.bindTerminal(runID, "ses-does-not-exist", "bind-unknown")
	if unknown.status != http.StatusNotFound || unknown.errorCode() != httpapi.CodeNotFound {
		t.Fatalf("未知会话的绑定: status=%d code=%q body=%s", unknown.status, unknown.errorCode(), unknown.body)
	}

	st := f.addSimTerminal(src, "ses-bind", f.nodeID, term)
	binding := f.mustBindTerminal(runID, "ses-bind", "bind-1")

	// 绑定里的每一个字段都是服务端事实，不是请求带来的。
	if fmt.Sprint(binding["run_id"]) != runID {
		t.Fatalf("绑定的 run_id = %v，期望 %s", binding["run_id"], runID)
	}
	if fmt.Sprint(binding["task_id"]) != f.taskID {
		t.Fatalf("绑定的 task_id = %v，期望 %s", binding["task_id"], f.taskID)
	}
	if fmt.Sprint(binding["assignment_id"]) != f.assignmentID {
		t.Fatalf("绑定的 assignment_id = %v，期望 %s", binding["assignment_id"], f.assignmentID)
	}
	if fmt.Sprint(binding["node_id"]) != f.nodeID {
		t.Fatalf("绑定的 node_id = %v，期望 %s", binding["node_id"], f.nodeID)
	}
	if fmt.Sprint(binding["process_address"]) != term.Address {
		t.Fatalf("绑定的进程地址 = %v，期望回执的 %s", binding["process_address"], term.Address)
	}
	if fmt.Sprint(binding["process_pid"]) != fmt.Sprint(*term.Pid) {
		t.Fatalf("绑定的 pid = %v，期望回执的 %d", binding["process_pid"], *term.Pid)
	}
	if got, _ := binding["process_created"].(float64); int64(got) != term.CreatedMs {
		t.Fatalf("绑定的创建时间 = %v，期望回执的 %d", binding["process_created"], term.CreatedMs)
	}

	// 会话视图带着真实的任务 id：页面据此跳到它显示的执行所属的任务，而不是猜。
	session := f.h.do(http.MethodGet, "/api/v1/terminal-sessions/ses-bind", nil, nil)
	if session.status != http.StatusOK {
		t.Fatalf("读会话: status=%d body=%s", session.status, session.body)
	}
	view := session.data()["session"].(map[string]any)
	bound, ok := view["binding"].(map[string]any)
	if !ok {
		t.Fatalf("会话视图没有绑定: %s", session.body)
	}
	if fmt.Sprint(bound["task_id"]) != f.taskID || fmt.Sprint(bound["run_id"]) != runID {
		t.Fatalf("会话视图的绑定 = %v", bound)
	}

	// 绑定确实落了一行，且只有一行。
	if stored, err := f.storedBinding("ses-bind"); err != nil || stored.RunID != runID || stored.TaskID != f.taskID {
		t.Fatalf("存储里的绑定 = %+v, err=%v", stored, err)
	}

	// 绑定后的第一个输入帧到达这个模拟终端：这是「终端显示的就是这条执行」。
	conn, connID, epoch := f.attachWritable("ses-bind", "conn-a")
	if msg := f.sendInput(conn, "ses-bind", connID, epoch, "你好，跨模块\r"); msg.Type != terminal.MsgData {
		t.Fatalf("已绑定终端的输入被拒: %+v", msg)
	}
	waitFor(t, func() bool { return st.ReceivedText() == "你好，跨模块\r" })
}

// TestTheSameAddressOnAnotherNodeIsNeverBound 报告同地址异节点：节点 + 进程才
// 是身份，地址相同不能借用这条回执。身份一旦换成别的节点，已绑定的会话也不再
// 继承绑定，后续帧被拒且节点收不到字节。
func TestTheSameAddressOnAnotherNodeIsNeverBound(t *testing.T) {
	f, src := newLinkFixture(t)
	runID := f.launchRun("link-node")
	term := f.receiptTerminal()

	// 同一个地址、另一个节点：拒绝，且不写任何绑定行。
	otherNode := "node-" + uuidKey()
	f.addSimTerminal(src, "ses-other-node", otherNode, term)
	refused := f.bindTerminal(runID, "ses-other-node", "bind-other-node")
	if refused.status != http.StatusConflict || refused.errorCode() != httpapi.CodeTerminalDenied {
		t.Fatalf("同地址异节点未被拒绝: status=%d code=%q body=%s", refused.status, refused.errorCode(), refused.body)
	}
	// 拒绝指名了两边：会话报的节点与回执的节点不同，地址却是同一个。
	if fmt.Sprint(refused.errorField("session_node_id")) != otherNode {
		t.Fatalf("拒绝没有指名会话的节点: %s", refused.body)
	}
	if fmt.Sprint(refused.errorField("receipt_node_id")) != f.nodeID {
		t.Fatalf("拒绝没有指名回执的节点: %s", refused.body)
	}
	if fmt.Sprint(refused.errorField("session_process_address")) != term.Address ||
		fmt.Sprint(refused.errorField("receipt_process_address")) != term.Address {
		t.Fatalf("同地址异节点的拒绝理由不对: %s", refused.body)
	}
	if _, err := f.storedBinding("ses-other-node"); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("被拒的绑定写入了行: err=%v", err)
	}

	// 同节点、同地址、另一个进程（换了 pid）：同样不是这条执行。
	src.Add("ses-replaced-proc",
		simterm.WithIdentity(f.nodeID, term.Address, term.CreatedMs, int64(*term.Pid)+1))
	refused = f.bindTerminal(runID, "ses-replaced-proc", "bind-replaced-proc")
	if refused.status != http.StatusConflict || refused.errorCode() != httpapi.CodeTerminalDenied {
		t.Fatalf("同地址不同进程未被拒绝: status=%d code=%q body=%s", refused.status, refused.errorCode(), refused.body)
	}

	// 正主绑定成功。
	st := f.addSimTerminal(src, "ses-node", f.nodeID, term)
	f.mustBindTerminal(runID, "ses-node", "bind-node")
	conn, connID, epoch := f.attachWritable("ses-node", "conn-a")
	if msg := f.sendInput(conn, "ses-node", connID, epoch, "换身份之前\r"); msg.Type != terminal.MsgData {
		t.Fatalf("绑定后第一个输入被拒: %+v", msg)
	}
	waitFor(t, func() bool { return st.ReceivedText() == "换身份之前\r" })
	before := st.Received()

	// 会话报告的身份换到另一个节点（同一地址）：绑定不再被继承。
	st.SetIdentity("node-"+uuidKey(), term.Address, term.CreatedMs+1, int64(*term.Pid))
	denial := f.sendInput(conn, "ses-node", connID, epoch, "换身份之后\r")
	if denial.Type != terminal.MsgError || denial.Code != terminal.DenySessionRebound {
		t.Fatalf("身份变化后的输入被拒原因 = %+v", denial)
	}
	time.Sleep(150 * time.Millisecond)
	if got := st.Received(); !bytes.Equal(got, before) {
		t.Fatalf("身份不一致的会话仍收到了输入: %q", got)
	}
}

// ---------------------------------------------------------------------------
// #20 → #19：隔离之后的输入不再到达模拟终端
// ---------------------------------------------------------------------------

// TestIsolationStopsTheBoundTerminalFromReceivingMoreBytes 报告隔离只停之后的
// 字节：隔离前写者送出的中文逐字节到达模拟终端，隔离后同一个连接、同一个输入权
// 的下一帧被拒为 session_isolated，模拟终端一个字节都没多收到。
func TestIsolationStopsTheBoundTerminalFromReceivingMoreBytes(t *testing.T) {
	f, src := newLinkFixture(t)
	runID := f.launchRun("link-isolate")
	term := f.receiptTerminal()
	st := f.addSimTerminal(src, "ses-isolate", f.nodeID, term)
	f.mustBindTerminal(runID, "ses-isolate", "bind-isolate")

	conn, connID, epoch := f.attachWritable("ses-isolate", "conn-a")
	if msg := f.sendInput(conn, "ses-isolate", connID, epoch, "隔离前\r"); msg.Type != terminal.MsgData {
		t.Fatalf("隔离前的输入被拒: %+v", msg)
	}
	waitFor(t, func() bool { return st.ReceivedText() == "隔离前\r" })
	before := st.Received()
	if len(before) == 0 {
		t.Fatal("隔离前没有任何字节到达模拟终端")
	}

	// 隔离需要二次确认：没有确认时拒绝，隔离没有发生，也就没有任何字节被停。
	noRisk := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "无法核清原进程", "risk_acknowledged": false},
		f.h.writeHeaders(f.csrf, "isolate-no-risk"))
	if noRisk.status != http.StatusUnprocessableEntity {
		t.Fatalf("缺少二次确认的隔离未被拒绝: status=%d body=%s", noRisk.status, noRisk.body)
	}
	iso := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "无法核清原进程", "risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "isolate-yes"))
	if iso.status != http.StatusCreated {
		t.Fatalf("隔离: status=%d body=%s", iso.status, iso.body)
	}

	// 同一个连接、同一个输入权，下一帧就被拒：状态每帧从执行本身重读。
	denial := f.sendInput(conn, "ses-isolate", connID, epoch, "隔离后\r")
	if denial.Type != terminal.MsgError || denial.Code != terminal.DenySessionIsolated {
		t.Fatalf("隔离后的输入被拒原因 = %+v", denial)
	}
	time.Sleep(150 * time.Millisecond)
	if got := st.Received(); !bytes.Equal(got, before) {
		t.Fatalf("隔离后模拟终端仍收到字节: 之前 %q，之后 %q", before, got)
	}
	if got := st.InputFrames(); got != 1 {
		t.Fatalf("模拟终端收到的输入帧数 = %d，期望 1", got)
	}

	// 隔离不释放分工：执行仍然活跃，只是被隔离。
	run := f.getRun(runID)
	if isolated, _ := run["isolated"].(bool); !isolated {
		t.Fatalf("执行未被标记隔离: %v", run)
	}
	if active, _ := run["active"].(bool); !active {
		t.Fatalf("隔离释放了执行: %v", run)
	}
}

// ---------------------------------------------------------------------------
// #20 → #18：已读不解除阻塞，旧 token 被拒，无关任务不受影响
// ---------------------------------------------------------------------------

// TestAReadBlockKeepsBlockingItsOwnTaskOnly 报告执行侧的阻塞与验收的连接：绑定
// 终端的阻塞让本任务的验收视图出现 TERMINAL_BLOCK_UNRESOLVED；标记已读不会解除
// 它、也不会移动 review_token；阻塞出现之前的旧 token 被 409 REVIEW_STALE 拒绝；
// 同一个项目里的无关任务看不到这条阻塞。
func TestAReadBlockKeepsBlockingItsOwnTaskOnly(t *testing.T) {
	f, src := newLinkFixture(t)
	runID := f.launchRun("link-block")
	term := f.receiptTerminal()
	st := f.addSimTerminal(src, "ses-block", f.nodeID, term)
	f.mustBindTerminal(runID, "ses-block", "bind-block")

	// 绑定完成、终端还没有上报阻塞时的验收视图。
	beforeBlock := f.h.reviewTokenOf(f.csrf, f.taskID)
	if hasBlocker(f.h.reviewOf(f.csrf, f.taskID), acceptance.BlockerTerminalUnresolved) {
		t.Fatal("没有阻塞的终端已经阻塞了验收")
	}

	// 无绑定会话上的阻塞不属于任何任务，也不阻塞验收；绑定的这一条才属于本任务。
	other := src.Add("ses-unbound", simterm.WithNodeID("node-"+uuidKey()))
	other.Block("agent_permission", "occ-unbound", "无关终端的阻塞")
	st.Block("agent_permission", "occ-1", "等待权限确认")
	waitFor(t, func() bool {
		for _, raw := range f.inboxItems() {
			item := raw.(map[string]any)
			if fmt.Sprint(item["session"].(map[string]any)["run_id"]) == runID {
				return true
			}
		}
		return false
	})

	// 收件箱按绑定给出真实的任务与 Run：页面据此定位到这条执行。
	var blockID string
	for _, raw := range f.inboxItems() {
		item := raw.(map[string]any)
		session := item["session"].(map[string]any)
		if fmt.Sprint(session["run_id"]) != runID {
			continue
		}
		if fmt.Sprint(session["task_id"]) != f.taskID || fmt.Sprint(session["assignment_id"]) != f.assignmentID {
			t.Fatalf("收件箱项的会话 = %v", session)
		}
		block := item["block"].(map[string]any)
		if fmt.Sprint(block["state"]) != "open" || block["pending"] != true {
			t.Fatalf("新建的阻塞 = %v", block)
		}
		blockID = block["block_id"].(string)
	}
	if blockID == "" {
		t.Fatalf("收件箱里没有绑定会话的阻塞: %v", f.inboxItems())
	}

	// 本任务的验收视图出现终端阻塞，且它点名了这条执行。
	review := f.h.reviewOf(f.csrf, f.taskID)
	if !hasBlocker(review, acceptance.BlockerTerminalUnresolved) {
		t.Fatalf("绑定终端的阻塞没有阻塞验收: %v", blockerCodes(review))
	}
	details := blockerDetails(t, review, acceptance.BlockerTerminalUnresolved, "")
	if fmt.Sprint(details["run_id"]) != runID || fmt.Sprint(details["task_id"]) != f.taskID {
		t.Fatalf("阻塞细节 = %v", details)
	}

	// 阻塞出现之后，摘要移动了：阻塞之前的旧 token 被拒，且指明 execution 段。
	blockedToken := f.h.reviewTokenOf(f.csrf, f.taskID)
	if blockedToken == beforeBlock {
		t.Fatal("阻塞出现后 review_token 没有移动")
	}
	stale := f.h.submitAcceptance(f.csrf, f.taskID, f.h.taskRevisionOf(f.csrf, f.taskID),
		beforeBlock, "pass", "阻塞之前读到的旧页面")
	if stale.status != http.StatusConflict || stale.errorCode() != httpapi.CodeReviewStale {
		t.Fatalf("旧 token 未被拒绝: status=%d code=%q body=%s", stale.status, stale.errorCode(), stale.body)
	}
	if changed := fieldList(stale, "changed_sections"); !containsString(changed, acceptance.SectionExecution) {
		t.Fatalf("旧 token 的变化段 = %v，期望包含 %s", changed, acceptance.SectionExecution)
	}

	// 已读不解除：状态转 read，仍在等处理，阻塞仍在，摘要一点没动。
	read := f.h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-block/blocks/"+blockID+"/read",
		map[string]any{}, f.h.writeHeaders(f.csrf, "read-1"))
	if read.status != http.StatusOK {
		t.Fatalf("标记已读: status=%d body=%s", read.status, read.body)
	}
	if lifts, _ := read.data()["read_lifts"].(bool); lifts {
		t.Fatalf("标记已读解除了阻塞: %s", read.body)
	}
	if still, _ := read.data()["still_pending"].(bool); !still {
		t.Fatalf("标记已读后不在待处理: %s", read.body)
	}
	if got := f.h.reviewTokenOf(f.csrf, f.taskID); got != blockedToken {
		t.Fatalf("标记已读移动了 review_token：已读不应改变执行摘要")
	}
	afterRead := f.h.reviewOf(f.csrf, f.taskID)
	if !hasBlocker(afterRead, acceptance.BlockerTerminalUnresolved) {
		t.Fatalf("已读之后阻塞消失了: %v", blockerCodes(afterRead))
	}
	if details := blockerDetails(t, afterRead, acceptance.BlockerTerminalUnresolved, ""); fmt.Sprint(details["state"]) != "read" {
		t.Fatalf("已读之后的阻塞状态 = %v", details["state"])
	}

	// 带当前 token 提交验收仍然被拒：阻塞未解除就不能通过。
	stillBlocked := f.h.submitAcceptance(f.csrf, f.taskID, f.h.taskRevisionOf(f.csrf, f.taskID),
		blockedToken, "pass", "带着当前 token 提交")
	if stillBlocked.status != http.StatusUnprocessableEntity {
		t.Fatalf("未解除阻塞时提交验收: status=%d body=%s", stillBlocked.status, stillBlocked.body)
	}
	if codes := responseBlockerCodes(stillBlocked); !containsString(codes, acceptance.BlockerTerminalUnresolved) {
		t.Fatalf("提交被拒的阻塞 = %v，期望包含终端阻塞", codes)
	}

	// 无关任务：同项目里另一个任务看不到这条阻塞，也不让它的验收被卡住。
	otherTask := f.h.mustCreateTask(f.csrf, f.projectID, "无关任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过",
			"verification_method": "automated_test", "input_kind": "code"},
	})
	otherReview := f.h.reviewOf(f.csrf, otherTask)
	if hasBlocker(otherReview, acceptance.BlockerTerminalUnresolved) {
		t.Fatalf("无关任务的验收被别的任务的终端阻塞了: %v", blockerCodes(otherReview))
	}
	if hasBlocker(otherReview, acceptance.BlockerExecutionUnknown) {
		t.Fatalf("无关任务出现了别的任务的未核实执行: %v", blockerCodes(otherReview))
	}

	// 解除需要理由；解除之后本任务的终端阻塞才消失。
	noReason := f.h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-block/blocks/"+blockID+"/resolve",
		map[string]any{}, f.h.writeHeaders(f.csrf, "resolve-0"))
	if noReason.status != http.StatusUnprocessableEntity {
		t.Fatalf("无理由的解除未被拒绝: status=%d body=%s", noReason.status, noReason.body)
	}
	resolve := f.h.do(http.MethodPost, "/api/v1/terminal-sessions/ses-block/blocks/"+blockID+"/resolve",
		map[string]string{"reason": "用户已在终端里确认权限"}, f.h.writeHeaders(f.csrf, "resolve-1"))
	if resolve.status != http.StatusOK {
		t.Fatalf("解除阻塞: status=%d body=%s", resolve.status, resolve.body)
	}
	if hasBlocker(f.h.reviewOf(f.csrf, f.taskID), acceptance.BlockerTerminalUnresolved) {
		t.Fatalf("解除之后仍被终端阻塞: %v", blockerCodes(f.h.reviewOf(f.csrf, f.taskID)))
	}
}

// containsString reports whether a list of names carries the given one.
func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}

// fieldList reads a JSON array of names from an error field.
func fieldList(resp response, field string) []string {
	raw, _ := resp.errorField(field).([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		out = append(out, fmt.Sprint(item))
	}
	return out
}
