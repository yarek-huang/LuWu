package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"

	"github.com/yarek-huang/LuWu/internal/dispatch"
)

// 首条任务指令的投递 (#19 验收条件 1 的后半段)。
//
// 这里证明的是“可靠就绪后首条指令一次投递”，而**不是**“启动了一次所以首条输入算
// 发过了”。启动与投递各有各的持久 claim：进程启动由 launch_attempts 记一次，首条
// 指令由 run_instruction_deliveries 记一次，两者互不代替。
//
// 每个用例只用临时数据目录、一次性仓库与模拟运行时（sim.Core + 固定发行版客户端）。
// 断言落在接收端：sim 记录每个终端实际收到的输入正文与次数。

// deliverInstruction asks the control service to attempt the first instruction
// delivery for one run. It is the "the session became ready, try once" entry,
// not a resend entry.
func (f *dispatchFixture) deliverInstruction(runID, key string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/first-instruction-deliveries",
		map[string]any{}, f.h.writeHeaders(f.csrf, key))
}

// readySession marks the simulated agent as waiting for input.
func (f *dispatchFixture) readySession() {
	f.t.Helper()
	term, ok := f.simTerminal()
	if !ok {
		f.t.Fatal("模拟节点上没有终端记录")
	}
	if !f.core.ReportStatus(term.Address, "idle", "") {
		f.t.Fatal("模拟会话没有报出 idle")
	}
}

func (f *dispatchFixture) instructionOf(runID string) map[string]any {
	f.t.Helper()
	run := f.getRun(runID)
	instruction, ok := run["first_instruction"].(map[string]any)
	if !ok {
		f.t.Fatalf("执行视图里没有首条指令段: %v", run)
	}
	return instruction
}

func sha256Of(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// TestFirstInstructionIsDeliveredOnceOnlyWhenTheSessionIsReady 报告正常路径：
// 派发时会话还没报出就绪，因此不投递任何字节；观测到就绪之后投递一次，正文与预检
// 冻结的摘要一致；之后无论再点几次都收不到第二条。
func TestFirstInstructionIsDeliveredOnceOnlyWhenTheSessionIsReady(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-normal", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, ok := f.simTerminal()
	if !ok {
		t.Fatal("模拟节点上没有终端记录")
	}

	// 启动已经拿到确定回执，但没有任何状态上报：静默输出不能证明就绪。
	launch := f.getRun(runID)["launch"].(map[string]any)
	if fmt.Sprint(launch["outcome"]) != "acknowledged" {
		t.Fatalf("启动结果 = %v，期望 acknowledged", launch["outcome"])
	}
	if n := f.core.InstructionCount(term.Address); n != 0 {
		t.Fatalf("未就绪时接收端收到了 %d 条输入，期望 0", n)
	}
	instruction := f.instructionOf(runID)
	if claimed, _ := instruction["claimed"].(bool); claimed {
		t.Fatalf("未就绪时不能写下投递 claim: %v", instruction)
	}
	check := instruction["last_check"].(map[string]any)
	if fmt.Sprint(check["verdict"]) != "not_ready" ||
		fmt.Sprint(check["reasons"]) != "[status_not_reported]" {
		t.Fatalf("就绪核对 = %v", check)
	}

	// 观测到就绪：投递一次。
	f.readySession()
	sent := f.deliverInstruction(runID, "instruction-ready-1")
	if sent.status != http.StatusAccepted {
		t.Fatalf("投递: status=%d body=%s", sent.status, sent.body)
	}
	got := sent.data()["instruction_delivery"].(map[string]any)
	if claimed, _ := got["claimed"].(bool); !claimed {
		t.Fatalf("就绪之后必须写下唯一 claim 并投递: %v", got)
	}
	if fmt.Sprint(got["state"]) != "acknowledged" || got["sent"] != true {
		t.Fatalf("投递结果 = %v", got)
	}
	// 运行时的回执没有上报“已开始工作”：这是一个独立的事实，不能读成“没开始”，
	// 也不构成再发一条的理由。
	if got["work_started_reported"] != nil {
		t.Fatalf("started 应为未上报: %v", got["work_started_reported"])
	}
	if fmt.Sprint(got["target_address"]) != term.Address {
		t.Fatalf("投递目标 = %v，期望 %s", got["target_address"], term.Address)
	}
	if redeliver, _ := got["may_redeliver"].(bool); redeliver {
		t.Fatal("投递入口从不包含重发")
	}

	// 接收端恰好收到一条，且正文就是预检冻结的那一份渲染上下文。
	texts := f.core.InstructionTexts(term.Address)
	if len(texts) != 1 {
		t.Fatalf("接收端收到了 %d 条输入，期望 1", len(texts))
	}
	instruction = f.instructionOf(runID)
	if digest := fmt.Sprint(instruction["content_digest"]); digest != sha256Of(texts[0]) {
		t.Fatalf("投递摘要 = %s，收到正文的摘要 = %s", digest, sha256Of(texts[0]))
	}
	if bytes := instruction["content_bytes"].(float64); int(bytes) != len(texts[0]) {
		t.Fatalf("投递字节数 = %v，收到 %d 字节", bytes, len(texts[0]))
	}
	if fmt.Sprint(instruction["ready_evidence"]) != "agent_reported_idle" {
		t.Fatalf("就绪依据 = %v", instruction["ready_evidence"])
	}

	// 再点几次：claim 已经存在，一条也不会再发。
	for i := 0; i < 3; i++ {
		again := f.deliverInstruction(runID, fmt.Sprintf("instruction-ready-again-%d", i))
		if again.status != http.StatusOK {
			t.Fatalf("重复投递: status=%d body=%s", again.status, again.body)
		}
		got := again.data()["instruction_delivery"].(map[string]any)
		if claimed, _ := got["claimed"].(bool); claimed {
			t.Fatalf("重复投递又写了一次 claim: %v", got)
		}
		if claimed, _ := got["already_claimed"].(bool); !claimed {
			t.Fatalf("重复投递必须报告已经有 claim: %v", got)
		}
	}
	if n := f.core.InstructionCount(term.Address); n != 1 {
		t.Fatalf("重复投递之后接收端收到 %d 条输入，期望 1", n)
	}
	// 启动仍然只发生过一次：首条指令的投递不是第二次启动。
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("模拟节点上启动了 %d 个终端，期望 1", n)
	}
}

// TestALostInstructionReceiptStaysUnknownAndIsNeverDeliveredTwice 报告丢回执：
// 输入已经写进终端，回执没有回来。记录只能是 unknown，执行保持占用，接收端不会
// 收到第二条，控制服务重启之后也一样。
func TestALostInstructionReceiptStaysUnknownAndIsNeverDeliveredTwice(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-lost-receipt", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()

	f.readySession()
	// core 已经接受了输入，但响应没有回到控制服务。
	f.core.DropNextResponse("terminal.send", 1)
	lost := f.deliverInstruction(runID, "instruction-lost")
	if lost.status != http.StatusAccepted {
		t.Fatalf("投递: status=%d body=%s", lost.status, lost.body)
	}
	got := lost.data()["instruction_delivery"].(map[string]any)
	if fmt.Sprint(got["state"]) != "unknown" {
		t.Fatalf("丢回执后的状态 = %v，期望 unknown", got["state"])
	}
	if fmt.Sprint(got["detail"]) == "" {
		t.Fatalf("丢回执必须记下原因: %v", got)
	}
	// 接收端确实收到了一条：unknown 不是“没有发”。
	if n := f.core.InstructionCount(term.Address); n != 1 {
		t.Fatalf("接收端收到 %d 条输入，期望 1", n)
	}

	// 再试一次：状态是 unknown，claim 已经存在，不能再发。
	again := f.deliverInstruction(runID, "instruction-lost-again")
	if again.status != http.StatusOK {
		t.Fatalf("重复投递: status=%d body=%s", again.status, again.body)
	}
	if n := f.core.InstructionCount(term.Address); n != 1 {
		t.Fatalf("重复投递之后接收端收到 %d 条输入，期望 1", n)
	}

	// 控制服务重启：内存状态全部丢失，持久记录说 claim 已经写下。
	f.restartService()
	out, err := f.svc.DeliverFirstInstruction(context.Background(), runID)
	if err != nil {
		t.Fatalf("重启后投递: %v", err)
	}
	if out.Claimed || out.Sent || !out.AlreadyClaimed {
		t.Fatalf("重启后仍然投递了: %+v", out)
	}
	if n := f.core.InstructionCount(term.Address); n != 1 {
		t.Fatalf("重启后接收端收到 %d 条输入，期望 1", n)
	}
	// 执行仍然占用这条分工，没被这条结果不明的投递释放。
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("投递结果不明时执行被释放了: %v", run)
	}
}

// TestContendedInstructionDeliverySendsAtMostOnce 报告并发争用：同一个执行上并行
// 发起多次投递，接收端仍然只收到一条——持久 claim 的唯一索引与内存入口各挡一次。
func TestContendedInstructionDeliverySendsAtMostOnce(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-contended", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()
	f.readySession()

	// 服务层并发：同一个 Service 上并行调用投递入口。
	type outcome struct {
		res any
		err error
	}
	results := make([]outcome, 4)
	done := make(chan int, len(results))
	for i := range results {
		go func(i int) {
			out, err := f.svc.DeliverFirstInstruction(context.Background(), runID)
			results[i] = outcome{res: out, err: err}
			done <- i
		}(i)
	}
	for range results {
		<-done
	}
	claimed := 0
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("并发投递报错: %v", r.err)
		}
		out := r.res.(dispatch.InstructionOutcome)
		if out.Claimed {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatalf("并发投递写下了 %d 次 claim，期望 1", claimed)
	}
	if n := f.core.InstructionCount(term.Address); n != 1 {
		t.Fatalf("并发投递之后接收端收到 %d 条输入，期望 1", n)
	}
}

// TestCancelledRunNeverDeliversItsFirstInstruction 报告取消：停止意图先落库，
// 排队中的首条指令被撤销——不投递、不写 claim，取消之后也不会因为“就绪了”而补发。
func TestCancelledRunNeverDeliversItsFirstInstruction(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-cancelled", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()

	cancel := f.h.do(http.MethodPost, "/api/v1/tasks/"+f.taskID+"/cancel",
		map[string]any{"reason": "用户决定停止这条任务"},
		f.h.writeHeaders(f.csrf, "instruction-cancel"))
	if cancel.status != http.StatusAccepted {
		t.Fatalf("取消: status=%d body=%s", cancel.status, cancel.body)
	}

	// 即使会话随后报出就绪，也不投递：排队中的输入已经被撤销。
	f.readySession()
	refused := f.deliverInstruction(runID, "instruction-after-cancel")
	if refused.status != http.StatusOK {
		t.Fatalf("取消后投递: status=%d body=%s", refused.status, refused.body)
	}
	got := refused.data()["instruction_delivery"].(map[string]any)
	if fmt.Sprint(got["refused_by"]) != "stop_intent_pending" {
		t.Fatalf("取消后的拒绝原因 = %v，期望 stop_intent_pending", got["refused_by"])
	}
	if claimed, _ := got["claimed"].(bool); claimed {
		t.Fatalf("取消后不能写下投递 claim: %v", got)
	}
	if n := f.core.InstructionCount(term.Address); n != 0 {
		t.Fatalf("取消后接收端收到 %d 条输入，期望 0", n)
	}
	instruction := f.instructionOf(runID)
	if claimed, _ := instruction["claimed"].(bool); claimed {
		t.Fatalf("取消后执行视图里出现了投递记录: %v", instruction)
	}
	// 取消不释放执行、不删现场。
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("取消释放了执行: %v", run)
	}
}

// TestTemplateDeliveredInstructionIsNeverSentASecondTime 报告 §6.1 的一条硬规则：
// 模板启动已经带走首条消息时，普通输入路径不得再发一份。
func TestTemplateDeliveredInstructionIsNeverSentASecondTime(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-template", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()

	// 模板说首条消息已经发出：普通输入路径不得再发一份。
	if !f.core.ReportFirstMessage(term.Address, true, "") {
		t.Fatal("模拟端没有记下模板首条消息")
	}
	f.readySession()
	out := f.deliverInstruction(runID, "instruction-template-once")
	if out.status != http.StatusOK {
		t.Fatalf("模板已投递时又发了输入: status=%d body=%s", out.status, out.body)
	}
	got := out.data()["instruction_delivery"].(map[string]any)
	if fmt.Sprint(got["verdict"]) != "already_delivered" {
		t.Fatalf("判断结论 = %v，期望 already_delivered", got["verdict"])
	}
	if n := f.core.InstructionCount(term.Address); n != 0 {
		t.Fatalf("模板已投递时接收端收到 %d 条输入，期望 0", n)
	}
}

// TestNoInstructionIsSentWithoutAVerifiedSession 报告没有可信会话时不投递：
// 启动回执丢失的执行拿不到绑定到具体进程的会话，因此既不猜地址，也不投递。
func TestNoInstructionIsSentWithoutAVerifiedSession(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	// 启动回执丢失：执行停在 launch_unknown。
	f.core.DropNextResponse("terminal.run", 1)
	resp := f.dispatch(f.assignmentID, "instruction-no-session", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()
	if run := f.getRun(runID); fmt.Sprint(run["phase"]) != "launch_unknown" {
		t.Fatalf("阶段 = %v，期望 launch_unknown", run["phase"])
	}

	f.readySession()
	out := f.deliverInstruction(runID, "instruction-no-session-try")
	if out.status != http.StatusOK {
		t.Fatalf("没有可信会话时投递: status=%d body=%s", out.status, out.body)
	}
	got := out.data()["instruction_delivery"].(map[string]any)
	if fmt.Sprint(got["refused_by"]) != "launch_not_acknowledged" {
		t.Fatalf("拒绝原因 = %v，期望 launch_not_acknowledged", got["refused_by"])
	}
	if n := f.core.InstructionCount(term.Address); n != 0 {
		t.Fatalf("没有可信会话时接收端收到 %d 条输入，期望 0", n)
	}
	// 启动仍然只发生过一次，终端仍然只有一个：没有因为要投递而再起一个会话。
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("终端数 = %d，期望 1", n)
	}
}

// TestInstructionIsNotDeliveredWhileTheAgentIsBlocked 报告未就绪的另一类依据：
// 程序报了 blocked（登录、目录信任或权限提示）。不代答、不硬发，只记下依据。
func TestInstructionIsNotDeliveredWhileTheAgentIsBlocked(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "instruction-blocked", preflightID, digest)
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, _ := f.simTerminal()

	f.core.ReportStatus(term.Address, "blocked", "permission")
	out := f.deliverInstruction(runID, "instruction-blocked-try")
	if out.status != http.StatusOK {
		t.Fatalf("阻塞时投递: status=%d body=%s", out.status, out.body)
	}
	got := out.data()["instruction_delivery"].(map[string]any)
	if fmt.Sprint(got["verdict"]) != "not_ready" {
		t.Fatalf("判断结论 = %v，期望 not_ready", got["verdict"])
	}
	if reasons := fmt.Sprint(got["reasons"]); reasons != "[agent_waiting_for_person:permission]" {
		t.Fatalf("依据 = %s", reasons)
	}
	if n := f.core.InstructionCount(term.Address); n != 0 {
		t.Fatalf("阻塞时接收端收到 %d 条输入，期望 0", n)
	}
}
