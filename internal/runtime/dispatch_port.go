package runtime

import "context"

// DispatchRuntime 是派发需要的运行时接口，§6.1 接入面里与实际启动和取证有关
// 的那一部分。
//
// 它刻意只给三个方法：一次启动、一份含结束记录的完整列表、一次进程级身份观测。
// 派发方拿不到 attach、输入、尺寸或任意 RPC，因此“派发能得到更多权限”这件事在
// 类型层面就不可能发生。
type DispatchRuntime interface {
	// StartOnce 发送一次启动。实现不得包含网络重试；调用方在调用前已经记录了
	// 唯一发送 claim，所以这一次调用就是全部可能发生的启动。
	StartOnce(ctx context.Context, req StartRequest) (StartReceipt, error)
	// ListIncludingFinished 取含结束记录的完整列表。一次查询没有找到不是
	// “没有启动”的证明。
	ListIncludingFinished(ctx context.Context, req ListRequest) ([]TerminalRecord, error)
	// NodeIdentity 观测节点侧 core 与 holder 的进程级身份。缺失或不完整时，
	// 核对结论只能是 unknown。
	NodeIdentity(ctx context.Context) (NodeProcessIdentity, error)
}

// DispatchPorts 按节点给出运行时接口。没有注册的节点按不可达处理：派发不会
// 因为缺少连接而假设任何事实。
type DispatchPorts interface {
	For(node NodeID) (DispatchRuntime, bool)
}

// DispatchPortsFunc 让一个函数充当 DispatchPorts，便于装配与测试。
type DispatchPortsFunc func(node NodeID) (DispatchRuntime, bool)

// For 实现 DispatchPorts。
func (f DispatchPortsFunc) For(node NodeID) (DispatchRuntime, bool) { return f(node) }
