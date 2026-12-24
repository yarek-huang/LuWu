package hc0123

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// decodeErr 构造一个标准化解码错误。上游返回了与固定协议不符的数据时使用，
// 调用方不得把它当作成功或“没有记录”。
func decodeErr(format string, args ...any) *runtime.Error {
	return &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: fmt.Sprintf(format, args...)}
}

// helloResult 对应固定发行版 HelloResult。
type helloResult struct {
	Generation              uint32        `json:"generation"`
	Version                 string        `json:"version"`
	Core                    coreInfo      `json:"core"`
	Framed                  bool          `json:"framed"`
	Methods                 []string      `json:"methods"`
	Features                []string      `json:"features"`
	KeepsRunningAfterLogout *bool         `json:"keeps_running_after_logout"`
	LogoutLingerUser        *string       `json:"logout_linger_user"`
	LoginSession            *loginSession `json:"login_session"`
}

type coreInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type loginSession struct {
	ID   int   `json:"id"`
	User int   `json:"user"`
	Gui  *bool `json:"gui"`
}

// toHelloInfo 把握手结果转成标准化快照。
func (h helloResult) toHelloInfo(observedAt time.Time) runtime.HelloInfo {
	info := runtime.HelloInfo{
		Generation:              h.Generation,
		Version:                 h.Version,
		Methods:                 append([]string(nil), h.Methods...),
		Features:                append([]string(nil), h.Features...),
		CoreID:                  h.Core.ID,
		CoreName:                h.Core.Name,
		Framed:                  h.Framed,
		KeepsRunningAfterLogout: h.KeepsRunningAfterLogout,
		ObservedAt:              observedAt,
	}
	if h.LogoutLingerUser != nil {
		info.LogoutLingerUser = *h.LogoutLingerUser
	}
	return info
}

// terminalJSON 对应固定发行版 Terminal。字段按 by-name 解码，
// 未出现的字段保留零值；required 字段缺失时按解码错误处理。
type terminalJSON struct {
	Address       string                `json:"address"`
	Name          *string               `json:"name"`
	Labels        map[string]string     `json:"labels"`
	Argv          []string              `json:"argv"`
	Cwd           string                `json:"cwd"`
	State         string                `json:"state"`
	Reason        *string               `json:"reason"`
	ExitCode      *int                  `json:"exit_code"`
	Signal        *int                  `json:"signal"`
	CreatedMs     int64                 `json:"created_ms"`
	FinishedMs    *int64                `json:"finished_ms"`
	Pid           *int                  `json:"pid"`
	Screen        string                `json:"screen"`
	Cols          int                   `json:"cols"`
	Rows          int                   `json:"rows"`
	Title         string                `json:"title"`
	Keep          bool                  `json:"keep"`
	Identity      string                `json:"identity"`
	Parent        *string               `json:"parent"`
	Template      *string               `json:"template"`
	Status        *statusJSON           `json:"status"`
	StatusMs      *int64                `json:"status_ms"`
	Reported      bool                  `json:"reported"`
	Turn          uint64                `json:"turn"`
	Foreground    *foregroundJSON       `json:"foreground"`
	FirstMessage  *firstMessageJSON     `json:"first_message"`
	Records       map[string]statusJSON `json:"records"`
	DieWithParent bool                  `json:"die_with_parent"`
	Notify        bool                  `json:"notify"`
	Rm            bool                  `json:"rm"`
}

type statusJSON struct {
	State    string  `json:"state"`
	Kind     *string `json:"kind"`
	Msg      string  `json:"msg"`
	Title    string  `json:"title"`
	App      string  `json:"app"`
	Progress *int    `json:"progress"`
}

type foregroundJSON struct {
	Pid  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
}

type firstMessageJSON struct {
	Sent    bool    `json:"sent"`
	Started *bool   `json:"started"`
	Turn    *uint64 `json:"turn"`
	Reason  *string `json:"reason"`
}

// toRecord 把上游记录转成标准化记录。它不推断状态：只有上游 reported 为真
// 且带 status 时才产生自报状态，否则保持未上报。
func (t terminalJSON) toRecord() (runtime.TerminalRecord, error) {
	if t.Address == "" {
		return runtime.TerminalRecord{}, decodeErr("terminal record without address")
	}
	rec := runtime.TerminalRecord{
		Address:   runtime.TerminalAddress(t.Address),
		Labels:    t.Labels,
		Argv:      t.Argv,
		Cwd:       t.Cwd,
		State:     runtime.TerminalState(t.State),
		CreatedMs: t.CreatedMs,
		Cols:      t.Cols,
		Rows:      t.Rows,
		Title:     t.Title,
		Keep:      t.Keep,
		Identity:  t.Identity,
		Reported:  t.Reported,
		Turn:      t.Turn,
		ExitCode:  t.ExitCode,
		Signal:    t.Signal,
		Pid:       t.Pid,
		StatusMs:  t.StatusMs,
	}
	if t.Name != nil {
		rec.Name = *t.Name
	}
	if t.Reason != nil {
		rec.Reason = *t.Reason
	}
	if t.Parent != nil {
		p := runtime.TerminalAddress(*t.Parent)
		rec.Parent = &p
	}
	if t.Template != nil {
		rec.Template = *t.Template
	}
	rec.Screen = runtime.ScreenFidelity(t.Screen)
	if rec.Screen == "" {
		// 上游只声明 exact 与 inexact；缺失时按可能不完整处理，不假定完整。
		rec.Screen = runtime.ScreenInexact
	}
	if t.Status != nil {
		s := t.Status.toReport()
		rec.Status = &s
	}
	if t.Foreground != nil {
		rec.Foreground = &runtime.Foreground{
			Pid:  t.Foreground.Pid,
			Name: t.Foreground.Name,
			Argv: t.Foreground.Argv,
			Cwd:  t.Foreground.Cwd,
		}
	}
	if t.FirstMessage != nil {
		fm := &runtime.FirstMessage{Sent: t.FirstMessage.Sent}
		fm.Started = t.FirstMessage.Started
		fm.Turn = t.FirstMessage.Turn
		if t.FirstMessage.Reason != nil {
			fm.Reason = *t.FirstMessage.Reason
		}
		rec.FirstMsg = fm
	}
	if len(t.Records) > 0 {
		rec.Records = make(map[string]runtime.StatusReport, len(t.Records))
		for k, v := range t.Records {
			rec.Records[k] = v.toReport()
		}
	}
	return rec, nil
}

func (s statusJSON) toReport() runtime.StatusReport {
	out := runtime.StatusReport{
		State:    s.State,
		Msg:      s.Msg,
		Title:    s.Title,
		App:      s.App,
		Progress: s.Progress,
	}
	if s.Kind != nil {
		out.Kind = *s.Kind
	}
	return out
}

// listResult 对应 ListResult。
type listResult struct {
	Terminals      []terminalJSON `json:"terminals"`
	HiddenFinished int            `json:"hidden_finished"`
	Machines       []machineView  `json:"machines"`
}

type machineView struct {
	Name                    string  `json:"name"`
	Target                  string  `json:"target"`
	ID                      string  `json:"id"`
	Host                    string  `json:"host"`
	Version                 string  `json:"version"`
	State                   string  `json:"state"`
	Session                 *string `json:"session"`
	SinceMs                 *int64  `json:"since_ms"`
	Why                     *string `json:"why"`
	KeepsRunningAfterLogout *bool   `json:"keeps_running_after_logout"`
	LogoutLingerUser        *string `json:"logout_linger_user"`
	Temporary               bool    `json:"temporary"`
	Via                     bool    `json:"via"`
}

// attachResult 对应 AttachResult。resize_notifications 与 automatic_input
// 都是路径协商结果：缺失或 false 时必须回退，不能只在 hello 确认就使用。
type attachResult struct {
	Channel             uint32       `json:"channel"`
	Terminal            terminalJSON `json:"terminal"`
	ResizeNotifications bool         `json:"resize_notifications"`
	AutomaticInput      bool         `json:"automatic_input"`
}

// subscribeResult 对应 SubscribeResult。
type subscribeResult struct {
	Seq       uint64         `json:"seq"`
	Terminals []terminalJSON `json:"terminals"`
	Channel   *uint32        `json:"channel"`
}

// runResult 对应 RunResult：在 Terminal 字段之上多出 wait 与 output。
type runResult struct {
	terminalJSON
	Output *string     `json:"output"`
	Wait   *waitResult `json:"wait"`
}

type waitResult struct {
	Terminal string  `json:"terminal"`
	Ended    bool    `json:"ended"`
	Reason   string  `json:"reason"`
	Turn     uint64  `json:"turn"`
	Status   *string `json:"status"`
	ExitCode *int    `json:"exit_code"`
	Signal   *int    `json:"signal"`
	From     *string `json:"from"`
}

// execResult 对应 machine.exec 的 ExecResult。
type execResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
	TimedOut  bool   `json:"timed_out"`
	Ms        int64  `json:"ms"`
	Code      *int   `json:"code"`
	Signal    *int   `json:"signal"`
}

// interruptResult 对应 InterruptResult。
type interruptResult struct {
	Outcome string `json:"outcome"`
	Key     string `json:"key"`
}

// serverStatusResult 对应 server.status。core 是 CoreInfo，holders 列出 holder 进程。
// holder 的 instance 是进程级事实，不是持久化的执行身份。
type serverStatusResult struct {
	Core                    coreInfo     `json:"core"`
	Version                 string       `json:"version"`
	Pid                     int          `json:"pid"`
	UptimeMs                int64        `json:"uptime_ms"`
	Live                    int          `json:"live"`
	Finished                int          `json:"finished"`
	Holder                  *holderInfo  `json:"holder"`
	Holders                 []holderInfo `json:"holders"`
	KeepsRunningAfterLogout *bool        `json:"keeps_running_after_logout"`
	LogoutLingerUser        *string      `json:"logout_linger_user"`
}

type holderInfo struct {
	Pid       int    `json:"pid"`
	Instance  string `json:"instance"`
	Current   bool   `json:"current"`
	Terminals int    `json:"terminals"`
}

// unmarshalResult 解码一条 result 字段，失败时返回标准化解码错误。
func unmarshalResult(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return decodeErr("response without result")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "decode result", Cause: err}
	}
	return nil
}
