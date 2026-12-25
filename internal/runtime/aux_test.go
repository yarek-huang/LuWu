package runtime

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// 本文件是辅助观测的契约测试：不比对具体结论（那是 golden 的事），只守边界。
//
// 要守住的三件事：
//   - 辅助观测碰不到本机：这两个文件不许导入任何做 IO 的包，样本之外没有输入；
//   - 辅助观测碰不到决策：它们不引用进程事实、交付结论、派发与输入授权的任何符号；
//   - 辅助观测不冒充说法：结论里的来源、未知与过期的关系始终自洽。

// auxSourceFiles 是被契约约束的两个实现文件。
var auxSourceFiles = []string{"auxsession.go", "auxturn.go"}

// auxAllowedImports 是这两个文件允许导入的包：全是纯计算的，没有一个能做 IO。
var auxAllowedImports = []string{"encoding/json", "path", "slices", "strings", "time"}

// auxForbiddenIdents 是这两个文件绝不引用的符号：它们都通向进程事实、交付结论、
// 派发或输入授权。任何一条出现在这里，都说明辅助观测伸进了不该伸的地方。
var auxForbiddenIdents = []string{
	"ProcessState", "ProcessFromRecord", "ProcessPreparing", "ProcessLaunchUnknown",
	"ProcessRunning", "ProcessExited", "ProcessStopped", "ProcessUnknown",
	"DeliveryState", "DeliveryNone", "DeliveryReview", "DeliveryPass", "DeliveryRejected", "DeliveryStale",
	"LaunchClaim", "LaunchGate", "StartOnce", "StartRequest", "Interrupt",
	"AttachControlled", "AttachObserved", "AttachRequest", "WriteInput", "Resize",
	"Reconcile", "NodeObservation", "Attestation", "ReceiptIdentity",
}

func auxParseFiles(t *testing.T) []*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	out := make([]*ast.File, 0, len(auxSourceFiles))
	for _, name := range auxSourceFiles {
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("解析 %s 失败: %v", name, err)
		}
		out = append(out, f)
	}
	// 第二遍取完整的语法树。
	full := make([]*ast.File, 0, len(auxSourceFiles))
	fset = token.NewFileSet()
	for _, name := range auxSourceFiles {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("解析 %s 失败: %v", name, err)
		}
		full = append(full, f)
	}
	return full
}

// 验收：辅助观测只吃注入样本。这两个文件不许导入任何能做 IO 或起进程的包。
func TestAuxImportsOnlyPureComputation(t *testing.T) {
	for _, f := range auxParseFiles(t) {
		for _, imp := range f.Imports {
			path := ""
			if imp.Path != nil {
				path = imp.Path.Value
			}
			if len(path) >= 2 {
				path = path[1 : len(path)-1]
			}
			if !slices.Contains(auxAllowedImports, path) {
				t.Errorf("%s 导入了 %q：辅助观测只允许纯计算的包（本机文件、进程、网络一概不碰）", f.Name.Name, path)
			}
		}
	}
}

// 验收：辅助观测不影响正式派发、写权与验收。这两个文件绝不引用相关符号。
func TestAuxNeverTouchesDecisions(t *testing.T) {
	used := map[string]bool{}
	for _, f := range auxParseFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				used[id.Name] = true
			}
			return true
		})
	}
	for _, name := range auxForbiddenIdents {
		if used[name] {
			t.Errorf("辅助观测引用了 %s：它不是辅助观测该碰的东西（进程事实、交付、派发与写权另行判断）", name)
		}
	}
}

func TestAuxDecisionWeightIsZero(t *testing.T) {
	if AuxDecisionWeight != 0 {
		t.Fatalf("AuxDecisionWeight = %d, 必须是 0", AuxDecisionWeight)
	}
	var link AuxSessionLink
	var turn AuxTurnReading
	if !link.AuxOnly() || !turn.AuxOnly() {
		t.Fatal("两种结论都必须自报只作展示")
	}
}

// auxTestInc 是一份要素齐全的实例标识，供合并用例复用。
func auxTestInc(addr TerminalAddress) Incarnation {
	return Incarnation{
		CoreID: "core-1", CorePid: 100, HolderInstance: "holder-1", HolderPid: 200,
		Address: addr, CreatedMs: 1700000000000, Pid: 4101,
	}
}

// auxTestMerge 是一份身份齐全、可以真的写进去的合并请求。
// 每个子测试只改一处，看那一处是否足以让合并被拒。
func auxTestMerge(now time.Time) AuxAgentMerge {
	inc := auxTestInc("t1")
	return AuxAgentMerge{
		Primary: AgentState{Status: AgentUnreported, Source: "runtime", ReportedAt: now},
		Target: AuxTarget{
			Record:    TerminalRecord{Address: "t1", State: TerminalLive},
			Incarnate: inc, CLI: AuxClaude,
		},
		Link: AuxSessionLink{
			CLI: AuxClaude, Address: "t1", SessionID: "ses-claude-0001",
			Known: true, Basis: AuxBasisFolder, ObservedAt: now,
		},
		Turn: AuxTurnReading{
			Address: "t1", CLI: AuxClaude, SessionID: "ses-claude-0001", Incarnate: inc,
			Status: AgentTurnDone, Basis: "system:turn_duration",
			WrittenAt: now, ObservedAt: now,
		},
	}
}

// 验收：辅助观测不冒充程序自报，也改不动已经有的说法。
func TestAuxAgentMergeNeverOverridesAProgramReport(t *testing.T) {
	now := time.Unix(1700000010, 0).UTC()

	t.Run("a program report is left alone", func(t *testing.T) {
		m := auxTestMerge(now)
		m.Primary = AgentState{Status: AgentWorking, Source: "program_report", ReportedAt: now}
		got, ok := m.Apply()
		if ok || got != m.Primary {
			t.Fatalf("叠加后变了 (applied=%v): %+v, 原来是 %+v", ok, got, m.Primary)
		}
	})

	t.Run("a human mark is left alone", func(t *testing.T) {
		m := auxTestMerge(now)
		m.Primary = AgentState{Status: AgentBlocked, Kind: "question", Source: "human_mark", ReportedAt: now}
		if got, ok := m.Apply(); ok || got != m.Primary {
			t.Fatalf("标注被辅助观测改掉了 (applied=%v): %+v", ok, got)
		}
	})

	t.Run("an unreported state is filled in with an aux source", func(t *testing.T) {
		m := auxTestMerge(now)
		got, ok := m.Apply()
		if !ok {
			t.Fatal("身份齐全的合并应当写得进去")
		}
		if got.Status != AgentTurnDone {
			t.Fatalf("状态 = %s, 想要 turn_done", got.Status)
		}
		if got.Source != AuxAgentSource || got.Source == "program_report" {
			t.Fatalf("来源 = %q, 想要 %q：辅助观测不能冒充程序上报", got.Source, AuxAgentSource)
		}
		if got.Stale {
			t.Fatal("写进去的观测不能是过期的")
		}
	})

	t.Run("no transcript text is carried", func(t *testing.T) {
		if st := auxTestMerge(now).Turn.AgentState(); st.Message != "" {
			t.Fatalf("Message = %q：辅助观测不回传任何正文", st.Message)
		}
	})
}

// 验收：陈旧、末行损坏与不可靠的证据都不补位，也绝不跨会话、跨终端、跨实例附加。
func TestAuxAgentMergeRefusesUnreliableOrCrossedEvidence(t *testing.T) {
	now := time.Unix(1700000010, 0).UTC()
	cases := []struct {
		name string
		edit func(*AuxAgentMerge)
	}{
		{"an unreadable reading changes nothing", func(m *AuxAgentMerge) {
			m.Turn.Status, m.Turn.Basis = AgentUnreported, ""
		}},
		{"a stale reading is not applied", func(m *AuxAgentMerge) {
			m.Turn.Stale = true
			m.Turn.Reasons = []string{"observation_stale"}
		}},
		{"a truncated fragment is not applied", func(m *AuxAgentMerge) {
			m.Turn.Reasons = []string{"transcript_truncated"}
		}},
		{"a corrupt tail is not applied", func(m *AuxAgentMerge) {
			m.Turn.Reasons = []string{"last_line_unparsed", "line_not_json"}
		}},
		{"an over-limit fragment is not applied", func(m *AuxAgentMerge) {
			m.Turn.Reasons = []string{"transcript_lines_over_limit"}
		}},
		{"a reading from another session is not applied", func(m *AuxAgentMerge) {
			m.Turn.SessionID = "ses-claude-0002"
		}},
		{"a reading with no session is not applied", func(m *AuxAgentMerge) { m.Turn.SessionID = "" }},
		{"a reading from another terminal is not applied", func(m *AuxAgentMerge) {
			m.Turn.Address = "t2"
		}},
		{"a reading from another instance is not applied", func(m *AuxAgentMerge) {
			m.Turn.Incarnate.Pid = 4202
		}},
		{"a reading with no instance is not applied", func(m *AuxAgentMerge) {
			m.Turn.Incarnate = Incarnation{}
		}},
		{"a reading from another CLI is not applied", func(m *AuxAgentMerge) {
			m.Turn.CLI = AuxCodex
		}},
		{"an unknown association is not applied", func(m *AuxAgentMerge) {
			m.Link.Known, m.Link.SessionID, m.Link.Basis = false, "", AuxBasisNone
		}},
		{"a stale association is not applied", func(m *AuxAgentMerge) { m.Link.Stale = true }},
		{"an association for another terminal is not applied", func(m *AuxAgentMerge) {
			m.Link.Address = "t2"
		}},
		{"a finished terminal is not applied", func(m *AuxAgentMerge) {
			m.Target.Record.State = TerminalFinished
		}},
		{"an incomplete incarnation is not applied", func(m *AuxAgentMerge) {
			m.Target.Incarnate.Pid = 0
		}},
		{"a program-confirmed session is not replaced", func(m *AuxAgentMerge) {
			m.Target.ReportedSession = "ses-claude-0001"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := auxTestMerge(now)
			c.edit(&m)
			if got, ok := m.Apply(); ok || got != m.Primary {
				t.Fatalf("不该写进去，却写了: applied=%v 结果=%+v", ok, got)
			}
		})
	}
}

// 验收：解析自己判规模。调用方给的输入没有上限时，越界就不解析、回未知。
func TestAuxTranscriptBoundsAreSelfEnforced(t *testing.T) {
	now := time.Unix(1700000010, 0).UTC()
	line := `{"type":"system","subtype":"turn_duration","timestamp":"2023-11-14T22:13:41Z"}`
	base := func(lines []string) AuxTurnInput {
		return AuxTurnInput{ObservedAt: now, Transcript: AuxTranscript{
			Address: "t1", CLI: AuxClaude, SessionID: "ses-claude-0001",
			Incarnate: auxTestInc("t1"), Lines: lines, WrittenMs: 1700000010000,
		}}
	}

	t.Run("too many lines is unknown", func(t *testing.T) {
		lines := make([]string, AuxMaxTranscriptLines+1)
		for i := range lines {
			lines[i] = line
		}
		r := ReadAuxTurn(base(lines))
		if r.Status != AgentUnreported {
			t.Fatalf("越界了还给结论: %s", r.Status)
		}
		if !slices.Contains(r.Reasons, "transcript_lines_over_limit") {
			t.Fatalf("依据里没有条目越界: %v", r.Reasons)
		}
		if r.Reliable() {
			t.Fatal("越界的观测不可靠")
		}
	})

	t.Run("an over-long line is unknown", func(t *testing.T) {
		long := `{"type":"assistant","pad":"` + strings.Repeat("x", AuxMaxTranscriptLineBytes) + `"}`
		r := ReadAuxTurn(base([]string{long}))
		if r.Status != AgentUnreported || !slices.Contains(r.Reasons, "transcript_line_over_limit") {
			t.Fatalf("行长越界应当回未知: %s %v", r.Status, r.Reasons)
		}
	})

	t.Run("an over-total fragment is unknown", func(t *testing.T) {
		pad := strings.Repeat("y", AuxMaxTranscriptLineBytes-128)
		lines := make([]string, 0, AuxMaxTranscriptBytes/AuxMaxTranscriptLineBytes+2)
		for i := 0; i <= AuxMaxTranscriptBytes/AuxMaxTranscriptLineBytes+1; i++ {
			lines = append(lines, `{"type":"assistant","pad":"`+pad+`"}`)
		}
		r := ReadAuxTurn(base(lines))
		if r.Status != AgentUnreported || !slices.Contains(r.Reasons, "transcript_bytes_over_limit") {
			t.Fatalf("总量越界应当回未知: %s %v", r.Status, r.Reasons)
		}
	})

	t.Run("a corrupt last line is read but not reliable", func(t *testing.T) {
		r := ReadAuxTurn(base([]string{line, `{"type":"assistant","message":{"stop_rea`}))
		if r.Status != AgentTurnDone {
			t.Fatalf("读得出的那一行仍应给出结论: %s", r.Status)
		}
		if !slices.Contains(r.Reasons, "last_line_unparsed") {
			t.Fatalf("没有记下末行损坏: %v", r.Reasons)
		}
		if r.Reliable() {
			t.Fatal("末行损坏的观测不可靠，不能补位")
		}
	})

	t.Run("a clean fragment is reliable", func(t *testing.T) {
		r := ReadAuxTurn(base([]string{line}))
		if !r.Reliable() {
			t.Fatalf("干净片段应当可靠: %v", r.Reasons)
		}
		if r.SessionID != "ses-claude-0001" || !r.Incarnate.SameProcess(auxTestInc("t1")) {
			t.Fatal("观测必须带出它自己的身份")
		}
	})

	t.Run("a truncated fragment is not reliable", func(t *testing.T) {
		in := base([]string{line})
		in.Transcript.Truncated = true
		if ReadAuxTurn(in).Reliable() {
			t.Fatal("截断的片段不足以补位")
		}
	})
}

// 验收：会话文件片段也自己判规模，越界不解析。
func TestAuxSnippetBoundsAreSelfEnforced(t *testing.T) {
	if _, ok := auxFirstJSONObject(strings.Repeat("z", AuxMaxSnippetBytes+1)); ok {
		t.Fatal("超长的会话片段不该被解析")
	}
	if _, _, _, _, _, ok := auxRolloutMeta(strings.Repeat("z", AuxMaxSnippetBytes+1)); ok {
		t.Fatal("超长的 rollout 首行不该被解析")
	}
	now := time.Unix(1700000010, 0).UTC()
	sample := AuxSample{
		ObservedAt: now,
		Targets: []AuxTarget{{
			Record:    TerminalRecord{Address: "t1", State: TerminalLive, Cwd: "/proj/app"},
			Incarnate: auxTestInc("t1"), CLI: AuxClaude,
		}},
		Procs: []AuxProcSample{{
			Pid: 4101, StartedMs: 1700000000000, CLI: AuxClaude, Cwd: "/proj/app", Terminal: "t1",
		}},
		Claude: []AuxClaudeSession{{
			ConfigDir: "/home/dev/.claude", Pid: 4101, MtimeMs: 1700000005000,
			Text: strings.Repeat("z", AuxMaxSnippetBytes+1),
		}},
		Roots: []string{"/home/dev/.claude"},
	}
	for _, l := range AssociateSessions(sample) {
		if l.Known {
			t.Fatalf("片段越界却给出了会话: %+v", l)
		}
		if !slices.Contains(l.Reasons, "claude_session_text_over_limit") {
			t.Fatalf("依据里没有片段越界: %v", l.Reasons)
		}
	}
}

// 验收：本包没有“无身份校验的公开合并入口”。导出的函数与方法就是下面这些，多一个都要先改这里。
func TestAuxExportedSurfaceIsClosed(t *testing.T) {
	want := []string{
		"AuxAgentMerge.Apply", "AuxCLI.PiKind", "AuxSessionLink.AuxOnly",
		"AuxTurnReading.AgentState", "AuxTurnReading.AuxOnly", "AuxTurnReading.Reliable",
		"AssociateSessions", "ReadAuxTurn",
	}
	var got []string
	for _, f := range auxParseFiles(t) {
		for _, d := range f.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if !decl.Name.IsExported() {
					continue
				}
				name := decl.Name.Name
				if decl.Recv != nil && len(decl.Recv.List) > 0 {
					name = auxRecvTypeName(decl.Recv.List[0].Type) + "." + name
				}
				got = append(got, name)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.IsExported() {
						got = append(got, ts.Name.Name)
					}
				}
			}
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	// 类型名单独比：它们不参与“合并入口”，但必须显式列出。
	types := []string{"AuxAgentMerge", "AuxBasis", "AuxBounds", "AuxCLI", "AuxClaudeSession",
		"AuxClock", "AuxPiFile", "AuxProcSample", "AuxRollout", "AuxSample", "AuxSessionLink",
		"AuxTarget", "AuxTranscript", "AuxTurnInput", "AuxTurnReading"}
	want = append(want, types...)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("导出的函数/类型与约定不一致：\n实际: %v\n期望: %v", got, want)
	}
	// 合并入口只能有一个，而且必须带身份（AuxAgentMerge.Apply）。
	if slices.Contains(got, "ApplyAuxAgent") {
		t.Fatal("ApplyAuxAgent 这种无身份校验的公开合并入口不得存在")
	}
}

// auxRecvTypeName 取出接收者类型名（指针或值）。
func auxRecvTypeName(expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// auxGoldenCases 读出 golden 用例文件，供不变量测试复用。
func auxGoldenCases(t *testing.T) []auxGoldenCase {
	t.Helper()
	raw, err := os.ReadFile(auxCasesPath)
	if err != nil {
		t.Fatalf("读用例失败: %v", err)
	}
	var doc struct {
		Cases []auxGoldenCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析用例失败: %v", err)
	}
	return doc.Cases
}

// 验收：结论的自洽性在整个样本库上成立。
func TestAuxCorpusInvariants(t *testing.T) {
	cases := auxGoldenCases(t)
	links, turns := 0, 0
	for _, c := range cases {
		if c.Associate != nil {
			before := auxSampleSignature(*c.Associate)
			for _, l := range AssociateSessions(*c.Associate) {
				links++
				if l.Known != (l.SessionID != "") {
					t.Fatalf("%s: known=%v 但 session=%q", c.Name, l.Known, l.SessionID)
				}
				if l.SessionID != "" && l.Basis == AuxBasisNone {
					t.Fatalf("%s: 有会话却没有依据", c.Name)
				}
				if l.Stale && l.Known {
					t.Fatalf("%s: 过期观测不能给出当前会话", c.Name)
				}
				if !slices.IsSorted(l.Reasons) || len(slices.Compact(slices.Clone(l.Reasons))) != len(l.Reasons) {
					t.Fatalf("%s: reasons 没有排序去重: %v", c.Name, l.Reasons)
				}
				if !l.ObservedAt.Equal(c.Associate.ObservedAt) {
					t.Fatalf("%s: 观测时间应取自样本", c.Name)
				}
				if l.CLI == "" && l.Basis != AuxBasisNone {
					t.Fatalf("%s: 不知道是哪个 CLI 却给了结论", c.Name)
				}
			}
			// 关联不能改写调用方交进来的样本。
			if after := auxSampleSignature(*c.Associate); after != before {
				t.Fatalf("%s: AssociateSessions 改写了输入样本", c.Name)
			}
			// 目标顺序不影响结论。
			reversed := *c.Associate
			reversed.Targets = slices.Clone(c.Associate.Targets)
			slices.Reverse(reversed.Targets)
			got := AssociateSessions(*c.Associate)
			want := AssociateSessions(reversed)
			if len(got) != len(want) {
				t.Fatalf("%s: 结论条数与顺序无关这件事不成立", c.Name)
			}
			for i := range got {
				if got[i].Address != want[i].Address || got[i].SessionID != want[i].SessionID ||
					got[i].Known != want[i].Known || got[i].Basis != want[i].Basis || got[i].Stale != want[i].Stale {
					t.Fatalf("%s: 第 %d 条结论随输入顺序变化了", c.Name, i)
				}
			}
		}
		if c.Turn != nil {
			turns++
			r := ReadAuxTurn(*c.Turn)
			if r.Status == AgentUnreported && r.Basis != "" {
				t.Fatalf("%s: 读不出状态却给了依据 %q", c.Name, r.Basis)
			}
			if r.Asked && (r.Kind != "question" || r.Status != AgentBlocked) {
				t.Fatalf("%s: 提问必须落成 blocked/question，实得 %s/%s", c.Name, r.Status, r.Kind)
			}
			if !r.ToolPending && r.Asked {
				t.Fatalf("%s: 提问也是一种悬着的调用", c.Name)
			}
			st := r.AgentState()
			if st.Status != r.Status || st.Source != AuxAgentSource || st.Stale != r.Stale {
				t.Fatalf("%s: AgentState 与观测不一致: %+v", c.Name, st)
			}
			if st.Message != "" {
				t.Fatalf("%s: AgentState 带出了正文", c.Name)
			}
			if !slices.IsSorted(r.Reasons) || len(slices.Compact(slices.Clone(r.Reasons))) != len(r.Reasons) {
				t.Fatalf("%s: reasons 没有排序去重: %v", c.Name, r.Reasons)
			}
			if !r.ObservedAt.Equal(c.Turn.ObservedAt) {
				t.Fatalf("%s: 观测时间应取自样本", c.Name)
			}
		}
	}
	if links == 0 || turns == 0 {
		t.Fatalf("样本库里两类用例都要有：关联 %d 条、状态 %d 条", links, turns)
	}
}

// auxSampleSignature 把样本里可能被改写的部分写成一段可比较的文本。
func auxSampleSignature(s AuxSample) string {
	var b []byte
	add := func(parts ...string) {
		for _, p := range parts {
			b = append(b, p...)
			b = append(b, '\x00')
		}
		b = append(b, '\n')
	}
	for _, t2 := range s.Targets {
		add(string(t2.Record.Address), t2.ReportedSession, t2.Record.Cwd)
	}
	for _, p := range s.Procs {
		add(p.OpenFiles...)
		add(p.Argv...)
	}
	for _, c := range s.Claude {
		add(c.Text)
	}
	for _, r := range s.Rollouts {
		add(r.Head)
	}
	for _, f := range s.PiFiles {
		add(f.Path)
	}
	return string(b)
}
