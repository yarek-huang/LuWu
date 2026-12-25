package runtime

import (
	"strings"
	"time"
)

// 本文件实现“辅助状态解析”：从一份已授权注入的有界 transcript 片段里，读出本轮在做什么。
//
// 它存在的理由只有一条：hc v0.1.23 在部分平台上（原生 Windows）学不到 shell 里跑的是哪个程序，
// 而没有钩子的编码程序哪里都不上报。三种 CLI 都会把一轮的每一步写下来，也都会写下这一轮
// 什么时候结束，这够回答“working 还是本轮结束”。**等待人工不写进 transcript**，
// 只有 AskUserQuestion 这类“自己在问人”的调用是例外。
//
// 边界：
//   - 只吃样本：样本之外没有输入；片段有界，超界即截断，残行一律丢弃。
//   - 只出枚举：结论是状态取值与固定词汇的依据，不回传也不保留任何正文。
//   - 只作展示：它写进 AgentState 时带 AuxAgentSource 来源，不是程序上报，也不是人工标记；
//     它不产生进程事实，不参与派发、写权与验收，也永远不改变交付结论。

// AuxAgentSource 是辅助状态解析写入 AgentState 时使用的来源。
//
// 它既不是 "program_report"（程序自报）也不是 "runtime"（运行时未收到上报），
// 因此任何按来源分支的地方都必须把它当成“线索”而不是“说法”。
const AuxAgentSource = "aux_transcript"

// 辅助状态的新鲜度窗口。超过窗口的观测标为 stale：过期观测不构成当前成功的依据。
const (
	// auxWorkingFreshMs 是本轮还在工作、没有悬着的工具调用时的窗口。
	auxWorkingFreshMs = int64(3 * 60 * 1000)
	// auxToolFreshMs 是有工具调用悬着时的窗口：它可能在跑，也可能在等人点同意。
	auxToolFreshMs = int64(30 * 60 * 1000)
	// auxSettledFreshMs 是本轮已结束的窗口。
	auxSettledFreshMs = int64(10 * 60 * 1000)
)

// AuxTranscript 是一份有界 transcript 片段。
//
// Lines 是按文件顺序的行。FirstLinePartial 为真时第一行是从文件中途读起的残行，
// 必须丢弃：残行里的字段可能被截断成另一个值。
type AuxTranscript struct {
	Address TerminalAddress
	CLI     AuxCLI
	Lines   []string
	// FirstLinePartial 表示 Lines[0] 只是文件中某一行的后半段。
	FirstLinePartial bool
	// WrittenMs 是这份 transcript 的最后写入时间（节点时钟）；0 表示未知。
	WrittenMs int64
	// Truncated 表示片段不是整份 transcript。
	Truncated bool
}

// AuxTurnInput 是一次辅助状态解析的输入。
type AuxTurnInput struct {
	// ObservedAt 是这次解析的时间（控制服务时钟）。
	ObservedAt time.Time
	Transcript AuxTranscript
}

// AuxTurnReading 是从 transcript 读出的本轮观测。
type AuxTurnReading struct {
	Address TerminalAddress
	CLI     AuxCLI
	// Status 复用 AgentState 的状态取值；读不出来就是 AgentUnreported，不猜成 idle 或 done。
	Status AgentStatus
	// Kind 仅在等待人工时有值：目前只有 "question"（程序自己提了问）。
	Kind string
	// ToolPending 表示有一个工具调用发出去了还没有结果：它在跑，也可能在等人点同意。
	ToolPending bool
	// Asked 表示那个悬着的调用是在问人。
	Asked bool
	// Basis 是决定结论的那一行的类别（固定词汇）；Status 为 AgentUnreported 时为空。
	Basis string
	// WrittenAt 是决定结论那一行的时间（节点时钟）；那一行没写时间时退回片段写入时间。
	WrittenAt time.Time
	// Stale 表示观测已经过期，不构成当前依据。
	Stale bool
	// Reasons 是固定词汇的判定依据，按字典序去重。
	Reasons    []string
	ObservedAt time.Time
}

// AuxOnly 恒为真：辅助状态解析只作展示线索，不参与派发、写权与验收。
func (AuxTurnReading) AuxOnly() bool { return true }

// AgentState 把这份观测写成 Agent 状态事实。
// 来源固定为 AuxAgentSource，Message 始终为空：本包不保留也不回传任何正文。
func (r AuxTurnReading) AgentState() AgentState {
	st := AgentState{
		Status:     r.Status,
		Kind:       r.Kind,
		Source:     AuxAgentSource,
		ReportedAt: r.WrittenAt,
		Stale:      r.Stale,
	}
	if st.ReportedAt.IsZero() {
		st.ReportedAt = r.ObservedAt
	}
	return st
}

// ApplyAuxAgent 把辅助观测叠加到已有的 Agent 事实上，只用于“程序什么都没上报”的场合。
//
// 规则：
//   - 已经有一个非 unreported 的主观测（程序自报或人工标记）时，它一个字段都不改；
//   - 辅助观测自己读不出状态时，原样返回主观测；
//   - 叠加结果带 AuxAgentSource 来源并如实保留 Stale；
//   - 它不接收也不返回进程事实或交付结论，因此不可能改变派发、写权与验收。
func ApplyAuxAgent(primary AgentState, aux AuxTurnReading) AgentState {
	if primary.Status != AgentUnreported {
		return primary
	}
	if aux.Status == AgentUnreported {
		return primary
	}
	return aux.AgentState()
}

// ReadAuxTurn 从有界 transcript 片段里读出本轮状态。
func ReadAuxTurn(in AuxTurnInput) AuxTurnReading {
	tr := in.Transcript
	out := AuxTurnReading{
		Address: tr.Address, CLI: tr.CLI,
		Status: AgentUnreported, ObservedAt: in.ObservedAt,
	}
	rs := &auxReasonSet{}
	lines := auxUsableLines(tr, rs)

	var reading *auxLineReading
	switch {
	case tr.CLI == AuxClaude:
		reading = auxClaudeTurn(lines)
	case tr.CLI == AuxCodex:
		reading = auxCodexTurn(lines)
	case tr.CLI.PiKind():
		reading = auxPiTurn(lines)
	default:
		rs.add("cli_unsupported")
	}

	if reading == nil {
		if len(lines) == 0 {
			rs.add("no_usable_lines")
		} else {
			rs.add("no_turn_evidence")
		}
		if tr.Truncated {
			rs.add("transcript_truncated")
		}
		out.Reasons = rs.list()
		return out
	}

	out.Status, out.Kind = reading.status, reading.kind
	out.ToolPending, out.Asked = reading.toolPending, reading.asked
	out.Basis = reading.basis
	out.WrittenAt = auxWrittenAt(reading.atMs, tr.WrittenMs)
	rs.add(reading.reasons...)
	if tr.Truncated {
		rs.add("transcript_truncated")
	}
	out.Stale = auxTurnStale(out, tr.WrittenMs, reading.atMs, in.ObservedAt)
	if out.Stale {
		rs.add("observation_stale")
	}
	out.Reasons = rs.list()
	return out
}

// auxLineReading 是一行证据给出的中间结论。
type auxLineReading struct {
	status      AgentStatus
	kind        string
	toolPending bool
	asked       bool
	basis       string
	atMs        int64
	reasons     []string
}

// auxUsableLines 过滤片段：残行与空行丢掉，非 JSON 对象行进不了结论。
func auxUsableLines(tr AuxTranscript, rs *auxReasonSet) []map[string]any {
	lines := tr.Lines
	if tr.FirstLinePartial && len(lines) > 0 {
		lines = lines[1:]
		rs.add("first_line_partial")
	}
	out := make([]map[string]any, 0, len(lines))
	for _, raw := range lines {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		obj, ok := auxDecodeObject(s)
		if !ok {
			rs.add("line_not_json")
			continue
		}
		out = append(out, obj)
	}
	return out
}

// auxLineMs 读出这一行自带的时间（节点时钟毫秒）；没有或不认识就返回 0。
func auxLineMs(obj map[string]any) int64 {
	ts, _ := obj["timestamp"].(string)
	return auxParseRFC3339Ms(ts)
}

// auxWrittenAt 决定结论那一行的时刻；那一行没写时间时退回片段的写入时间。
func auxWrittenAt(lineMs, writtenMs int64) time.Time {
	ms := lineMs
	if ms <= 0 {
		ms = writtenMs
	}
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// auxTurnStale 报告这份观测是否已经过期。写入时间未知不算过期：
// 那只是无从判断新鲜度，而 Stale 说的是“已知它旧了”。
func auxTurnStale(r AuxTurnReading, writtenMs, lineMs int64, observedAt time.Time) bool {
	if observedAt.IsZero() {
		return false
	}
	ref := writtenMs
	if ref <= 0 {
		ref = lineMs
	}
	if ref <= 0 {
		return false
	}
	age := observedAt.UnixMilli() - ref
	switch {
	case r.ToolPending:
		return age > auxToolFreshMs
	case r.Status == AgentWorking:
		return age > auxWorkingFreshMs
	default:
		return age > auxSettledFreshMs
	}
}

// Claude Code：一轮以 `system/turn_duration`（约 2.1 起）或 `system/stop_hook_summary`
// 结束，早先的版本以“带 end_turn 的文本回答”结束；人的打断也结束这一轮。
// 人自己跑的命令（`/model`、`/cost`、`!` 开头）写在 user 角色里，且后面没有一轮跟着：
// 把它读成一次提问，会让“上一轮已经结束”的界面一直停在 working。
func auxClaudeTurn(lines []map[string]any) *auxLineReading {
	localOutput := false
	ranLocal := false
	for i := len(lines) - 1; i >= 0; i-- {
		j := lines[i]
		if side, _ := j["isSidechain"].(bool); side {
			// 旁链（子会话）里的一轮不是这个终端屏幕上那一轮。
			continue
		}
		at := auxLineMs(j)
		switch j["type"] {
		case "system":
			subtype, _ := j["subtype"].(string)
			switch subtype {
			case "turn_duration", "stop_hook_summary":
				return &auxLineReading{status: AgentTurnDone, basis: "system:" + subtype, atMs: at}
			case "compact_boundary":
				if ranLocal {
					return &auxLineReading{status: AgentTurnDone, basis: "system:compact_boundary", atMs: at}
				}
			}
			continue
		case "user":
			text := auxClaudeUserText(j)
			if strings.HasPrefix(text, "[Request interrupted by user") {
				return &auxLineReading{status: AgentTurnDone, basis: "user:interrupted", atMs: at}
			}
			if meta, _ := j["isMeta"].(bool); meta {
				continue
			}
			if compact, _ := j["isCompactSummary"].(bool); compact {
				continue
			}
			if auxClaudeLocalOutput(text) {
				localOutput, ranLocal = true, true
				continue
			}
			if localOutput && auxClaudeLocalCommand(text) {
				localOutput = false
				continue
			}
			return &auxLineReading{status: AgentWorking, basis: "user:prompt", atMs: at}
		case "assistant":
			kinds, asks := auxClaudeToolUse(j)
			if kinds {
				r := &auxLineReading{status: AgentWorking, toolPending: true, basis: "assistant:tool_use", atMs: at}
				if asks {
					r.asked, r.kind = true, "question"
					r.status = AgentBlocked
					r.reasons = []string{"ask_user_question"}
				}
				return r
			}
			if reason, _ := auxAssistantMessage(j)["stop_reason"].(string); reason == "end_turn" && auxClaudeHasText(j) {
				// 思考先于回答，带的是同一个 stop_reason：有 text 才是那一轮的收尾。
				return &auxLineReading{status: AgentTurnDone, basis: "assistant:end_turn", atMs: at}
			}
			return &auxLineReading{status: AgentWorking, basis: "assistant:working", atMs: at}
		}
	}
	return nil
}

// auxClaudeUserText 把 user 行的内容读成文本。内容可能是字符串，也可能是内容块数组。
func auxClaudeUserText(j map[string]any) string {
	msg := auxAssistantMessage(j)
	switch content := msg["content"].(type) {
	case string:
		return strings.TrimSpace(content)
	case []any:
		var b strings.Builder
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := block["text"].(string); ok {
				b.WriteString(text)
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

// auxAssistantMessage 取出 assistant/user 行里的 message 对象。
func auxAssistantMessage(j map[string]any) map[string]any {
	msg, _ := j["message"].(map[string]any)
	if msg == nil {
		return map[string]any{}
	}
	return msg
}

// auxClaudeToolUse 报告这一行里有没有 tool_use 块，以及那个块是不是在问人。
func auxClaudeToolUse(j map[string]any) (has bool, asks bool) {
	blocks, _ := auxAssistantMessage(j)["content"].([]any)
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := block["type"].(string)
		if kind != "tool_use" {
			continue
		}
		has = true
		if name, _ := block["name"].(string); name == "AskUserQuestion" {
			asks = true
		}
	}
	return has, asks
}

// auxClaudeHasText 报告 assistant 行里有没有 text 块。
func auxClaudeHasText(j map[string]any) bool {
	blocks, _ := auxAssistantMessage(j)["content"].([]any)
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if kind, _ := block["type"].(string); kind == "text" {
			return true
		}
	}
	return false
}

// auxClaudeLocalOutput 报告这一行是不是人自己跑的命令的输出。
func auxClaudeLocalOutput(text string) bool {
	for _, tag := range []string{"<local-command-stdout>", "<local-command-stderr>", "<bash-stdout>", "<bash-stderr>"} {
		if strings.HasPrefix(text, tag) {
			return true
		}
	}
	return false
}

// auxClaudeLocalCommand 报告这一行是不是人自己跑的命令本身。
func auxClaudeLocalCommand(text string) bool {
	return strings.HasPrefix(text, "<command-name>") || strings.HasPrefix(text, "<bash-input>")
}

// Codex：`task_started` 与 `task_complete` / `turn_aborted` 夹住每一轮；
// 在这之间最新的一条 response_item 若是 `*_call`，那个调用还没有输出，就是有工具悬着。
func auxCodexTurn(lines []map[string]any) *auxLineReading {
	newest := ""
	for i := len(lines) - 1; i >= 0; i-- {
		j := lines[i]
		at := auxLineMs(j)
		payload, _ := j["payload"].(map[string]any)
		ptype, _ := payload["type"].(string)
		typ, _ := j["type"].(string)
		switch typ {
		case "event_msg":
			switch ptype {
			case "task_complete", "turn_aborted":
				return &auxLineReading{status: AgentTurnDone, basis: "event_msg:" + ptype, atMs: at}
			case "task_started":
				r := &auxLineReading{status: AgentWorking, basis: "event_msg:task_started", atMs: at}
				if strings.HasSuffix(newest, "_call") {
					r.toolPending = true
					r.reasons = []string{"call_without_output:" + newest}
				}
				return r
			}
		case "response_item":
			if newest == "" {
				newest = ptype
			}
		}
	}
	return nil
}

// auxPiAskTools 是 pi 里会向人提问的调用名。
var auxPiAskTools = map[string]bool{"ask": true, "ask_user_question": true, "AskUserQuestion": true}

// pi：assistant 的一条消息以“不是因为要用工具”的原因停下来，这一轮就结束了。
func auxPiTurn(lines []map[string]any) *auxLineReading {
	for i := len(lines) - 1; i >= 0; i-- {
		j := lines[i]
		if typ, _ := j["type"].(string); typ != "message" {
			continue
		}
		at := auxLineMs(j)
		msg, _ := j["message"].(map[string]any)
		role, _ := msg["role"].(string)
		switch role {
		case "assistant":
			stop, _ := msg["stopReason"].(string)
			if stop == "toolUse" {
				r := &auxLineReading{status: AgentWorking, toolPending: true, basis: "message:toolUse", atMs: at}
				if names := auxPiToolCallNames(msg); len(names) > 0 {
					r.reasons = []string{"tool_call:" + names[0]}
					for _, name := range names {
						if auxPiAskTools[name] {
							r.asked, r.kind, r.status = true, "question", AgentBlocked
							r.reasons = append(r.reasons, "ask_user_question")
							break
						}
					}
				}
				return r
			}
			switch stop {
			case "stop", "aborted", "error", "length":
				basis := "message:" + stop
				if stop == "stop" {
					basis = "message:stop"
				}
				return &auxLineReading{status: AgentTurnDone, basis: basis, atMs: at}
			}
			return &auxLineReading{status: AgentWorking, basis: "message:assistant_working", atMs: at}
		case "user", "toolResult":
			return &auxLineReading{status: AgentWorking, basis: "message:" + role, atMs: at}
		}
	}
	return nil
}

// auxPiToolCallNames 取出 pi 一条 assistant 消息里的工具调用名。
func auxPiToolCallNames(msg map[string]any) []string {
	blocks, _ := msg["content"].([]any)
	var out []string
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if kind, _ := block["type"].(string); kind != "toolCall" {
			continue
		}
		if name, _ := block["name"].(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}
