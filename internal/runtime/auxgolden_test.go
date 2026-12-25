package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 本文件是辅助观测的 golden 回归。
//
// 样本放在 testdata/cli-observations/cases.json（自建、脱敏、全部是合成数据），期望放在
// testdata/cli-observations/golden.jsonl（每案一行）。用例只吃文件里的输入，不读仓库之外的任何东西，
// 因此可以在任何机器上重复：跑完 LUWU_AUX_GOLDEN_UPDATE=1 go test 就是重新生成期望，
// 不设这个环境变量就是逐案比对。
//
// 目录名从 aux 改成了 cli-observations：#40，Windows 上 aux 是保留设备名，检出直接失败
// （invalid path）。改名之后 git 里不再有那个路径组件，internal/ci 有一条回归盯着这件事。

const (
	auxCasesPath  = "testdata/cli-observations/cases.json"
	auxGoldenPath = "testdata/cli-observations/golden.jsonl"
)

// auxGoldenCase 是一个用例：要么是一次会话关联，要么是一次辅助状态解析。
type auxGoldenCase struct {
	Name      string        `json:"name"`
	Note      string        `json:"note"`
	Associate *AuxSample    `json:"associate"`
	Turn      *AuxTurnInput `json:"turn"`
}

// auxLinkOut 是会话关联结论的稳定输出形状。时间为 UTC 的 RFC3339，零值为空串。
type auxLinkOut struct {
	Address  string   `json:"address"`
	CLI      string   `json:"cli"`
	Session  string   `json:"session"`
	Known    bool     `json:"known"`
	Basis    string   `json:"basis"`
	Stale    bool     `json:"stale"`
	Reasons  []string `json:"reasons"`
	Observed string   `json:"observed_at"`
}

// auxTurnOut 是辅助状态解析结论的稳定输出形状，含映射到 AgentState 后的取值。
type auxTurnOut struct {
	Address     string   `json:"address"`
	CLI         string   `json:"cli"`
	Status      string   `json:"status"`
	Kind        string   `json:"kind"`
	ToolPending bool     `json:"tool_pending"`
	Asked       bool     `json:"asked"`
	Basis       string   `json:"basis"`
	WrittenAt   string   `json:"written_at"`
	Stale       bool     `json:"stale"`
	Reasons     []string `json:"reasons"`
	Observed    string   `json:"observed_at"`
	AgentSource string   `json:"agent_source"`
	AgentStatus string   `json:"agent_status"`
	AgentStale  bool     `json:"agent_stale"`
}

func auxTimeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func auxLinkDTO(l AuxSessionLink) auxLinkOut {
	return auxLinkOut{
		Address: string(l.Address), CLI: string(l.CLI), Session: l.SessionID,
		Known: l.Known, Basis: string(l.Basis), Stale: l.Stale,
		Reasons: l.Reasons, Observed: auxTimeText(l.ObservedAt),
	}
}

func auxTurnDTO(r AuxTurnReading) auxTurnOut {
	st := r.AgentState()
	return auxTurnOut{
		Address: string(r.Address), CLI: string(r.CLI),
		Status: string(r.Status), Kind: r.Kind,
		ToolPending: r.ToolPending, Asked: r.Asked,
		Basis: r.Basis, WrittenAt: auxTimeText(r.WrittenAt), Stale: r.Stale,
		Reasons: r.Reasons, Observed: auxTimeText(r.ObservedAt),
		AgentSource: st.Source, AgentStatus: string(st.Status), AgentStale: st.Stale,
	}
}

// auxRunCase 跑一个用例并返回它在 golden 里的那一行（不含换行）。
func auxRunCase(t *testing.T, c auxGoldenCase) string {
	t.Helper()
	out := struct {
		Name  string       `json:"name"`
		Links []auxLinkOut `json:"links"`
		Turn  *auxTurnOut  `json:"turn"`
	}{Name: c.Name}
	switch {
	case c.Associate != nil && c.Turn != nil:
		t.Fatalf("case %s 同时给了 associate 与 turn", c.Name)
	case c.Associate != nil:
		for _, l := range AssociateSessions(*c.Associate) {
			out.Links = append(out.Links, auxLinkDTO(l))
		}
	case c.Turn != nil:
		r := ReadAuxTurn(*c.Turn)
		dto := auxTurnDTO(r)
		out.Turn = &dto
	default:
		t.Fatalf("case %s 既没有 associate 也没有 turn", c.Name)
	}
	line, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("case %s: %v", c.Name, err)
	}
	return string(line)
}

// TestAuxGolden 逐案比对辅助会话关联与辅助状态解析的结论。
func TestAuxGolden(t *testing.T) {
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
	if len(doc.Cases) == 0 {
		t.Fatal("用例文件里没有用例")
	}
	got := make([]string, 0, len(doc.Cases))
	seen := map[string]bool{}
	for _, c := range doc.Cases {
		if c.Name == "" {
			t.Fatal("有用例没有名字")
		}
		if seen[c.Name] {
			t.Fatalf("用例名重复: %s", c.Name)
		}
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			got = append(got, auxRunCase(t, c))
		})
	}
	if t.Failed() {
		return
	}
	output := strings.Join(got, "\n") + "\n"
	if os.Getenv("LUWU_AUX_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(auxGoldenPath), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.WriteFile(auxGoldenPath, []byte(output), 0o644); err != nil {
			t.Fatalf("写期望失败: %v", err)
		}
		return
	}
	want, err := os.ReadFile(auxGoldenPath)
	if err != nil {
		t.Fatalf("读期望失败（首次可用 LUWU_AUX_GOLDEN_UPDATE=1 生成）: %v", err)
	}
	if output != string(want) {
		gotLines := strings.Split(strings.TrimRight(output, "\n"), "\n")
		wantLines := strings.Split(strings.TrimRight(string(want), "\n"), "\n")
		for i := range max(len(gotLines), len(wantLines)) {
			var g, w string
			if i < len(gotLines) {
				g = gotLines[i]
			}
			if i < len(wantLines) {
				w = wantLines[i]
			}
			if g != w {
				t.Fatalf("第 %d 行不一致\n实际: %s\n期望: %s", i+1, g, w)
			}
		}
		t.Fatal("golden 不一致")
	}
}
