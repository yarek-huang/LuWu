package runtime

// EventType 是标准化事件类别。取值与固定发行版事件名一致；
// 具体运行时实现负责把上游事件翻译到这里定义的结构。
type EventType string

const (
	// EventCreated 是整条终端记录（也可能是远端重连后的同一终端的全记录）。
	EventCreated EventType = "created"
	// EventLost 表示程序丢失；终端记录仍为 live（keep 等待新 shell）。
	EventLost EventType = "lost"
	// EventRestarted 表示 keep 已经起了新 shell：整条记录被替换。
	EventRestarted EventType = "restarted"
	// EventKeep 表示终端的 keep 标志被改写。
	EventKeep EventType = "keep"
	// EventFinished 表示终端以确定结果结束；status 在此之前已被清空。
	EventFinished EventType = "finished"
	// EventRemoved 表示终端记录被移除。它可能只是过滤或机器被忘记，不等于进程停止。
	EventRemoved EventType = "removed"
	// EventStatus 表示程序自报状态与历史记录变化。
	EventStatus EventType = "status"
	// EventTurn 表示一轮结束后的 turn 计数。
	EventTurn EventType = "turn"
	// EventTitle 表示终端标题变化。
	EventTitle EventType = "title"
	// EventLabels 表示标签全量替换，可附带新匹配到的整条记录。
	EventLabels EventType = "labels"
	// EventSize 表示终端尺寸变化。
	EventSize EventType = "size"
	// EventForeground 表示当前前台进程变化。
	EventForeground EventType = "foreground"
	// EventDoc 表示文档版本变化；事件不带值，需要重新读取。
	EventDoc EventType = "doc"
)

// Event 是一条标准化事件。
//
// Seq 只在同一个订阅 epoch 内有意义：上游的 seq 随 core 进程重启归零，
// 因此它不是跨重启的持久日志游标。
type Event struct {
	Seq      uint64
	Type     EventType
	Terminal TerminalAddress
	// Machine 是远端转发事件的来源机器名；本机事件为空。
	Machine string
	// Payload 是下列类型之一，由具体运行时的解码器填入。
	Payload any
}

// CreatedPayload 用于 created 与 restarted：都携带整条终端记录。
// restarted 的记录是新 shell，必须替换旧记录，不得据此认为原程序恢复。
type CreatedPayload struct {
	Record TerminalRecord
}

// LostPayload 用于 lost：保留 live 记录，写入这些字段并清空 pid 与前台进程。
type LostPayload struct {
	Reason     string
	ExitCode   *int
	Signal     *int
	FinishedMs *int64
}

// KeepPayload 用于 keep。
type KeepPayload struct {
	Keep bool
}

// FinishedPayload 用于 finished：设置 state=finished 及相关字段并清空前台进程。
type FinishedPayload struct {
	Reason     string
	ExitCode   *int
	Signal     *int
	FinishedMs *int64
}

// StatusPayload 用于 status。根状态离开 working 会增加 turn，
// 但 turn 增加不能解释为任务成功。
type StatusPayload struct {
	// Status 为 nil 表示程序自报状态被清空（finished 之前会发生）。
	Status *StatusReport
	// Records 按 key 给出各个 7501 记录。
	Records  map[string]StatusReport
	Reported bool
	// StatusMs 是根状态最后变化时间；旧对端可能省略，此时保留已知值。
	StatusMs *int64
}

// TurnPayload 用于 turn。
type TurnPayload struct {
	Turn uint64
	// State 是本轮结束时程序给出的词。
	State string
}

// TitlePayload 用于 title。
type TitlePayload struct {
	Title string
}

// LabelsPayload 用于 labels。Record 非空表示该终端因新标签进入过滤范围。
type LabelsPayload struct {
	Labels map[string]string
	Record *TerminalRecord
}

// SizePayload 用于 size。
type SizePayload struct {
	Cols int
	Rows int
}

// ForegroundPayload 用于 foreground。Foreground 为 nil 表示当前没有前台进程。
type ForegroundPayload struct {
	Foreground *Foreground
}

// DocPayload 用于 doc。上游事件不带值，必须重新读取文档。
type DocPayload struct {
	Name    string
	Version uint64
}

// RemovedPayload 用于 removed；当前没有附加字段。
type RemovedPayload struct{}

// AffectsTerminal 报告该事件是否改变终端记录内容（而非仅过滤或机器连接状态）。
func (e Event) AffectsTerminal() bool {
	switch e.Type {
	case EventCreated, EventRestarted, EventLost, EventFinished, EventKeep,
		EventStatus, EventTurn, EventTitle, EventLabels, EventSize, EventForeground:
		return true
	default:
		return false
	}
}

// NeverProvesStart 报告该事件是否绝不能用来证明某次启动已经开始。
// removed 可能来自过滤变化或机器被忘记，空列表与标签改写同理。
func (e Event) NeverProvesStart() bool {
	switch e.Type {
	case EventRemoved, EventLabels, EventKeep:
		return true
	default:
		return false
	}
}
