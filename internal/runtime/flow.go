package runtime

import "errors"

// 首站固定发行版的流控常数，来自 v0.1.23 schema/README.md 的附加流一节。
const (
	// FramePayloadLimit 是单帧 payload 上限（16 MiB）。解析器必须先校验长度再分配。
	FramePayloadLimit = 16 * 1024 * 1024
	// InitialCreditBytes 是一条流开始时的 credit（256 KiB）。
	InitialCreditBytes = 256 * 1024
	// RepaintThresholdBytes 是 viewer 落后超过该值时 core 以新屏重绘替代积压的阈值（4 MiB）。
	// 重绘意味着原始输出不保证无损留存。
	RepaintThresholdBytes = 4 * 1024 * 1024
	// BridgeHighWaterBytes 是桥接建议的有限字节队列高水位（512 KiB）。
	BridgeHighWaterBytes = 512 * 1024
	// BridgeHardCapBytes 是桥接队列的硬上限（4 MiB）。
	BridgeHardCapBytes = 4 * 1024 * 1024
)

// ErrCreditExhausted 表示发送方在额度之外继续发送。
var ErrCreditExhausted = errors.New("runtime: stream credit exhausted")

// FlowWindow 按字节追踪一条附加流的额度。
//
// 协议语义：流开始时 credit = 256 KiB；viewer 按“已写入终端的字节数”返 CREDIT；
// 落后超过 4 MiB 时 core 可以用新屏重绘代替积压。计费单位是字节，不是字符，
// 因此多字节字符按实际字节计。
type FlowWindow struct {
	credit int
	behind int
}

// NewFlowWindow 返回初始额度为 256 KiB 的流控窗口。
func NewFlowWindow() *FlowWindow {
	return &FlowWindow{credit: InitialCreditBytes}
}

// Take 在发送方扣减额度。额度不足时返回 ErrCreditExhausted，调用方必须等待 CREDIT。
func (w *FlowWindow) Take(n int) error {
	if n < 0 {
		return ErrCreditExhausted
	}
	if n > w.credit {
		return ErrCreditExhausted
	}
	w.credit -= n
	w.behind += n
	return nil
}

// Grant 在收到 viewer 的 CREDIT 时增加额度。额度可以提前给出：
// viewer 先授权、后消费，因此“已授权”和“已写入终端”是两件事。
func (w *FlowWindow) Grant(n int) *FlowWindow {
	if n < 0 {
		return w
	}
	w.credit += n
	return w
}

// Consume 记录 viewer 已把 n 字节写入终端。未消费的字节继续计入落后量，
// 超过 4 MiB 时调用方应放弃积压并重新取屏。
func (w *FlowWindow) Consume(n int) *FlowWindow {
	if n < 0 {
		return w
	}
	w.behind -= n
	if w.behind < 0 {
		w.behind = 0
	}
	return w
}

// Repaint 模拟 core 在 viewer 落后过多时丢弃积压并重新绘制：
// 积压归零，额度回到初始值。
func (w *FlowWindow) Repaint() *FlowWindow {
	w.behind = 0
	if w.credit < InitialCreditBytes {
		w.credit = InitialCreditBytes
	}
	return w
}

// MustRepaint 报告落后字节是否已经超过重绘阈值。
func (w *FlowWindow) MustRepaint() bool { return w.behind > RepaintThresholdBytes }

// Credit 返回当前剩余额度。
func (w *FlowWindow) Credit() int { return w.credit }

// Behind 返回已发送但尚未确认消费的字节数。
func (w *FlowWindow) Behind() int { return w.behind }

// Queue 是桥接侧的有限字节队列：内存受界，超过高水位时调用方必须停止返还 credit。
type Queue struct {
	buf []byte
}

// NewQueue 创建空队列。
func NewQueue() *Queue { return &Queue{} }

// Push 追加字节；超过硬上限时返回错误而不是无限缓冲。
func (q *Queue) Push(p []byte) error {
	if len(q.buf)+len(p) > BridgeHardCapBytes {
		return ErrCreditExhausted
	}
	q.buf = append(q.buf, p...)
	return nil
}

// Pop 取出最多 n 字节。
func (q *Queue) Pop(n int) []byte {
	if n > len(q.buf) {
		n = len(q.buf)
	}
	out := make([]byte, n)
	copy(out, q.buf[:n])
	q.buf = q.buf[n:]
	return out
}

// Len 返回队列中未消费的字节数。
func (q *Queue) Len() int { return len(q.buf) }

// AboveHighWater 报告队列是否已经超过建议高水位。
func (q *Queue) AboveHighWater() bool { return len(q.buf) > BridgeHighWaterBytes }

// Dropped 表示队列达到硬上限后丢弃未消费内容，需要重新取屏。
func (q *Queue) Dropped() *Queue {
	q.buf = nil
	return q
}
