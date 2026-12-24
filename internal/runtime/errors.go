package runtime

import "errors"

// ErrorKind 是标准化错误类别。上游已有的类别沿用固定发行版 JSON-RPC 错误的 data.kind；
// 以 luwu_ 开头的类别由控制服务产生，用于表达上游没有的核对结论。
type ErrorKind string

const (
	// ErrNotFound 表示请求的终端或文档不存在。
	ErrNotFound ErrorKind = "not_found"
	// ErrNameTaken 表示 live 终端名已占用。
	ErrNameTaken ErrorKind = "name_taken"
	// ErrSpawnFailed 表示节点明确报告程序启动失败。
	ErrSpawnFailed ErrorKind = "spawn_failed"
	// ErrUnavailable 表示终端当前不可交互，例如 keep 等待新 shell、holder 尚未应答。
	ErrUnavailable ErrorKind = "unavailable"
	// ErrInvalidParams 表示参数不被接受。
	ErrInvalidParams ErrorKind = "invalid_params"
	// ErrInvalidTemplate 表示模板参数无效。
	ErrInvalidTemplate ErrorKind = "invalid_template"
	// ErrMachineUnknown 表示引用的机器不存在。
	ErrMachineUnknown ErrorKind = "machine_unknown"
	// ErrNeedsFramed 表示该方法只能在 framed 模式下调用。
	ErrNeedsFramed ErrorKind = "needs_framed"
	// ErrUnsupportedGeneration 表示协议代际不受支持。
	ErrUnsupportedGeneration ErrorKind = "unsupported_generation"
	// ErrFinished 表示终端已经结束。
	ErrFinished ErrorKind = "finished"
	// ErrUnreachable 表示节点不可达。连接中断本身不说明远端进程已结束。
	ErrUnreachable ErrorKind = "unreachable"

	// ErrLuwuIncompatible 表示运行时实现与控制服务期望的协议代际不兼容。
	ErrLuwuIncompatible ErrorKind = "luwu_incompatible"
	// ErrLuwuTimeout 表示请求在本地时限内没有结果；结果不明，调用方不得据此重发启动。
	ErrLuwuTimeout ErrorKind = "luwu_timeout"
	// ErrLuwuNotClaimed 表示本执行没有取得发送资格，禁止发送启动。
	ErrLuwuNotClaimed ErrorKind = "luwu_not_claimed"
	// ErrLuwuAlreadyClaimed 表示同一启动已经越过发送 claim，禁止再次发送。
	ErrLuwuAlreadyClaimed ErrorKind = "luwu_already_claimed"
	// ErrLuwuIdentityUnproven 表示现场证据不足以证明启动身份或结束事实。
	ErrLuwuIdentityUnproven ErrorKind = "luwu_identity_unproven"
	// ErrLuwuDeliveryClaimed 表示这次执行的首条指令已经越过投递 claim，禁止再投递。
	ErrLuwuDeliveryClaimed ErrorKind = "luwu_delivery_already_claimed"
	// ErrLuwuNotDelivered 表示这次执行没有取得投递资格，禁止投递首条指令。
	ErrLuwuNotDelivered ErrorKind = "luwu_delivery_not_claimed"
	// ErrLuwuInputNotPermitted 表示当前连接没有输入权，例如只读附加或控制权已撤销。
	ErrLuwuInputNotPermitted ErrorKind = "luwu_input_not_permitted"
	// ErrLuwuStreamClosed 表示附加流已经结束。
	ErrLuwuStreamClosed ErrorKind = "luwu_stream_closed"
	// ErrLuwuDecode 表示运行时返回了与固定协议不符的数据。
	ErrLuwuDecode ErrorKind = "luwu_decode"
)

// Error 是统一错误类型，保留上游 error kind 与可选提示。
type Error struct {
	Kind    ErrorKind
	Message string
	Hint    string
	// Cause 是底层传输或解码错误，不参与对外呈现。
	Cause error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := string(e.Kind)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Cause }

// newError 构造一个标准化错误。
func newError(kind ErrorKind, message string, cause error) *Error {
	return &Error{Kind: kind, Message: message, Cause: cause}
}

// KindOf 提取错误的标准化类别。非本包错误返回空类别。
func KindOf(err error) ErrorKind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// IsKind 报告错误是否属于给定类别。
func IsKind(err error, kind ErrorKind) bool {
	return KindOf(err) == kind
}

// IsAmbiguousLaunch 报告一次启动调用的错误是否使启动结果变得不明。
// 连接中断、超时、回执解析失败都属于此类：远端可能已经启动，
// 调用方必须保留 unknown 与占用，禁止自动重发。
func IsAmbiguousLaunch(err error) bool {
	if err == nil {
		return false
	}
	switch KindOf(err) {
	case ErrSpawnFailed, ErrInvalidParams, ErrNameTaken, ErrInvalidTemplate,
		ErrMachineUnknown, ErrLuwuNotClaimed, ErrLuwuIncompatible:
		// 节点给出了可关联到此次启动的确定失败，未产生新程序。
		return false
	}
	return true
}
