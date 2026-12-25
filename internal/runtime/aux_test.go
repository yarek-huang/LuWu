package runtime

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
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

// 验收：辅助观测不冒充程序自报，也改不动已经有的说法。
func TestApplyAuxAgentNeverOverridesAProgramReport(t *testing.T) {
	now := time.Unix(1700000010, 0).UTC()
	reported := AgentState{Status: AgentWorking, Source: "program_report", ReportedAt: now}
	aux := AuxTurnReading{
		CLI: AuxClaude, Status: AgentTurnDone, Basis: "system:turn_duration",
		WrittenAt: now, ObservedAt: now,
	}

	t.Run("a program report is left alone", func(t *testing.T) {
		got := ApplyAuxAgent(reported, aux)
		if got != reported {
			t.Fatalf("叠加后变了: %+v, 原来是 %+v", got, reported)
		}
	})

	t.Run("a human mark is left alone", func(t *testing.T) {
		marked := AgentState{Status: AgentBlocked, Kind: "question", Source: "human_mark", ReportedAt: now}
		if got := ApplyAuxAgent(marked, aux); got != marked {
			t.Fatalf("标注被辅助观测改掉了: %+v", got)
		}
	})

	t.Run("an unreported state is filled in with an aux source", func(t *testing.T) {
		empty := AgentState{Status: AgentUnreported, Source: "runtime", ReportedAt: now}
		got := ApplyAuxAgent(empty, aux)
		if got.Status != AgentTurnDone {
			t.Fatalf("状态 = %s, 想要 turn_done", got.Status)
		}
		if got.Source != AuxAgentSource {
			t.Fatalf("来源 = %q, 想要 %q：辅助观测不能冒充程序上报", got.Source, AuxAgentSource)
		}
		if got.Source == "program_report" {
			t.Fatal("来源不能是 program_report")
		}
	})

	t.Run("an unreadable aux reading changes nothing", func(t *testing.T) {
		empty := AgentState{Status: AgentUnreported, Source: "runtime", ReportedAt: now}
		if got := ApplyAuxAgent(empty, AuxTurnReading{Status: AgentUnreported}); got != empty {
			t.Fatalf("读不出东西时不该改任何字段: %+v", got)
		}
	})

	t.Run("stale stays stale", func(t *testing.T) {
		stale := aux
		stale.Stale = true
		got := ApplyAuxAgent(AgentState{Status: AgentUnreported}, stale)
		if !got.Stale {
			t.Fatal("过期观测必须以 stale 交出，不能当成当前依据")
		}
	})

	t.Run("no transcript text is carried", func(t *testing.T) {
		if st := aux.AgentState(); st.Message != "" {
			t.Fatalf("Message = %q：辅助观测不回传任何正文", st.Message)
		}
	})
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
