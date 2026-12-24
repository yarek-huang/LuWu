package runtime

import (
	"context"
	"io"
	"time"
)

// Runtime 是执行节点运行时的可替换接口，对应个人版实施方案 §6.1 的接入面。
//
// 实现必须遵守的边界：
//   - StartOnce 每个 LaunchClaim 至多调用一次，内部不得包含网络重试；
//   - 任何查询都不返回“没有记录”作为“没有启动”的证明；
//   - 附件只读与可写必须分开，只读附加不得写入、不得改尺寸；
//   - 所有事实都带观测时间，未上报不映射为 idle 或 done。
//
// 结构化 Git 操作（PrepareWorktree、InspectVersion）不在这里：它由 internal/gitops
// 用固定 argv 在 ExecStructured 之上组合，运行时只提供命令执行与事实采集。
type Runtime interface {
	// ProbeCapabilities 执行 hello/rpc.discover 并把能力核对结论固定为快照。
	ProbeCapabilities(ctx context.Context, req ProbeRequest) (CapabilitySnapshot, error)
	// ExecStructured 以固定 argv 执行无 PTY 命令。超时会结束程序及其启动的程序。
	ExecStructured(ctx context.Context, req ExecRequest) (ExecResult, error)
	// StartOnce 发送一次启动。调用方必须先通过 LaunchGate 取得发送资格。
	StartOnce(ctx context.Context, req StartRequest) (StartReceipt, error)
	// GetTerminal 取单个终端记录，含已结束项。
	GetTerminal(ctx context.Context, ref TerminalRef) (TerminalRecord, error)
	// ListIncludingFinished 取含结束记录的完整列表，可按标签过滤。
	ListIncludingFinished(ctx context.Context, req ListRequest) ([]TerminalRecord, error)
	// SubscribeSnapshot 订阅事件并取初始快照。
	SubscribeSnapshot(ctx context.Context, req SubscribeRequest) (Subscription, error)
	// AttachObserved 只读附加：不收输入、不改尺寸、不转发自动回复。
	AttachObserved(ctx context.Context, req AttachRequest) (AttachSession, error)
	// AttachControlled 可写附加。调用时控制服务必须已经完成输入授权。
	AttachControlled(ctx context.Context, req AttachRequest) (AttachSession, error)
	// Interrupt 请求中断当前工作。它是输入动作，可能只中断当前 turn。
	Interrupt(ctx context.Context, ref TerminalRef, timeout time.Duration) (InterruptResult, error)
	// StopAndInspect 请求终止程序并返回观测到的记录。回执不是自动释放占用的证据。
	StopAndInspect(ctx context.Context, ref TerminalRef) (StopResult, error)
}

// ProbeRequest 是握手核对请求。
type ProbeRequest struct {
	Node NodeID
	// Expectation 为空时使用首站固定期望。
	Expectation *HelloExpectation
}

// TerminalRef 指向一个终端。Address 为空时用 Name 检索，两者都由节点与原实例核对。
type TerminalRef struct {
	Node    NodeID
	Address TerminalAddress
	Name    string
}

// ExecRequest 是无 PTY 命令请求。
type ExecRequest struct {
	Node    NodeID
	Argv    []string
	Cwd     string
	Env     map[string]string
	Timeout time.Duration
	On      string
}

// ExecResult 是命令结果。退出码只是这条命令的结果，不是编码程序的退出码或验收结论。
type ExecResult struct {
	ExitCode  *int
	Signal    *int
	Stdout    string
	Stderr    string
	Truncated bool
	TimedOut  bool
	Duration  time.Duration
}

// ListRequest 是终端列表请求。OnlyLabels 为空表示不过滤。
type ListRequest struct {
	Node       NodeID
	OnlyLabels map[string]string
}

// SubscribeRequest 是事件订阅请求。
type SubscribeRequest struct {
	Node     NodeID
	Terminal *TerminalAddress
	Labels   map[string]string
	// ChildrenOf 只订阅某个终端的子终端。
	ChildrenOf *TerminalAddress
	// Docs 只订阅指定文档（可用 * 结尾表示前缀）。
	Docs []string
}

// AttachRequest 是附加请求。
type AttachRequest struct {
	Terminal TerminalAddress
	Cols     int
	Rows     int
	History  int
	// ResizeNotifications 请求 core 在重绘前发 RESIZE；只有路径确认支持才生效。
	ResizeNotifications bool
}

// InterruptResult 是中断请求的结果。
type InterruptResult struct {
	Outcome string
	Key     string
}

// StopResult 是终止请求的结果记录。
type StopResult struct {
	Record  TerminalRecord
	Stopped bool
}

// AttachMode 是附加流的权限模式。
type AttachMode string

const (
	// AttachModeObserved 表示只读：不输入、不改尺寸。
	AttachModeObserved AttachMode = "observed"
	// AttachModeControlled 表示当前持输入权的可写附加。
	AttachModeControlled AttachMode = "controlled"
)

// CloseReason 是一条附加流的结束原因。
type CloseReason struct {
	// Reason 取上游 reason（exited、killed、server_stop…），本地关闭时为空。
	Reason   string
	ExitCode *int
	Signal   *int
	// Local 表示由本端主动关闭（viewer 发 CLOSE）。浏览器关闭不等于停止程序。
	Local bool
}

// AttachSession 是一条终端附加流。
//
// 读取到的字节必须先经订单序交给浏览器再由 Consume 确认消费；
// 未消费的字节不返还 credit，因此慢消费者不会拖动事件流或其他终端。
type AttachSession interface {
	io.Reader
	// Mode 返回本流的权限模式。
	Mode() AttachMode
	// Channel 返回上游流通道号，仅用于核对与日志。
	Channel() uint32
	// WriteInput 发送输入字节。只读附加返回 ErrLuwuInputNotPermitted。
	WriteInput(p []byte) error
	// Resize 修改节点终端尺寸。只有当前可写连接可以调用。
	Resize(cols, rows int) error
	// Focus 报告焦点变化。只读附加不发送。
	Focus(focused bool) error
	// Consume 确认已写入浏览器的字节数并返还 credit。按字节计，不按字符计。
	Consume(n int) error
	// Close 结束附加流。
	Close() error
	// Closed 返回流结束原因；仍在附加时为 nil。
	Closed() *CloseReason
}

// DeliveryKind 是订阅投递的类型。
type DeliveryKind string

const (
	// DeliveryEvent 是一条事件。
	DeliveryEvent DeliveryKind = "event"
	// DeliveryHeartbeat 是心跳。它只说明订阅仍有效。
	DeliveryHeartbeat DeliveryKind = "heartbeat"
	// DeliveryMissed 表示订阅落后：附带新快照，必须替换当前视图。
	DeliveryMissed DeliveryKind = "missed"
)

// Snapshot 是订阅的初始或补齐快照。Epoch 由本地订阅生成，
// 因为上游 seq 随 core 进程重启归零，不能作为跨重启的持久游标。
type Snapshot struct {
	Epoch     uint64
	Seq       uint64
	Terminals []TerminalRecord
}

// Delivery 是一次订阅投递。
type Delivery struct {
	Kind     DeliveryKind
	Event    Event
	Seq      uint64
	Snapshot *Snapshot
	At       time.Time
}

// Subscription 是事件订阅。
type Subscription interface {
	// Snapshot 返回当前订阅 epoch 的快照。
	Snapshot() Snapshot
	// Next 阻塞等待下一条投递。连接失效时返回错误；调用方据此标 stale 并重连，
	// 但不得据此认为远端进程失败。
	Next(ctx context.Context) (Delivery, error)
	// Close 结束订阅。
	Close() error
}
