package hc0123

import (
	"encoding/json"
	"fmt"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 上游固定的发行版信息。核对结果见 docs/acceptance/15.md 的 L0 记录。
const (
	UpstreamTag    = "v0.1.23"
	UpstreamCommit = runtime.PinnedUpstreamCommit
	SchemaDigest   = runtime.PinnedSchemaDigest
	Generation     = runtime.PinnedGeneration
	Version        = runtime.PinnedVersion
)

// 上游方法名。首站只使用 v0.1.23 定义的 36 个方法中与本包相关的那部分；
// 同版本 master 新增的方法不属于首轮。
const (
	methodHello             = "hello"
	methodRPCDiscover       = "rpc.discover"
	methodTerminalRun       = "terminal.run"
	methodTerminalList      = "terminal.list"
	methodTerminalGet       = "terminal.get"
	methodTerminalAttach    = "terminal.attach"
	methodTerminalSend      = "terminal.send"
	methodTerminalKeys      = "terminal.keys"
	methodTerminalRead      = "terminal.read"
	methodTerminalWait      = "terminal.wait"
	methodTerminalKill      = "terminal.kill"
	methodTerminalKeep      = "terminal.keep"
	methodTerminalInterrupt = "terminal.interrupt"
	methodEventsSubscribe   = "events.subscribe"
	methodMachineExec       = "machine.exec"
	methodServerStatus      = "server.status"
)

// EventsChannel 由 core 在 framed 模式下通过 subscribe 结果给出通道号，
// 事件以 JSON 行在该通道上到达（同样受 credit 约束）。

// PinnedMethods 是 v0.1.23 的完整方法表（36 个），按字典序排列。
// 它用于握手核对，也用于在能力快照里记录扩展方法。
var PinnedMethods = []string{
	"doc.get",
	"doc.set",
	"events.subscribe",
	"file.edit",
	"file.read",
	"file.write",
	"hello",
	"machine.add",
	"machine.connect",
	"machine.exec",
	"machine.list",
	"machine.rename",
	"machine.rm",
	"rpc.discover",
	"server.restart",
	"server.status",
	"server.stop",
	"templates.list",
	"terminal.attach",
	"terminal.get",
	"terminal.interrupt",
	"terminal.keep",
	"terminal.keys",
	"terminal.kill",
	"terminal.label",
	"terminal.list",
	"terminal.put",
	"terminal.put_abort",
	"terminal.put_begin",
	"terminal.put_chunk",
	"terminal.put_finish",
	"terminal.read",
	"terminal.rm",
	"terminal.run",
	"terminal.send",
	"terminal.wait",
}

// Request 是一条 JSON-RPC 2.0 请求。参数按名字传递（paramStructure: by-name）。
type Request struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      *uint64        `json:"id,omitempty"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params,omitempty"`
}

// Notification 是 core 主动发出的通知（没有 id）。
type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Response 是一条 JSON-RPC 响应。
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *uint64         `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *RPCError       `json:"error"`
}

// RPCError 是上游错误：稳定的 kind 加可读 hint。
type RPCError struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	Data    *RPCData `json:"data"`
}

// RPCData 是上游错误的 data 字段。
type RPCData struct {
	Kind string `json:"kind"`
	Hint string `json:"hint"`
}

// Error 把上游错误转成标准化错误。未知 kind 一律归为解码/协议错误，
// 不因为一个陌生 kind 就当作成功。
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

// ToError 转换为运行时错误类型。
func (e *RPCError) ToError() *runtime.Error {
	kind := runtime.ErrorKind("")
	if e.Data != nil {
		kind = runtime.ErrorKind(e.Data.Kind)
	}
	if kind == "" {
		switch e.Code {
		case -32602:
			kind = runtime.ErrInvalidParams
		case -32601:
			kind = runtime.ErrLuwuDecode
		default:
			kind = runtime.ErrLuwuDecode
		}
	}
	err := &runtime.Error{Kind: kind, Message: e.Message}
	if e.Data != nil {
		err.Hint = e.Data.Hint
	}
	return err
}

// UpstreamErrorKinds 是 v0.1.23 中出现过的错误 kind。测试用它确认映射不会漏掉上游取值。
var UpstreamErrorKinds = []string{
	"already_added", "blocked", "cancelled", "config", "conflict", "edit_failed",
	"finished", "hc_missing", "incompatible", "internal", "invalid_params",
	"invalid_template", "io", "live", "machine_unknown", "name_taken",
	"needs_framed", "needs_target", "needs_update", "not_found", "not_text",
	"spawn_failed", "status_mismatch", "unavailable", "unreachable",
	"unsupported_generation",
}

// NewRequest 构造一条请求。
func NewRequest(id uint64, method string, params map[string]any) Request {
	if params == nil {
		params = map[string]any{}
	}
	return Request{JSONRPC: "2.0", ID: &id, Method: method, Params: params}
}

// NewNotificationRequest 构造不带 id 的通知型请求（首站未使用，保留给 rpc.discover 等）。
func NewNotificationRequest(method string, params map[string]any) Request {
	return Request{JSONRPC: "2.0", Method: method, Params: params}
}
