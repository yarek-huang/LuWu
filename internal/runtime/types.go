package runtime

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// NodeID 是控制服务内稳定的节点身份，不由连接地址或别名派生。
type NodeID string

// TerminalAddress 是运行时内的终端地址，例如 `t7` 或跨节点转发时的 `machine/t7`。
// 地址只在同一个运行时实例内有意义：core 重启后同一地址仍指向原终端记录，
// 但记录本身可能已经换成 keep 产生的新 shell。
type TerminalAddress string

// TerminalState 是终端的记录状态，独立于 Agent 自报状态。
type TerminalState string

const (
	// TerminalLive 表示终端记录仍在（程序可能运行，也可能在 keep 等待新 shell）。
	TerminalLive TerminalState = "live"
	// TerminalFinished 表示终端记录的进程已经以确定结果结束或被杀。
	TerminalFinished TerminalState = "finished"
)

// ScreenFidelity 说明屏幕内容是否完整。core 崩溃后可以是 inexact，
// 这只表示历史可能缺失，不表示进程已经更换。
type ScreenFidelity string

const (
	// ScreenExact 表示屏幕与历史完整。
	ScreenExact ScreenFidelity = "exact"
	// ScreenInexact 表示 core 崩溃后历史可能不全。
	ScreenInexact ScreenFidelity = "inexact"
)

// 终端结束或等待原因。取值来自固定发行版 terminal.run/terminal.get 的 reason 字段。
const (
	ReasonExited           = "exited"
	ReasonKilled           = "killed"
	ReasonServerStop       = "server_stop"
	ReasonHostShutdown     = "host_shutdown"
	ReasonHolderLost       = "holder_lost"
	ReasonStoppedByRestart = "stopped_by_restart"
	ReasonSignaled         = "signaled"
	ReasonSpawnPending     = "spawn_pending"
	ReasonSpawnFailed      = "spawn_failed"
	ReasonCancelled        = "cancelled"
	ReasonUnknown          = ""
)

// StatusReport 是程序通过 OSC 7501 自报的状态，按上报原样保存。
// 未上报时为 nil；hc 不从屏幕猜测状态。
type StatusReport struct {
	State    string // idle、working、done、blocked、error
	Kind     string // 仅 blocked：permission、question、auth
	Msg      string
	Title    string
	App      string
	Progress *int
}

// Foreground 是终端里当前的前台进程组组长及其目录。
type Foreground struct {
	Pid  int
	Name string
	Argv []string
	Cwd  string
}

// FirstMessage 只对模板启动提供，表示首条消息的投递结果。
// Started 与 Turn 可空：sent 为真不代表 Agent 已开始工作。
type FirstMessage struct {
	Sent    bool
	Started *bool
	Turn    *uint64
	Reason  string
}

// TerminalRecord 是终端记录的标准化视图，对应固定发行版的 Terminal 结构。
// 它混合了进程事实、Agent 自报状态与记录元数据，因此下游必须按四类事实分别解释。
type TerminalRecord struct {
	Address    TerminalAddress
	Name       string
	Labels     map[string]string
	Argv       []string
	Cwd        string
	State      TerminalState
	Reason     string
	ExitCode   *int
	Signal     *int
	CreatedMs  int64
	FinishedMs *int64
	Pid        *int
	Screen     ScreenFidelity
	Cols       int
	Rows       int
	Title      string
	Keep       bool
	Identity   string
	Parent     *TerminalAddress
	Template   string
	Status     *StatusReport
	StatusMs   *int64
	Reported   bool
	Turn       uint64
	Foreground *Foreground
	FirstMsg   *FirstMessage
	Records    map[string]StatusReport
}

// Clone 返回记录的独立副本，避免调用方改写运行时共享的快照。
func (r TerminalRecord) Clone() TerminalRecord {
	out := r
	out.Labels = maps.Clone(r.Labels)
	out.Argv = slices.Clone(r.Argv)
	out.Records = maps.Clone(r.Records)
	if r.Pid != nil {
		v := *r.Pid
		out.Pid = &v
	}
	if r.ExitCode != nil {
		v := *r.ExitCode
		out.ExitCode = &v
	}
	if r.Signal != nil {
		v := *r.Signal
		out.Signal = &v
	}
	if r.FinishedMs != nil {
		v := *r.FinishedMs
		out.FinishedMs = &v
	}
	if r.StatusMs != nil {
		v := *r.StatusMs
		out.StatusMs = &v
	}
	if r.Status != nil {
		s := *r.Status
		if r.Status.Progress != nil {
			p := *r.Status.Progress
			s.Progress = &p
		}
		out.Status = &s
	}
	if r.Foreground != nil {
		f := *r.Foreground
		f.Argv = slices.Clone(r.Foreground.Argv)
		out.Foreground = &f
	}
	if r.FirstMsg != nil {
		m := *r.FirstMsg
		if r.FirstMsg.Started != nil {
			v := *r.FirstMsg.Started
			m.Started = &v
		}
		if r.FirstMsg.Turn != nil {
			v := *r.FirstMsg.Turn
			m.Turn = &v
		}
		out.FirstMsg = &m
	}
	if r.Parent != nil {
		v := *r.Parent
		out.Parent = &v
	}
	return out
}

// LabelValue 返回关联标签的值。标签可由同一账户下的其他客户端改写，
// 因此只能作为检索线索，不能作为授权、费用或清理归属的信任根。
func (r TerminalRecord) LabelValue(key string) (string, bool) {
	v, ok := r.Labels[key]
	return v, ok
}

// HelloInfo 是一次握手核对得到的能力快照，按节点、连接和代际分别保存。
type HelloInfo struct {
	Generation uint32
	Version    string
	Methods    []string
	Features   []string
	// CoreID 是 hello 给出的 CoreInfo.id：永久随机 id，只在状态被清空时重置。
	// 它跨 core 重启保持不变，因此不能当作“本次 core 进程”的身份。
	// 进程级事实（core pid、uptime、holder 进程）只能从 server.status 取得。
	CoreID                  string
	CoreName                string
	Framed                  bool
	KeepsRunningAfterLogout *bool
	LogoutLingerUser        string
	// ObservedAt 是本快照的观测时间（控制服务时钟）。
	ObservedAt time.Time
}

// HasMethod 报告运行时是否声明了该方法。扩展方法不自动赋予新权限。
func (h HelloInfo) HasMethod(name string) bool {
	return slices.Contains(h.Methods, name)
}

// HasFeature 报告运行时是否声明了该 feature。缺失或未确认时按降级处理。
func (h HelloInfo) HasFeature(name string) bool {
	return slices.Contains(h.Features, name)
}

// sortedMethods 返回排序后的方法名，便于稳定比较与摘要。
func (h HelloInfo) sortedMethods() []string {
	out := slices.Clone(h.Methods)
	slices.Sort(out)
	return out
}

// SnapshotDigest 是方法表与 feature 的稳定摘要，用于在日志中标识一次握手核对，
// 不替代对原始 schema 的核对。
func (h HelloInfo) SnapshotDigest() string {
	return digestStrings(append(append([]string{}, h.sortedMethods()...), sortedFeatures(h)...))
}

func sortedFeatures(h HelloInfo) []string {
	out := slices.Clone(h.Features)
	slices.Sort(out)
	return out
}

func digestStrings(items []string) string {
	joined := strings.Join(items, "\n")
	return sha256Hex([]byte(joined))
}
