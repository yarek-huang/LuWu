package runtime

import (
	"slices"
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
//   - 只吃样本：样本之外没有输入。片段的行数、单行长度与总字节数都由本文件自己再判一次
//     （见 AuxMaxTranscriptLines / AuxMaxTranscriptLineBytes / AuxMaxTranscriptBytes），
//     越界就不解析、直接回未知 —— 不靠调用方自律。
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

// 辅助状态解析自己再判一次的规模上限。
//
// 调用方给有界是自律，不是保证：一份没有上限的片段足以把一次解析变成一次拒绝服务，
// 而“样本之外没有输入”这条边界也就不成立了。所以条目数、单行长度与总字节数都在这里
// 判第二遍，越界就不解析、直接回未知（见 auxTranscriptBound）。
const (
	// AuxMaxTranscriptLines 是一次辅助状态解析允许的最大行数。
	AuxMaxTranscriptLines = 512
	// AuxMaxTranscriptLineBytes 是单行允许的最大字节数。一行 JSONL 超过它，
	// 要么不是这个 CLI 写的，要么是撕裂的一次写入。
	AuxMaxTranscriptLineBytes = 32 * 1024
	// AuxMaxTranscriptBytes 是整份片段允许的最大总字节数。
	AuxMaxTranscriptBytes = 256 * 1024
)

// auxUnreliableReasons 是让一份观测不足以补位的固定词汇依据。
//
// 它们说的是同一件事：这份片段不足以证明“现在是什么状态”。越界、截断、末尾那一行
// 读不出来、中间有读不出来的行 —— 每一条都可能正好藏着最新的那一行。
var auxUnreliableReasons = []string{
	"transcript_lines_over_limit",
	"transcript_line_over_limit",
	"transcript_bytes_over_limit",
	"transcript_truncated",
	"last_line_unparsed",
	"line_not_json",
}

// AuxTranscript 是一份有界 transcript 片段。
//
// Lines 是按文件顺序的行。FirstLinePartial 为真时第一行是从文件中途读起的残行，
// 必须丢弃：残行里的字段可能被截断成另一个值。
//
// 身份三件（Address、SessionID、Incarnate）必须由采集方一起给出：没有身份的观测
// 读得出状态，却对不上任何一个终端或会话，因此不可能被写进 Agent 事实（见 AuxAgentMerge）。
type AuxTranscript struct {
	Address TerminalAddress
	CLI     AuxCLI
	// SessionID 是这份 transcript 所属的会话；未知为空。空会话的观测不能补位。
	SessionID string
	// Incarnate 是采集这份 transcript 时那个终端的实例标识；未知为零值。
	Incarnate Incarnation
	Lines     []string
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
	// SessionID 与 Incarnate 是这份观测的身份：它是在哪个终端的哪个实例、
	// 哪一段会话里读出来的。补位时必须与主观测和已核实的关联三者一致。
	SessionID string
	Incarnate Incarnation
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

// Reliable 报告这份观测是否足以补位到一份 unreported 的主观测。
//
// 它说的是“可以拿来填”，不是“可信证明”：来源仍是 AuxAgentSource，决策权重仍是 0。
// 过期、读不出状态、截断、越界、末尾那一行读不出来或中间有读不出来的行，都不补位 ——
// 每一条都可能正好把最新的那一行丢在看不见的地方，宁可界面上继续显示未知。
func (r AuxTurnReading) Reliable() bool {
	if r.Stale || r.Status == AgentUnreported {
		return false
	}
	return !slices.ContainsFunc(r.Reasons, func(why string) bool {
		return slices.Contains(auxUnreliableReasons, why)
	})
}

// AuxAgentMerge 是一次“把辅助观测写进 Agent 事实”的请求。
//
// 它是本包唯一被允许改 Agent 事实的入口，而且必须三样齐全：主观测、主观测所属的终端
// （地址 + 实例标识 + 已确认会话），以及一条**已核实**的会话关联与从那条会话读出的
// 本轮观测。三处身份必须两两一致，否则一个字段都不写 —— 这就是“不串台”：一段会话的
// transcript 不可能把结论写给另一个终端、另一个实例或另一段会话。
//
// 没有“只给主观测和观测”的公开合并入口：没有身份校验的合并就是串台本身。
type AuxAgentMerge struct {
	// Primary 是运行时已有的主观测：程序自报、人工标注，或两者都没有时的 unreported。
	Primary AgentState
	// Target 是主观测所属的终端：地址、实例标识与已由钩子/运行时确认的会话。
	Target AuxTarget
	// Link 是已经核实过的会话关联（AssociateSessions 的结论，或由钩子确认的会话）。
	Link AuxSessionLink
	// Turn 是从那条会话的 transcript 里读出的本轮观测。
	Turn AuxTurnReading
}

// Apply 返回叠加后的 Agent 事实，以及是否真的写了。
//
// 不写的情况（都原样返回 Primary，第二个返回值为 false）：
//   - 主观测不是 unreported：程序自报与人工标注优先，辅助观测一个字段都不改；
//   - 主观测的身份不齐：地址缺失、实例要素不全、终端已结束、或程序已经给过会话；
//   - 会话关联不是已知的、过期的、或不是这个终端 / 这个 CLI 的；
//   - 本轮观测不是同一条关联、同一个终端、同一个实例、同一段会话读出来的；
//   - 本轮观测不可靠（见 Reliable）：过期、读不出状态、截断、越界或末行损坏。
//
// 写出的结果来源恒为 AuxAgentSource 且 Stale 恒为假：过期观测进不来，也就不会
// 有一条“当前的”结论其实来自一份旧观测。它不接收也不返回进程事实或交付结论。
func (m AuxAgentMerge) Apply() (AgentState, bool) {
	if m.Primary.Status != AgentUnreported {
		return m.Primary, false
	}
	if !m.sameTerminal() {
		return m.Primary, false
	}
	if !m.Turn.Reliable() {
		return m.Primary, false
	}
	st := m.Turn.AgentState()
	st.Stale = false
	return st, true
}

// sameTerminal 报告关联与本轮观测是否确实出自主观测那一个终端的同一个实例、同一段会话。
func (m AuxAgentMerge) sameTerminal() bool {
	t := m.Target
	if t.Record.Address == "" || t.Record.State == TerminalFinished {
		return false
	}
	if !t.Incarnate.Complete() {
		return false
	}
	// 程序或运行时已经确认过会话：辅助观测只补位，不顶替，也不并排再来一份。
	if t.ReportedSession != "" {
		return false
	}
	if !m.Link.Known || m.Link.Stale || m.Link.SessionID == "" || m.Link.Basis == AuxBasisNone {
		return false
	}
	if m.Link.Address != t.Record.Address {
		return false
	}
	if m.Link.CLI == "" || m.Link.CLI != m.Turn.CLI {
		return false
	}
	if m.Turn.Address != m.Link.Address {
		return false
	}
	// 会话与实例都要对得上：这是“不跨会话附加”那一条。
	if m.Turn.SessionID == "" || m.Turn.SessionID != m.Link.SessionID {
		return false
	}
	return m.Turn.Incarnate.SameProcess(t.Incarnate)
}

// ReadAuxTurn 从有界 transcript 片段里读出本轮状态。
func ReadAuxTurn(in AuxTurnInput) AuxTurnReading {
	tr := in.Transcript
	out := AuxTurnReading{
		Address: tr.Address, CLI: tr.CLI,
		SessionID: tr.SessionID, Incarnate: tr.Incarnate,
		Status: AgentUnreported, ObservedAt: in.ObservedAt,
	}
	rs := &auxReasonSet{}
	lines, ok := auxUsableLines(tr, rs)
	if !ok {
		// 越界：整份片段不解析。读不出来的状态就是未知，不猜一个。
		out.Reasons = rs.list()
		return out
	}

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

// auxTranscriptBound 报告片段是否越过了规模上限。
//
// 越界时不解析：一份没有上限的片段足以把一次解析变成一次拒绝服务，而“样本之外没有
// 输入”这条边界也就不成立了。调用方给了有界样本是自律，这里再判一次是保证。
func auxTranscriptBound(tr AuxTranscript) (string, bool) {
	if len(tr.Lines) > AuxMaxTranscriptLines {
		return "transcript_lines_over_limit", true
	}
	total := 0
	for _, raw := range tr.Lines {
		if len(raw) > AuxMaxTranscriptLineBytes {
			return "transcript_line_over_limit", true
		}
		total += len(raw)
		if total > AuxMaxTranscriptBytes {
			return "transcript_bytes_over_limit", true
		}
	}
	return "", false
}

// auxUsableLines 过滤片段：残行与空行丢掉，非 JSON 对象行进不了结论。
//
// 返回 false 表示片段越过了规模上限，整份不参与结论（见 auxTranscriptBound）。
// 末尾那一条非空行没读成时记下 last_line_unparsed：最新的状态可能正丢在那一行里，
// 因此这份观测不足以补位（见 AuxTurnReading.Reliable）。
func auxUsableLines(tr AuxTranscript, rs *auxReasonSet) ([]map[string]any, bool) {
	if why, over := auxTranscriptBound(tr); over {
		rs.add(why)
		return nil, false
	}
	lines := tr.Lines
	if tr.FirstLinePartial && len(lines) > 0 {
		lines = lines[1:]
		rs.add("first_line_partial")
	}
	out := make([]map[string]any, 0, len(lines))
	// tailOK 记最后一条非空行有没有读成；还没遇到非空行时为真（空片段不算末尾损坏）。
	tailOK, sawLine := true, false
	for _, raw := range lines {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		sawLine = true
		obj, ok := auxDecodeObject(s)
		if !ok {
			rs.add("line_not_json")
			tailOK = false
			continue
		}
		out = append(out, obj)
		tailOK = true
	}
	if sawLine && !tailOK {
		rs.add("last_line_unparsed")
	}
	return out, true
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
