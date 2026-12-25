package runtime

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"
)

// 本文件实现“辅助会话关联”：从调用方按授权范围注入的有界样本里，把三种已支持 CLI
// （Claude Code、Codex、Pi 及其分支 omp）的会话文件与运行时终端记录对上。
//
// 边界（与 docs/acceptance/38.md 的验收记录一一对应）：
//
//   - 只吃样本：本包不读文件、不起进程、不看环境变量、不发网络请求；
//     样本之外没有任何输入，因此不可能扫描或读取本机用户资料。
//   - 只回结论：返回的是会话标识与固定词汇的判定依据，不回传任何样本正文。
//   - 模糊即未知：候选不唯一、根目录没有完整查看、样本被截断、实例未核实、
//     时钟差未知、启动时间未知，一律返回未知而不是猜一个。
//   - 只作展示：会话关联不构成进程事实，不参与派发、写权与验收（见 AuxDecisionWeight）。
//
// 参考而**未复制** yetone/alma 的 electron/herdr/{core-machine,claude-session,
// codex-session,pi-session}.ts 与对应 golden 样本的观测规则
// （提交 e5e84ba580b0196df01ff47992bf2cacbb267dd1）。这里按 LuWu 的
// “有界注入样本 + 未知优先”重新实现，没有搬运它的代码或结构。

// AuxCLI 是辅助观测能识别的编码程序。
type AuxCLI string

const (
	// AuxClaude 是 Claude Code。
	AuxClaude AuxCLI = "claude"
	// AuxCodex 是 Codex。
	AuxCodex AuxCLI = "codex"
	// AuxPi 是 Pi。
	AuxPi AuxCLI = "pi"
	// AuxOmp 是 pi 的分支 oh-my-pi：会话文件同名规则，会话目录另有一套命名。
	AuxOmp AuxCLI = "omp"
)

// PiKind 报告它属于 pi 会话家族（pi 或 omp）。两者会话文件格式相同，根目录不同。
func (c AuxCLI) PiKind() bool { return c == AuxPi || c == AuxOmp }

// AuxBasis 是辅助会话关联所依据的观测类别。它是可枚举的“线索类别”，不是可信证明：
// 可信证明仍只来自发送回执、节点进程级事实与受控人工核查（见 evidence.go）。
type AuxBasis string

const (
	// AuxBasisNone 表示没有关联结论。
	AuxBasisNone AuxBasis = "none"
	// AuxBasisPIDSession 表示终端里该程序的 pid 与某个会话文件的 pid 一致。
	AuxBasisPIDSession AuxBasis = "process_pid"
	// AuxBasisOpenFile 表示该进程正打开着那条 rollout。
	AuxBasisOpenFile AuxBasis = "open_rollout"
	// AuxBasisArgvPinned 表示命令行显式指名了会话（--session、--session-id、resume <id>）。
	AuxBasisArgvPinned AuxBasis = "argv_pinned"
	// AuxBasisFolder 表示同目录里唯一一个能归给它的候选。
	AuxBasisFolder AuxBasis = "folder_unique"
	// AuxBasisPiBegun 表示它是唯一一份在这个进程起来之后开局的 pi/omp 会话：
	// 文件名自带开局时刻，所以这是目录线索里最硬的一条。
	AuxBasisPiBegun AuxBasis = "pi_begun_session"
	// AuxBasisAlone 表示它是该目录唯一实例，取最近写入的那个。
	AuxBasisAlone AuxBasis = "alone_last_written"
)

// AuxDecisionWeight 是辅助观测在派发、写权与验收判断中的权重，恒为 0。
//
// 这是契约而不是配置：会话关联与辅助状态只是展示层的线索。要让它影响任何一次派发、
// 输入授权或验收结论，都必须是一次显式的产品决定，不能由一次观测顺手带来。
const AuxDecisionWeight = 0

// AuxMaxSampleEntries 是一次辅助样本允许的条目总数上限。
// 采集方必须自律；超过上限的样本按“被截断”处理，唯一性结论一律退回未知。
const AuxMaxSampleEntries = 256

// AuxMaxSnippetBytes 是单个会话文件片段允许的最大字节数：Claude 的 AuxClaudeSession.Text
// 与 Codex 的 AuxRollout.Head 都算在内。
//
// 它和第二遍规模检查一样，是给“调用方自律”上的第二道闩：超过上限的片段一律不解析，
// 结论退回未知 —— 一份没有上限的字符串不该被解析成结论。
const AuxMaxSnippetBytes = 64 * 1024

// AuxMaxProcFiles 是一个进程样本里打开文件清单与命令行各自的条目上限。
// 越界的进程样本不参与关联（它已经不是一次有界采样）。
const AuxMaxProcFiles = 64

// auxProcOverLimit 报告一个进程样本的打开文件或命令行条目是否越界。
func auxProcOverLimit(p AuxProcSample) bool {
	return len(p.OpenFiles) > AuxMaxProcFiles || len(p.Argv) > AuxMaxProcFiles
}

// 会话关联用的时间窗（节点时钟，毫秒）。它们是行为参数，不是可信证明。
const (
	// auxStartSlackMs 是会话文件名字里的开始时刻与进程启动时间之间允许的抖动：
	// 文件名的时刻比进程被看见的时刻略早。
	auxStartSlackMs = int64(2_000)
	// auxBootMs 是“这个会话由该进程开局”的窗口上界。
	auxBootMs = int64(30_000)
	// auxLeadMs 是首次看到程序之前，会话可能已经开始的时间。
	auxLeadMs = int64(60_000)
	// auxProcSlackMs 是进程启动时间的粒度抖动（ps 丢掉小数秒、时钟粒度）。
	auxProcSlackMs = int64(1_000)
)

// AuxClock 是节点时钟与控制服务时钟的关系。
//
// 样本里的时间戳一律是节点时钟；而 SeenMs 是控制服务时钟。凡是跨这两个时钟的先后判断
// 都需要它：Known 为假时这类判断一律按未知处理，而不是假设两个时钟一致。
type AuxClock struct {
	// SkewMs 是节点时钟减控制服务时钟的毫秒差（节点快为正）。
	SkewMs int64
	// Known 为真才可以用 SkewMs 换算。
	Known bool
}

// toNode 把控制服务时钟的毫秒换算成节点时钟毫秒。未知时返回 false。
func (c AuxClock) toNode(ctrlMs int64) (int64, bool) {
	if !c.Known || ctrlMs <= 0 {
		return 0, false
	}
	return ctrlMs + c.SkewMs, true
}

// AuxBounds 是样本采集时的截断情况。截断本身不是错误，但它可能让“唯一候选”变成
// “其实还有一个没看到”，所以必须随样本一起传递。
type AuxBounds struct {
	Truncated bool
	// Reasons 是固定词汇的截断原因，用于审计与最小复现。
	Reasons []string
}

// AuxClaudeSession 是 Claude Code 的 `<config>/sessions/<pid>.json` 的一份有界样本。
//
// Claude 会原地重写这个文件：短版本可能盖在长版本上，留下长版本尾部的残余字节。
// 所以 Text 只在第一个完整对象处解析，解析失败不能当成“没有会话”。
type AuxClaudeSession struct {
	// ConfigDir 是该文件所在的配置目录（脱敏标识，只用于区分与比较）。
	ConfigDir string
	Pid       int
	MtimeMs   int64
	Size      int64
	// Text 是文件头部的有界片段；结论里不回传它的任何内容。
	Text string
	// Truncated 表示 Text 只是文件的一部分。
	Truncated bool
}

// AuxRollout 是 Codex 的 rollout 文件（`rollout-*.jsonl`）的一份有界样本。
// Codex 只用首行（session_meta）说明线程是谁的；首行没写完的 rollout 不能用来关联。
type AuxRollout struct {
	Path    string
	MtimeMs int64
	Size    int64
	// Head 是文件开头的有界片段。没有换行符说明首行还在写，此时不参与关联。
	Head string
	// Registered 表示 Codex 自己的线程登记表里有这条线程。
	// 只有 RegistryKnown 为真时它才有意义。
	Registered bool
}

// AuxPiFile 是 pi/omp 的一条会话文件清单条目。文件名自带“何时开局”与“会话 id”，
// 因此正文不进入辅助观测。
type AuxPiFile struct {
	Path    string
	MtimeMs int64
	Size    int64
}

// AuxProcSample 是节点进程表里与终端有关的一次有界采样。
//
// 它只用于把会话文件绑到进程上，绝不是 ProcessState：进程是否在运行、是否已结束，
// 仍由运行时观测与核对决定（见 facts.go 的 ProcessFromRecord 与 evidence.go 的核对规则）。
type AuxProcSample struct {
	Pid       int
	StartedMs int64 // 进程启动时间（节点时钟）；0 表示未知
	CLI       AuxCLI
	Cwd       string
	// Terminal 是进程环境自报的终端地址（HC_TERMINAL_ID 一类）；未知为空。
	Terminal TerminalAddress
	// OpenFiles 是该进程打开着的文件，用于识别 Codex 正在写的那条 rollout。
	OpenFiles []string
	// Argv 是该进程的命令行，只用于读取显式指定的会话。
	Argv []string
}

// AuxTarget 是一条待关联的终端，带着运行时观测到的记录与实例标识。
type AuxTarget struct {
	Record TerminalRecord
	// Incarnate 是与记录配对的实例标识。缺任一项就无法说这次观测仍对应当前实例。
	Incarnate Incarnation
	// CLI 是该终端里正在运行的编码程序。hc v0.1.23 的 Terminal 记录没有这个字段
	// （identity 只是 TERM_PROGRAM），所以由样本明确给出，未知时留空。
	CLI AuxCLI
	// ReportedSession 是已由钩子或运行时确认的会话。非空时辅助观测不覆盖它：
	// 补位可以，顶替程序自己的说法不行。
	ReportedSession string
	// SeenMs 是控制服务首次在该终端看到这个 CLI 的时间（控制服务时钟）；0 表示未知。
	SeenMs int64
}

// auxCwd 返回终端里程序的工作目录：优先记录里的前台目录，其次记录自身的 cwd。
func (t AuxTarget) auxCwd() string {
	if t.Record.Foreground != nil && t.Record.Foreground.Cwd != "" {
		return t.Record.Foreground.Cwd
	}
	return t.Record.Cwd
}

// AuxSessionLink 是一条辅助会话关联结论。
type AuxSessionLink struct {
	CLI     AuxCLI
	Address TerminalAddress
	// SessionID 是关联到的会话；Known 为假时它必须为空。
	SessionID string
	Known     bool
	Basis     AuxBasis
	// Stale 表示这次观测已经不构成当前依据（终端已换实例、已结束或实例未核实）。
	Stale bool
	// Reasons 是固定词汇的判定依据，用于审计与最小复现；按字典序去重。
	Reasons    []string
	ObservedAt time.Time
}

// AuxOnly 恒为真：辅助会话关联只作展示线索，不参与派发、写权与验收。
// 它存在是为了让调用点把这件事写出来。
func (AuxSessionLink) AuxOnly() bool { return true }

// AuxSample 是一次已授权注入的有界辅助样本。样本之外没有输入。
type AuxSample struct {
	// ObservedAt 是样本的采集时间（控制服务时钟）。
	ObservedAt time.Time
	// Clock 是节点时钟与控制服务时钟的关系。
	Clock AuxClock
	// Bounds 是采集时的截断情况。
	Bounds  AuxBounds
	Targets []AuxTarget
	Procs   []AuxProcSample
	// Claude 是 `<config>/sessions/<pid>.json` 的样本。
	Claude []AuxClaudeSession
	// Rollouts 是 Codex rollout 的样本。
	Rollouts []AuxRollout
	// RegistryKnown 表示 Codex 的线程登记表这次核对过。
	RegistryKnown bool
	// PiFiles 是 pi/omp 会话文件的清单。
	PiFiles []AuxPiFile
	// Roots 是本次采集**完整**枚举过的目录（已规范化），例如各 CLI 的配置目录或会话根。
	// 缺一个就算没看过：没看过的目录不能用来证明“没有别的候选”。
	Roots []string
	// PathAliases 是节点声明的等值目录对（例如临时目录的两种写法）。
	// 未声明的别名不会自动等价：路径对不上时结论是未知，不是猜。
	PathAliases [][2]string
	// Home 与其真实路径、Tmp 与其真实路径用于推导 pi/omp 的会话目录名。
	Home, RealHome, Tmp, RealTmp string
}

// auxEnv 是一次关联用的规范化环境与公共判断。
type auxEnv struct {
	aliases           [][2]string
	roots             []string
	home, realHome    string
	tmp, realTmp      string
	clock             AuxClock
	truncated         bool
	truncationReasons []string
}

// newAuxEnv 归拢规范化参数，并把样本规模是否越界算成截断。
func newAuxEnv(s AuxSample) auxEnv {
	e := auxEnv{
		aliases: slices.Clone(s.PathAliases),
		roots:   slices.Clone(s.Roots),
		home:    s.Home, realHome: s.RealHome,
		tmp: s.Tmp, realTmp: s.RealTmp,
		clock: s.Clock,
	}
	if e.realHome == "" {
		e.realHome = e.home
	}
	if e.realTmp == "" {
		e.realTmp = e.tmp
	}
	if s.Bounds.Truncated {
		e.truncated = true
		e.truncationReasons = append(e.truncationReasons, s.Bounds.Reasons...)
		if len(e.truncationReasons) == 0 {
			e.truncationReasons = append(e.truncationReasons, "sample_truncated")
		}
	}
	entries := len(s.Targets) + len(s.Procs) + len(s.Claude) + len(s.Rollouts) + len(s.PiFiles)
	if entries > AuxMaxSampleEntries {
		e.truncated = true
		e.truncationReasons = append(e.truncationReasons, "entry_bound_exceeded")
	}
	for _, p := range s.Procs {
		if auxProcOverLimit(p) {
			// 越界的进程样本被丢掉，样本因此不再是完整的一次采样。
			e.truncated = true
			e.truncationReasons = append(e.truncationReasons, "proc_list_over_limit")
			break
		}
	}
	return e
}

// canonPath 把目录写成可以比较的一种形式：去掉分隔符重复与末尾斜杠。
func canonPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsRune(p, 0) {
		return ""
	}
	return path.Clean(strings.ReplaceAll(p, "\\", "/"))
}

// canonFolder 在 canonPath 之上按样本声明的别名做前缀替换。
// 别名链很短，替换次数有上限，因此不会在这里打转。
func (e auxEnv) canonFolder(p string) string {
	p = canonPath(p)
	if p == "" {
		return ""
	}
	for i := 0; i < 4; i++ {
		changed := false
		for _, al := range e.aliases {
			from, to := canonPath(al[0]), canonPath(al[1])
			if from == "" || to == "" || from == to {
				continue
			}
			if p == from {
				p, changed = to, true
				continue
			}
			if strings.HasPrefix(p, from+"/") {
				p, changed = to+p[len(from):], true
			}
		}
		if !changed {
			break
		}
	}
	return p
}

// sameFolder 报告两个目录是否是同一个目录。任一边无法规范化即不同——宁可未知。
func (e auxEnv) sameFolder(a, b string) bool {
	ca, cb := e.canonFolder(a), e.canonFolder(b)
	return ca != "" && cb != "" && ca == cb
}

// underRoot 报告路径是否落在某个完整枚举过的目录下。
func (e auxEnv) underRoot(p string) bool {
	cp := e.canonFolder(p)
	if cp == "" {
		return false
	}
	for _, r := range e.roots {
		cr := e.canonFolder(r)
		if cr == "" {
			continue
		}
		if cp == cr || strings.HasPrefix(cp, cr+"/") {
			return true
		}
	}
	return false
}

// realOf 把目录换成节点声明的真实路径：pi/omp 的会话目录按真实路径命名。
func (e auxEnv) realOf(p string) string {
	cp := e.canonFolder(p)
	if cp == "" {
		return ""
	}
	for _, pair := range [][2]string{{e.home, e.realHome}, {e.tmp, e.realTmp}} {
		from, to := e.canonFolder(pair[0]), e.canonFolder(pair[1])
		if from == "" || to == "" || from == to {
			continue
		}
		if cp == from {
			cp = to
		} else if strings.HasPrefix(cp, from+"/") {
			cp = to + cp[len(from):]
		}
	}
	return cp
}

// auxFirstJSONObject 读出 text 里第一个完整的 JSON 对象。
//
// Claude 的会话文件被原地重写时，短版本会盖在长版本上，尾部留着上一条的残余，
// 直接解析会失败；那不代表没有会话，只代表这是撕裂的一次写入。
//
// 超过 AuxMaxSnippetBytes 的片段一律不解析：这条上限在这里再判一次，
// 因此任何调用点都不可能把一份没有上限的字符串喂进解析器。
func auxFirstJSONObject(text string) (map[string]any, bool) {
	if len(text) > AuxMaxSnippetBytes {
		return nil, false
	}
	if obj, ok := auxDecodeObject(text); ok {
		return obj, true
	}
	from := strings.IndexByte(text, '{')
	if from < 0 {
		return nil, false
	}
	depth, inString, escaped := 0, false, false
	for i := from; i < len(text); i++ {
		ch := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth <= 0 {
				return auxDecodeObject(text[from : i+1])
			}
		}
	}
	return nil, false
}

func auxDecodeObject(s string) (map[string]any, bool) {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

// auxWholeJSON 报告 text 是否就是一个完整的对象（没有被撕掉或截断）。
func auxWholeJSON(text string) bool {
	var v any
	return json.Unmarshal([]byte(text), &v) == nil
}

// auxSessionIDShape 报告一个会话标识是否是正常的标识形态（长度足够、只有标识字符）。
// 形态不对的取值不参与关联：它们多半是别人的字段或撕裂读到的碎片。
func auxSessionIDShape(id string) bool {
	if len(id) < 8 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func auxIsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if r != '-' {
				return false
			}
			continue
		}
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

// auxReasonSet 收集固定词汇的判定依据，返回排序去重后的结果。
type auxReasonSet struct{ out []string }

func (r *auxReasonSet) add(reasons ...string) {
	for _, v := range reasons {
		if v != "" {
			r.out = append(r.out, v)
		}
	}
}

func (r *auxReasonSet) list() []string {
	if len(r.out) == 0 {
		return nil
	}
	slices.Sort(r.out)
	return slices.Compact(r.out)
}

// auxWorld 是一次关联里的公共事实：解析过的会话文件与进程样本。
type auxWorld struct {
	sample AuxSample
	env    auxEnv
	procs  []AuxProcSample
	// dup 是同地址的目标数：同一地址出现两次本身就是冲突。
	dup map[TerminalAddress]int
	// notes 记下某个终端走过哪些没成的路径，最终落在它的结论里。
	notes map[TerminalAddress][]string

	claudeFacts   []auxClaudeFact
	claudeReasons []string
	claudeDone    bool

	codexFacts   []auxRolloutFact
	codexReasons []string
	codexDone    bool

	piFacts   []auxPiFact
	piReasons []string
	piDone    bool
}

func newAuxWorld(s AuxSample) *auxWorld {
	dup := make(map[TerminalAddress]int, len(s.Targets))
	for _, t := range s.Targets {
		if t.Record.Address != "" {
			dup[t.Record.Address]++
		}
	}
	return &auxWorld{
		sample: s, env: newAuxEnv(s), procs: s.Procs, dup: dup,
		notes: map[TerminalAddress][]string{},
	}
}

func (w *auxWorld) note(addr TerminalAddress, reasons ...string) {
	for _, r := range reasons {
		if r != "" {
			w.notes[addr] = append(w.notes[addr], r)
		}
	}
}

// procsOf 返回与某个终端有关、且属于该 CLI 的进程样本。越界的样本不参与。
func (w *auxWorld) procsOf(addr TerminalAddress, cli AuxCLI) []AuxProcSample {
	var out []AuxProcSample
	for _, p := range w.procs {
		if auxProcOverLimit(p) {
			continue
		}
		if p.Terminal != "" && p.Terminal == addr && p.CLI == cli {
			out = append(out, p)
		}
	}
	return out
}

// procByPID 返回该 pid 的进程样本。两个样本同 pid 说明采样自相矛盾，返回 false。
// 越界的样本不参与：它不是一次有界采样。
func (w *auxWorld) procByPID(pid int) (AuxProcSample, bool) {
	var found AuxProcSample
	n := 0
	for _, p := range w.procs {
		if auxProcOverLimit(p) {
			continue
		}
		if p.Pid == pid {
			found = p
			n++
		}
	}
	return found, n == 1
}

// AssociateSessions 把样本里的会话文件与终端记录对上，每个终端给一条结论。
//
// 结论按终端地址排序返回，与输入顺序无关。一个终端地址在输入里出现两次是冲突，
// 两条都按未知给出。
func AssociateSessions(s AuxSample) []AuxSessionLink {
	w := newAuxWorld(s)

	order := make([]int, len(s.Targets))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return strings.Compare(string(s.Targets[a].Record.Address), string(s.Targets[b].Record.Address))
	})

	// 第一趟：守卫与“确定”路径（pid、打开的 rollout、命令行指名）。
	// 确定结论先占住会话，目录猜测才不会把它重复分给别人。
	decided := make([]AuxSessionLink, len(s.Targets))
	settled := make([]bool, len(s.Targets))
	certain := map[TerminalAddress]bool{}
	claimed := map[string]bool{}
	for _, t := range s.Targets {
		if t.ReportedSession != "" {
			claimed[t.ReportedSession] = true
		}
	}
	for _, i := range order {
		t := s.Targets[i]
		if l, ok := w.guard(t); ok {
			decided[i], settled[i] = l, true
			continue
		}
		if l, ok := w.certain(t); ok {
			decided[i], settled[i] = l, true
			certain[t.Record.Address] = l.Known
			if l.SessionID != "" {
				claimed[l.SessionID] = true
			}
		}
	}

	// 第二趟：只有第一趟没给出结论的终端才做目录猜测。
	for _, i := range order {
		if settled[i] {
			continue
		}
		l := w.guess(s.Targets[i], claimed, certain)
		if l.SessionID != "" {
			claimed[l.SessionID] = true
		}
		decided[i] = l
	}

	links := make([]AuxSessionLink, 0, len(s.Targets))
	for _, i := range order {
		links = append(links, decided[i])
	}
	return links
}

// guard 处理与具体 CLI 无关的否定性判断。这些情况下一律不给出会话。
func (w *auxWorld) guard(t AuxTarget) (AuxSessionLink, bool) {
	addr := t.Record.Address
	switch {
	case addr == "":
		return w.unknown(t, "address_missing"), true
	case w.dup[addr] > 1:
		return w.unknown(t, "conflicting_target"), true
	case t.ReportedSession != "":
		// 程序或运行时的说法已经在了：辅助观测只补位，不顶替。
		return w.link(t, "", AuxBasisNone, "already_reported"), true
	case t.Record.State == TerminalFinished:
		// 终端进程已经结束，这条关联不是“当前”的依据。
		return w.stale(t, "terminal_finished"), true
	case !t.Incarnate.Complete():
		// 实例要素不齐，无法证明这次观测仍对应当前那个实例。
		return w.stale(t, "incarnation_incomplete"), true
	case t.CLI == "":
		return w.unknown(t, "cli_unknown"), true
	case t.CLI != AuxClaude && t.CLI != AuxCodex && !t.CLI.PiKind():
		return w.unknown(t, "cli_unsupported"), true
	}
	return AuxSessionLink{}, false
}

func (w *auxWorld) link(t AuxTarget, sessionID string, basis AuxBasis, reasons ...string) AuxSessionLink {
	rs := &auxReasonSet{}
	rs.add(reasons...)
	rs.add(w.notes[t.Record.Address]...)
	if sessionID == "" {
		basis = AuxBasisNone
		// 没有结论时把截断原因一并交出：它常常正是“为什么没有结论”。
		rs.add(w.env.truncationReasons...)
	}
	return AuxSessionLink{
		CLI: t.CLI, Address: t.Record.Address,
		SessionID: sessionID, Known: sessionID != "",
		Basis: basis, Reasons: rs.list(), ObservedAt: w.sample.ObservedAt,
	}
}

func (w *auxWorld) unknown(t AuxTarget, reasons ...string) AuxSessionLink {
	return w.link(t, "", AuxBasisNone, reasons...)
}

// stale 是一条“观测过期、不构成当前依据”的结论：会话标识一律不回填。
func (w *auxWorld) stale(t AuxTarget, reasons ...string) AuxSessionLink {
	l := w.unknown(t, reasons...)
	l.Stale = true
	return l
}

// blockedByTruncation 报告唯一性结论是否被样本截断挡住。
func (w *auxWorld) blockedByTruncation() ([]string, bool) {
	if !w.env.truncated {
		return nil, false
	}
	return w.env.truncationReasons, true
}

// ---- Claude Code ----

// auxClaudeFact 是一条可信的 live Claude 会话：会话文件、跑它的进程与目录。
type auxClaudeFact struct {
	pid       int
	sessionID string
	cwd       string
	dir       string
	mtime     int64
	torn      bool
}

// claudeFactList 缓存并返回可信的 live Claude 会话。
func (w *auxWorld) claudeFactList() ([]auxClaudeFact, []string) {
	if !w.claudeDone {
		w.claudeFacts, w.claudeReasons = w.collectClaudeFacts()
		w.claudeDone = true
	}
	return w.claudeFacts, w.claudeReasons
}

// collectClaudeFacts 把样本里的 `<config>/sessions/<pid>.json` 收成可信的 live 会话。
//
// 丢掉的情况（都记成固定词汇的原因）：
//   - 片段超过 AuxMaxSnippetBytes：不解析，回未知；
//   - 文件撕裂到读不出对象，或取到的标识/目录不合形态；
//   - 该 pid 没有对应的一份 claude 进程样本：文件是残留的，不是现在跑着的；
//   - 进程启动时间未知：无法排除 pid 重用（同一 pid 换了另一个进程）；
//   - 文件最后写入早于进程启动：这是上一个同 pid 进程留下的文件；
//   - 同一 pid 在不同配置目录里给出不同会话：样本自相矛盾，两个都不采信。
func (w *auxWorld) collectClaudeFacts() ([]auxClaudeFact, []string) {
	rs := &auxReasonSet{}
	byPid := map[int]map[string]bool{}
	var out []auxClaudeFact
	for _, f := range w.sample.Claude {
		if len(f.Text) > AuxMaxSnippetBytes {
			// 片段越界：不解析。解析器不靠调用方自律。
			rs.add("claude_session_text_over_limit")
			continue
		}
		obj, ok := auxFirstJSONObject(f.Text)
		if !ok {
			rs.add("claude_session_unparsable")
			continue
		}
		id, _ := obj["sessionId"].(string)
		cwd, _ := obj["cwd"].(string)
		if !auxSessionIDShape(id) || canonPath(cwd) == "" {
			rs.add("claude_session_unparsable")
			continue
		}
		if f.Pid <= 0 {
			rs.add("claude_session_pid_missing")
			continue
		}
		if len(w.env.roots) > 0 && f.ConfigDir != "" && !w.env.underRoot(f.ConfigDir) {
			// 这个配置目录这次没被完整枚举过，它给出的会话无法与别人的候选比较。
			rs.add("claude_config_dir_unlooked")
			continue
		}
		proc, ok := w.procByPID(f.Pid)
		if !ok || proc.CLI != AuxClaude {
			rs.add("claude_session_no_process")
			continue
		}
		if proc.StartedMs <= 0 {
			rs.add("claude_session_start_unknown")
			continue
		}
		if f.MtimeMs > 0 && f.MtimeMs < proc.StartedMs-auxStartSlackMs {
			rs.add("claude_session_pid_reused")
			continue
		}
		seen := byPid[f.Pid]
		if seen == nil {
			seen = map[string]bool{}
			byPid[f.Pid] = seen
		}
		seen[id] = true
		out = append(out, auxClaudeFact{
			pid: f.Pid, sessionID: id, cwd: w.env.canonFolder(cwd),
			dir: f.ConfigDir, mtime: f.MtimeMs,
			torn: f.Truncated || !auxWholeJSON(f.Text),
		})
	}
	var kept []auxClaudeFact
	for _, f := range out {
		if len(byPid[f.pid]) > 1 {
			rs.add("claude_session_conflict")
			continue
		}
		kept = append(kept, f)
	}
	return kept, rs.list()
}

// certainClaude 走高确定度路径：终端里那个 claude 进程的 pid 就是会话文件的文件名。
// 即便如此也要求进程启动时间已知，否则 pid 重用无法排除。
func (w *auxWorld) certainClaude(t AuxTarget) (AuxSessionLink, bool) {
	facts, _ := w.claudeFactList()
	var hits []auxClaudeFact
	rs := &auxReasonSet{}
	for _, p := range w.procsOf(t.Record.Address, AuxClaude) {
		if p.Pid <= 0 {
			continue
		}
		for _, f := range facts {
			if f.pid != p.Pid {
				continue
			}
			if p.StartedMs <= 0 {
				rs.add("pid_identity_unknown")
				continue
			}
			hits = append(hits, f)
		}
	}
	slices.SortFunc(hits, func(a, b auxClaudeFact) int { return strings.Compare(a.sessionID, b.sessionID) })
	hits = slices.CompactFunc(hits, func(a, b auxClaudeFact) bool { return a.sessionID == b.sessionID })
	switch len(hits) {
	case 0:
		// 没有 pid 对得上的会话：交给目录猜测，原因留在笔记里。
		w.note(t.Record.Address, append([]string{"claude_pid_no_session"}, rs.list()...)...)
		return AuxSessionLink{}, false
	case 1:
		reasons := append([]string{"pid_session_match"}, rs.list()...)
		if hits[0].torn {
			reasons = append(reasons, "claude_session_file_torn")
		}
		return w.link(t, hits[0].sessionID, AuxBasisPIDSession, reasons...), true
	default:
		// 一个终端里两份会话文件同 pid：无法判定是哪一份。
		return w.unknown(t, append([]string{"claude_pid_session_conflict"}, rs.list()...)...), true
	}
}

// guessClaude 走目录猜测：只在没有任何确定结论时使用，且必须唯一。
func (w *auxWorld) guessClaude(t AuxTarget, claimed map[string]bool, certain map[TerminalAddress]bool) AuxSessionLink {
	facts, factsReasons := w.claudeFactList()
	rs := &auxReasonSet{}
	rs.add(factsReasons...)
	targetCwd := t.auxCwd()
	if canonPath(targetCwd) == "" {
		return w.unknown(t, append([]string{"cwd_unknown"}, rs.list()...)...)
	}
	if _, blocked := w.blockedByTruncation(); blocked {
		// 截断时“唯一候选”不成立：没看到的那个可能正是候选。
		return w.unknown(t, append([]string{"folder_guess_blocked_by_truncation"}, rs.list()...)...)
	}
	if len(w.env.roots) == 0 {
		return w.unknown(t, append([]string{"roots_incomplete"}, rs.list()...)...)
	}

	var fits []auxClaudeFact
	for _, f := range facts {
		if claimed[f.sessionID] {
			continue
		}
		if !w.env.sameFolder(f.cwd, targetCwd) {
			continue
		}
		fits = append(fits, f)
	}
	// 同目录另一个还没有会话、也没有确定结论的终端也能认领同一份：谁都不给。
	if len(fits) > 0 {
		for _, other := range w.sample.Targets {
			if other.Record.Address == t.Record.Address || other.CLI != AuxClaude {
				continue
			}
			if _, ok := w.guard(other); ok {
				continue
			}
			if certain[other.Record.Address] {
				continue
			}
			if !w.env.sameFolder(other.auxCwd(), targetCwd) {
				continue
			}
			return w.unknown(t, append([]string{"claude_folder_shared"}, rs.list()...)...)
		}
	}
	slices.SortFunc(fits, func(a, b auxClaudeFact) int { return strings.Compare(a.sessionID, b.sessionID) })
	switch len(fits) {
	case 1:
		if fits[0].torn {
			rs.add("claude_session_file_torn")
		}
		return w.link(t, fits[0].sessionID, AuxBasisFolder, append([]string{"folder_unique_candidate"}, rs.list()...)...)
	case 0:
		return w.unknown(t, append([]string{"claude_folder_no_candidate"}, rs.list()...)...)
	default:
		return w.unknown(t, append([]string{"claude_folder_ambiguous"}, rs.list()...)...)
	}
}

// ---- Codex ----

// auxRolloutFact 是一条可信的 Codex rollout：线程 id、目录与开始时间。
type auxRolloutFact struct {
	id      string
	path    string
	cwd     string
	started int64
	mtime   int64
}

func (w *auxWorld) rolloutFactList() ([]auxRolloutFact, []string) {
	if !w.codexDone {
		w.codexFacts, w.codexReasons = w.collectCodexFacts()
		w.codexDone = true
	}
	return w.codexFacts, w.codexReasons
}

// auxRolloutMeta 解析 rollout 的首行（session_meta）。
// 超过 AuxMaxSnippetBytes 的片段不解析：上限在这里再判一次，不靠调用方自律。
func auxRolloutMeta(head string) (id, cwd string, started int64, side, exec, ok bool) {
	if len(head) > AuxMaxSnippetBytes {
		return "", "", 0, false, false, false
	}
	line, whole := auxFirstLine(head)
	if !whole {
		return "", "", 0, false, false, false
	}
	obj, good := auxDecodeObject(line)
	if !good {
		return "", "", 0, false, false, false
	}
	if t, _ := obj["type"].(string); t != "session_meta" {
		return "", "", 0, false, false, false
	}
	payload, good := obj["payload"].(map[string]any)
	if !good {
		return "", "", 0, false, false, false
	}
	id, _ = payload["id"].(string)
	cwd, _ = payload["cwd"].(string)
	ts, _ := payload["timestamp"].(string)
	started = auxParseRFC3339Ms(ts)
	if id == "" || canonPath(cwd) == "" || started <= 0 {
		return "", "", 0, false, false, false
	}
	originator, _ := payload["originator"].(string)
	exec = strings.HasPrefix(originator, "codex_exec")
	if s, isStr := payload["source"].(string); isStr && s == "exec" {
		exec = true
	}
	side = auxSideThread(payload["source"], payload["thread_source"])
	return id, cwd, started, side, exec, true
}

// auxSideThread 报告这条线程是不是 Codex 在聊天旁边自己跑的：
// 审批复核（guardian）、派生的子代理、记忆整理。它永远不是终端所在的那条线程。
func auxSideThread(source, threadSource any) bool {
	if obj, ok := source.(map[string]any); ok {
		if _, has := obj["subagent"]; has {
			return true
		}
		if _, has := obj["internal"]; has {
			return true
		}
	}
	if s, ok := threadSource.(string); ok {
		switch s {
		case "subagent", "guardian_review", "memory_consolidation":
			return true
		}
	}
	return false
}

// auxFirstLine 返回 head 的第一行。没有换行符说明首行还在写，此时不给半行。
func auxFirstLine(head string) (string, bool) {
	i := strings.IndexByte(head, '\n')
	if i < 0 {
		return "", false
	}
	return strings.TrimSuffix(head[:i], "\r"), true
}

// auxParseRFC3339Ms 把 RFC3339 时间解析成毫秒。解析不了返回 0。
func auxParseRFC3339Ms(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// isRolloutPath 报告一条路径是不是 Codex 的 rollout 文件。
func isRolloutPath(p string) bool {
	if !strings.HasSuffix(p, ".jsonl") || !strings.HasPrefix(path.Base(p), "rollout-") {
		return false
	}
	return strings.Contains(strings.ReplaceAll(p, "\\", "/"), "/sessions/")
}

// collectCodexFacts 收集样本里可信的 rollout。
//
// 丢掉的情况：片段超过 AuxMaxSnippetBytes（不解析）、首行还没写完、首行不是 session_meta、
// 路径不在完整枚举过的目录下、是旁路线程（子会话）或 `codex exec` 的线程。
func (w *auxWorld) collectCodexFacts() ([]auxRolloutFact, []string) {
	rs := &auxReasonSet{}
	var out []auxRolloutFact
	for _, r := range w.sample.Rollouts {
		if !isRolloutPath(r.Path) {
			rs.add("rollout_unparsable_path")
			continue
		}
		if len(r.Head) > AuxMaxSnippetBytes {
			// 首行片段越界：不解析。解析器不靠调用方自律。
			rs.add("rollout_head_over_limit")
			continue
		}
		if len(w.env.roots) > 0 && !w.env.underRoot(r.Path) {
			rs.add("rollout_unlocated")
			continue
		}
		id, cwd, started, side, isExec, ok := auxRolloutMeta(r.Head)
		if !ok {
			if _, whole := auxFirstLine(r.Head); !whole {
				rs.add("rollout_meta_torn")
			} else {
				rs.add("rollout_meta_unparsable")
			}
			continue
		}
		if side {
			rs.add("rollout_side_thread")
			continue
		}
		if isExec {
			rs.add("rollout_exec_thread")
			continue
		}
		mtime := r.MtimeMs
		out = append(out, auxRolloutFact{
			id: id, path: r.Path, cwd: w.env.canonFolder(cwd),
			started: started, mtime: mtime,
		})
	}
	return out, rs.list()
}

// certainCodex 走“这个进程已经知道自己是谁”的路径：它打开着的 rollout，
// 或者命令行里写死的 `resume <id>`。
func (w *auxWorld) certainCodex(t AuxTarget) (AuxSessionLink, bool) {
	procs := w.procsOf(t.Record.Address, AuxCodex)
	if len(procs) == 0 {
		return AuxSessionLink{}, false
	}
	rs := &auxReasonSet{}
	facts, _ := w.rolloutFactList()
	// 打开的 rollout：取文件名最大的一条（名字以开始时刻开头）。
	var opened string
	for _, p := range procs {
		for _, f := range p.OpenFiles {
			if !isRolloutPath(f) {
				continue
			}
			if len(w.env.roots) > 0 && !w.env.underRoot(f) {
				rs.add("rollout_unlocated")
				continue
			}
			if opened == "" || path.Base(f) > path.Base(opened) {
				opened = f
			}
		}
	}
	if opened != "" {
		for _, f := range facts {
			if w.env.canonFolder(f.path) != w.env.canonFolder(opened) {
				continue
			}
			return w.link(t, f.id, AuxBasisOpenFile, append([]string{"open_rollout_match"}, rs.list()...)...), true
		}
		// 打开着的 rollout 没能解析：那是这个进程自己的文件，但名字没读出来。
		rs.add("open_rollout_unknown")
	}
	// 命令行写死的 resume：会话文件可能还没落盘，但那也是这个进程的线程。
	for _, p := range procs {
		if id, ok := auxCodexArgvResume(p.Argv); ok {
			return w.link(t, id, AuxBasisArgvPinned, append([]string{"argv_resume"}, rs.list()...)...), true
		}
	}
	w.note(t.Record.Address, rs.list()...)
	return AuxSessionLink{}, false
}

// auxCodexArgvResume 从命令行里读出 `resume <uuid>` 指定的线程。
// 只写 `resume`（选择器或 --last）不给标识：那种情况线程早于进程，要靠 rollout 才说得清。
func auxCodexArgvResume(argv []string) (string, bool) {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] != "resume" {
			continue
		}
		if auxIsUUID(argv[i+1]) {
			return argv[i+1], true
		}
	}
	return "", false
}

// guessCodex 走目录与时间窗的猜测：同目录里唯一一条可能是它开的线程。
func (w *auxWorld) guessCodex(t AuxTarget, claimed map[string]bool, certain map[TerminalAddress]bool) AuxSessionLink {
	facts, factsReasons := w.rolloutFactList()
	rs := &auxReasonSet{}
	rs.add(factsReasons...)
	targetCwd := t.auxCwd()
	if canonPath(targetCwd) == "" {
		return w.unknown(t, append([]string{"cwd_unknown"}, rs.list()...)...)
	}
	if _, blocked := w.blockedByTruncation(); blocked {
		return w.unknown(t, append([]string{"folder_guess_blocked_by_truncation"}, rs.list()...)...)
	}
	if len(w.env.roots) == 0 {
		return w.unknown(t, append([]string{"roots_incomplete"}, rs.list()...)...)
	}
	since, ok := w.codexSince(t)
	if !ok {
		// 不知道这个终端的 codex 什么时候起来，就无法把“它开的线程”与旧线程分开。
		return w.unknown(t, append([]string{"start_unknown"}, rs.list()...)...)
	}
	var fits []auxRolloutFact
	for _, f := range facts {
		if claimed[f.id] {
			continue
		}
		if w.env.canonFolder(f.cwd) != w.env.canonFolder(targetCwd) {
			continue
		}
		if f.started < since-auxLeadMs {
			continue
		}
		if w.registryExcludes(f, since) {
			rs.add("rollout_not_registered")
			continue
		}
		if w.hasCodexRival(t, f, certain) {
			rs.add("codex_thread_shared")
			continue
		}
		fits = append(fits, f)
	}
	slices.SortFunc(fits, func(a, b auxRolloutFact) int { return strings.Compare(a.id, b.id) })
	switch len(fits) {
	case 1:
		return w.link(t, fits[0].id, AuxBasisFolder, append([]string{"folder_unique_candidate"}, rs.list()...)...)
	case 0:
		return w.unknown(t, append([]string{"codex_folder_no_candidate"}, rs.list()...)...)
	default:
		return w.unknown(t, append([]string{"codex_folder_ambiguous"}, rs.list()...)...)
	}
}

// registryExcludes 报告这条 rollout 是否被 Codex 自己的线程登记表否掉：
// 登记表核对过、里面没有它，而且它早于这个终端的 codex 启动——那是留下来的旧文件。
func (w *auxWorld) registryExcludes(f auxRolloutFact, since int64) bool {
	if !w.sample.RegistryKnown {
		return false
	}
	if f.started >= since-auxProcSlackMs {
		return false
	}
	for _, r := range w.sample.Rollouts {
		if w.env.canonFolder(r.Path) == w.env.canonFolder(f.path) {
			return !r.Registered
		}
	}
	return false
}

// codexSince 返回该终端的 codex 何时起来（节点时钟）：优先进程启动时间，
// 其次控制服务首次看到它的时间（需要时钟差已知换算）。
func (w *auxWorld) codexSince(t AuxTarget) (int64, bool) {
	for _, p := range w.procsOf(t.Record.Address, AuxCodex) {
		if p.StartedMs > 0 {
			return p.StartedMs, true
		}
	}
	return w.env.clock.toNode(t.SeenMs)
}

// hasCodexRival 报告同目录里是否还有另一个 codex 终端可能开了这条线程。
// 只要有对手，这条线程就不算“只属于它”。
func (w *auxWorld) hasCodexRival(t AuxTarget, f auxRolloutFact, certain map[TerminalAddress]bool) bool {
	for _, other := range w.sample.Targets {
		if other.Record.Address == t.Record.Address || other.CLI != AuxCodex {
			continue
		}
		if _, ok := w.guard(other); ok {
			continue
		}
		if certain[other.Record.Address] {
			// 那个终端已经有确定结论，不再争。
			continue
		}
		if !w.env.sameFolder(other.auxCwd(), t.auxCwd()) {
			continue
		}
		since, ok := w.codexSince(other)
		if !ok {
			// 对手什么时候起来都不知道，就不能排除它。
			return true
		}
		if f.started >= since-auxProcSlackMs {
			return true
		}
	}
	return false
}

// ---- Pi / omp ----

// auxPiFact 是一条 pi/omp 会话文件：标识与开始时间都来自文件名。
type auxPiFact struct {
	id    string
	path  string
	dir   string
	cli   AuxCLI
	at    int64
	mtime int64
}

// piSessionFileName 从一个 pi/omp 会话文件名里读出会话标识与开始时间。
// 文件名不是 pi 的命名格式时返回 false：那种文件不属于辅助观测。
func piSessionFileName(name string) (id string, at int64, ok bool) {
	if !strings.HasSuffix(name, ".jsonl") {
		return "", 0, false
	}
	body := strings.TrimSuffix(name, ".jsonl")
	us := strings.LastIndexByte(body, '_')
	if us <= 0 || us == len(body)-1 {
		return "", 0, false
	}
	stamp, sessID := body[:us], body[us+1:]
	if !auxSessionIDShape(sessID) {
		return "", 0, false
	}
	at, ok = auxPiStampMs(stamp)
	if !ok {
		return "", 0, false
	}
	return sessID, at, true
}

// auxPiStampMs 读出 pi/omp 会话文件名里的时刻：`2023-11-14T22-13-29-000Z`。
// 逐段数字解析，不用时间库的格式串——那里的分隔符是字面的，而这里全是连字符。
func auxPiStampMs(stamp string) (int64, bool) {
	if len(stamp) != 24 || stamp[10] != 'T' || stamp[23] != 'Z' {
		return 0, false
	}
	for _, i := range []int{4, 7, 13, 16, 19} {
		if stamp[i] != '-' {
			return 0, false
		}
	}
	seg := func(from, to int) (int, bool) {
		n := 0
		for i := from; i < to; i++ {
			c := stamp[i]
			if c < '0' || c > '9' {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, true
	}
	year, ok := seg(0, 4)
	month, ok2 := seg(5, 7)
	day, ok3 := seg(8, 10)
	hour, ok4 := seg(11, 13)
	minute, ok5 := seg(14, 16)
	second, ok6 := seg(17, 19)
	millis, ok7 := seg(20, 23)
	if !(ok && ok2 && ok3 && ok4 && ok5 && ok6 && ok7) {
		return 0, false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, millis*int(time.Millisecond), time.UTC)
	// 越界的取值会被 time.Date 归一化成别的时间：那不是 pi 的命名。
	if t.Year() != year || int(t.Month()) != month || t.Day() != day ||
		t.Hour() != hour || t.Minute() != minute || t.Second() != second {
		return 0, false
	}
	return t.UnixMilli(), true
}

// auxPiSplit 把一条 pi/omp 会话文件路径拆成会话根、目录名与文件名，
// 并说明它属于 pi 还是 omp。
//
// 深一层的文件（`<根>/<目录>/<子目录>/<文件>`）是它派生的子代理会话，不是终端自己的会话：
// 这里直接要求正好两层，并把“深了一层”与“根本不是会话文件”分开报。
func auxPiSplit(p string) (root, dir, name string, cli AuxCLI, nested, ok bool) {
	clean := strings.ReplaceAll(p, "\\", "/")
	for _, marker := range []struct {
		text string
		cli  AuxCLI
	}{{"/.pi/agent/sessions/", AuxPi}, {"/.omp/agent/sessions/", AuxOmp}} {
		at := strings.LastIndex(clean, marker.text)
		if at < 0 {
			continue
		}
		root = clean[:at+len(marker.text)-1]
		parts := strings.Split(clean[at+len(marker.text):], "/")
		if len(parts) != 2 {
			return "", "", "", "", len(parts) > 2, false
		}
		return root, parts[0], parts[1], marker.cli, false, true
	}
	return "", "", "", "", false, false
}

// piSessionDirNames 返回这个终端的工作目录对应的 pi/omp 会话目录名候选。
//
// pi 把目录名写成 `--a-b--`；omp 另有一套：临时目录下是 `-tmp-a-b`（先看临时目录，
// 它可能就在主目录里面），主目录下是 `-a-b`（主目录自己就是 `-`），其他是 `--a-b--`。
// 目录名可能按原路径写，也可能按真实路径写（主目录是软链时就不同），因此两者都算。
func (w *auxWorld) piSessionDirNames(cwd string, cli AuxCLI) []string {
	var out []string
	for _, p := range []string{w.env.canonFolder(cwd), w.env.realOf(cwd)} {
		if p == "" {
			continue
		}
		if n := w.piSessionDirName(p, cli); n != "" {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (w *auxWorld) piSessionDirName(cwd string, cli AuxCLI) string {
	if cwd == "" {
		return ""
	}
	if cli == AuxPi {
		return "--" + auxFlattenPath(cwd) + "--"
	}
	under := func(root, p string) (string, bool) {
		if root == "" || p == "" {
			return "", false
		}
		if p == root {
			return "", true
		}
		if strings.HasPrefix(p, root+"/") {
			return p[len(root)+1:], true
		}
		return "", false
	}
	if rel, ok := under(w.env.realTmp, cwd); ok {
		return auxNamedDir("-tmp", auxFlattenPath(rel))
	}
	if rel, ok := under(w.env.realHome, cwd); ok {
		return auxNamedDir("-", auxFlattenPath(rel))
	}
	return "--" + auxFlattenPath(strings.TrimPrefix(cwd, "/")) + "--"
}

// auxFlattenPath 把路径里的分隔符与冒号压成连字符，并去掉开头的分隔符。
func auxFlattenPath(p string) string {
	p = strings.TrimLeft(p, "/")
	return strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(p)
}

// auxNamedDir 按 omp 的写法拼目录名：前缀以连字符结尾时直接接上，空相对路径就是前缀本身。
func auxNamedDir(prefix, rel string) string {
	if rel == "" {
		return prefix
	}
	if strings.HasSuffix(prefix, "-") {
		return prefix + rel
	}
	return prefix + "-" + rel
}

func (w *auxWorld) piFactList() ([]auxPiFact, []string) {
	if !w.piDone {
		w.piFacts, w.piReasons = w.collectPiFacts()
		w.piDone = true
	}
	return w.piFacts, w.piReasons
}

// collectPiFacts 收集样本里属于 pi 家族的会话文件。
//
// 丢掉的情况：路径不在 pi/omp 的会话根里、文件名不是 pi 的命名格式、
// 根目录这次没被完整枚举过、深一层（子代理会话）。
func (w *auxWorld) collectPiFacts() ([]auxPiFact, []string) {
	rs := &auxReasonSet{}
	var out []auxPiFact
	for _, f := range w.sample.PiFiles {
		root, dir, name, cli, nested, ok := auxPiSplit(f.Path)
		if nested {
			// 深一层的是它派生的子代理会话，不是这个终端自己的会话。
			rs.add("pi_subagent_file")
			continue
		}
		if !ok {
			rs.add("pi_file_unlocated")
			continue
		}
		id, at, ok := piSessionFileName(name)
		if !ok {
			rs.add("pi_file_unparsable")
			continue
		}
		if len(w.env.roots) > 0 && !w.env.underRoot(root) {
			rs.add("pi_root_unlooked")
			continue
		}
		out = append(out, auxPiFact{
			id: id, path: f.Path, dir: dir, cli: cli, at: at, mtime: f.MtimeMs,
		})
	}
	return out, rs.list()
}

// certainPi 走命令行显式指定会话的路径：`--session <file>`、`--session-id <id>`，
// omp 还有 `--resume` / `-r` / `--restore`。
func (w *auxWorld) certainPi(t AuxTarget) (AuxSessionLink, bool) {
	rs := &auxReasonSet{}
	for _, p := range w.procsOf(t.Record.Address, t.CLI) {
		if id, ok := auxPiArgvResume(t.CLI, p.Argv); ok {
			return w.link(t, id, AuxBasisArgvPinned, append([]string{"argv_session"}, rs.list()...)...), true
		}
		if auxPiResumes(p.Argv) {
			rs.add("pi_resume_without_id")
		}
	}
	w.note(t.Record.Address, rs.list()...)
	return AuxSessionLink{}, false
}

// auxPiArgvResume 从命令行里读出显式指定的 pi/omp 会话。
func auxPiArgvResume(cli AuxCLI, argv []string) (string, bool) {
	for i := 0; i < len(argv); i++ {
		flag, inline, hasInline := strings.Cut(argv[i], "=")
		switch flag {
		case "--session", "--session-id":
		case "--resume", "-r", "--restore":
			if cli != AuxOmp {
				continue
			}
		default:
			continue
		}
		value := inline
		if !hasInline {
			if i+1 >= len(argv) {
				continue
			}
			value = argv[i+1]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			continue
		}
		if id, _, ok := piSessionFileName(path.Base(value)); ok {
			return id, true
		}
		if auxIsUUID(value) {
			return value, true
		}
	}
	return "", false
}

// auxPiResumes 报告这个命令行是不是让 pi 去接着一段已有的会话。
// 这种终端没有“新开的那个文件”，目录里最近写入的那一份就是它。
func auxPiResumes(argv []string) bool {
	for _, a := range argv {
		flag, _, _ := strings.Cut(a, "=")
		switch flag {
		case "-c", "--continue", "-r", "--resume", "--restore", "--session", "--session-id", "--fork":
			return true
		}
	}
	return false
}

// guessPi 走目录与时间窗的猜测。
func (w *auxWorld) guessPi(t AuxTarget, claimed map[string]bool, _ map[TerminalAddress]bool) AuxSessionLink {
	facts, factsReasons := w.piFactList()
	rs := &auxReasonSet{}
	rs.add(factsReasons...)
	targetCwd := t.auxCwd()
	if canonPath(targetCwd) == "" {
		return w.unknown(t, append([]string{"cwd_unknown"}, rs.list()...)...)
	}
	if _, blocked := w.blockedByTruncation(); blocked {
		return w.unknown(t, append([]string{"folder_guess_blocked_by_truncation"}, rs.list()...)...)
	}
	if len(w.env.roots) == 0 {
		return w.unknown(t, append([]string{"roots_incomplete"}, rs.list()...)...)
	}
	dirs := w.piSessionDirNames(targetCwd, t.CLI)
	if len(dirs) == 0 {
		return w.unknown(t, append([]string{"pi_session_dir_unknown"}, rs.list()...)...)
	}
	since, startKnown := w.piSince(t)
	if !startKnown {
		return w.unknown(t, append([]string{"start_unknown"}, rs.list()...)...)
	}

	peers := w.piPeers(t)
	alone := len(peers) == 0
	resumes := false
	for _, p := range w.procsOf(t.Record.Address, t.CLI) {
		if auxPiResumes(p.Argv) {
			resumes = true
		}
	}

	// 先挑出“可能是它的”文件：目录与家族对得上、别的终端没有占住、也不是别人开的局。
	var free []auxPiFact
	for _, f := range facts {
		if f.cli != t.CLI || !slices.Contains(dirs, f.dir) {
			continue
		}
		if claimed[f.id] {
			continue
		}
		if !w.piOwned(t, f) {
			rs.add("pi_session_not_own")
			continue
		}
		free = append(free, f)
	}
	// 它起来之后才开局的那一份就是它开的：恰好一份时这是最强的线索。
	var begun []auxPiFact
	for _, f := range free {
		if f.at >= since {
			begun = append(begun, f)
		}
	}
	if len(begun) == 1 {
		return w.link(t, begun[0].id, AuxBasisPiBegun, append([]string{"unique_begun_session"}, rs.list()...)...)
	}
	if !alone {
		// 同目录还有别的 pi：没有唯一的新开局会话，就判不清它停在哪一份上。
		if len(begun) == 0 {
			return w.unknown(t, append([]string{"pi_session_no_candidate"}, rs.list()...)...)
		}
		return w.unknown(t, append([]string{"pi_session_ambiguous"}, rs.list()...)...)
	}
	// 目录里只有它：取它起来之后动过的最近一份（可能是 /resume 接着写的旧会话）。
	var fits []auxPiFact
	for _, f := range free {
		if resumes || f.at >= since || f.mtime >= since {
			fits = append(fits, f)
		}
	}
	if len(fits) == 0 {
		return w.unknown(t, append([]string{"pi_session_no_candidate"}, rs.list()...)...)
	}
	best := fits[0]
	for _, f := range fits[1:] {
		if f.mtime > best.mtime {
			best = f
		}
	}
	if len(fits) > 1 {
		rs.add("pi_session_latest_written")
	}
	return w.link(t, best.id, AuxBasisAlone, append([]string{"alone_last_written"}, rs.list()...)...)
}

// piPeers 返回同目录、同 pi 家族的其它终端。
func (w *auxWorld) piPeers(t AuxTarget) []AuxTarget {
	var out []AuxTarget
	for _, other := range w.sample.Targets {
		if other.Record.Address == t.Record.Address || other.CLI != t.CLI {
			continue
		}
		if _, ok := w.guard(other); ok {
			continue
		}
		if !w.env.sameFolder(other.auxCwd(), t.auxCwd()) {
			continue
		}
		out = append(out, other)
	}
	return out
}

// piSince 返回该终端的 pi 何时起来（节点时钟）：优先进程启动时间，
// 其次控制服务首次看到它的时间（需要时钟差已知换算）。
func (w *auxWorld) piSince(t AuxTarget) (int64, bool) {
	for _, p := range w.procsOf(t.Record.Address, t.CLI) {
		if p.StartedMs > 0 {
			return p.StartedMs - auxStartSlackMs, true
		}
	}
	seen, ok := w.env.clock.toNode(t.SeenMs)
	if !ok {
		return 0, false
	}
	return seen - auxLeadMs, true
}

// piOwned 报告一份会话文件能不能归给这个终端。
//
// 同目录有两个 pi 时：文件名的时刻落在某个实例的开局窗口里，那一份就是它开的，
// 别人不能认；没有落在任何窗口里时，只有当时没有别的实例在跑，才能说是自己的
// （可能是它的 /new）。判不清就是不能归。
func (w *auxWorld) piOwned(t AuxTarget, f auxPiFact) bool {
	if owner := w.piOwnerOf(t, f.at); owner != "" {
		return owner == t.Record.Address
	}
	for _, peer := range w.piPeers(t) {
		if w.piRunningAt(peer, f.at) {
			return false
		}
	}
	return true
}

// piOwnerOf 在同目录同家族（含 t 自己）的终端里，找出把这个会话开起来的那个：
// 它的 pi 启动时间落在文件名的开局窗口里，取启动最晚的一台；并列算判不清。
func (w *auxWorld) piOwnerOf(t AuxTarget, at int64) TerminalAddress {
	cands := append([]AuxTarget{t}, w.piPeers(t)...)
	var owner TerminalAddress
	var ownerStart int64
	tie := false
	for _, q := range cands {
		start, ok := w.piProcStart(q)
		if !ok {
			continue
		}
		if at < start-auxStartSlackMs || at > start+auxBootMs {
			continue
		}
		switch {
		case owner == "" || start > ownerStart:
			owner, ownerStart, tie = q.Record.Address, start, false
		case start == ownerStart:
			tie = true
		}
	}
	if tie {
		return ""
	}
	return owner
}

// piProcStart 返回该终端里 pi 进程的启动时间。
func (w *auxWorld) piProcStart(t AuxTarget) (int64, bool) {
	for _, p := range w.procsOf(t.Record.Address, t.CLI) {
		if p.StartedMs > 0 {
			return p.StartedMs, true
		}
	}
	return 0, false
}

// piRunningAt 报告某个终端的 pi 在那个时刻是否已经在跑。
// 启动时间未知时只能用“首次看到它”来兜底；两者都未知就当作它在跑——
// 无法排除的对手必须算对手。
func (w *auxWorld) piRunningAt(q AuxTarget, at int64) bool {
	if start, ok := w.piProcStart(q); ok {
		return at >= start-auxStartSlackMs
	}
	if seen, ok := w.env.clock.toNode(q.SeenMs); ok {
		return at >= seen-auxLeadMs
	}
	return true
}

// ---- 分派 ----

// certain 返回该终端的“确定”结论（pid、打开的 rollout、命令行指名）。
func (w *auxWorld) certain(t AuxTarget) (AuxSessionLink, bool) {
	switch {
	case t.CLI == AuxClaude:
		return w.certainClaude(t)
	case t.CLI == AuxCodex:
		return w.certainCodex(t)
	case t.CLI.PiKind():
		return w.certainPi(t)
	}
	return AuxSessionLink{}, false
}

// guess 在该终端没有任何确定结论时，按目录与时间窗给出唯一候选。
func (w *auxWorld) guess(t AuxTarget, claimed map[string]bool, certain map[TerminalAddress]bool) AuxSessionLink {
	switch {
	case t.CLI == AuxClaude:
		return w.guessClaude(t, claimed, certain)
	case t.CLI == AuxCodex:
		return w.guessCodex(t, claimed, certain)
	case t.CLI.PiKind():
		return w.guessPi(t, claimed, certain)
	}
	return w.unknown(t, "cli_unsupported")
}
