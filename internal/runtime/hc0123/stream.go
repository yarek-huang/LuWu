package hc0123

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// streamBuffer 是附加流或事件流的字节缓冲。
//
// 它按连接建立有限缓冲：超过硬上限（4 MiB）时不无限增长，而是标记溢出并结束流，
// 由调用方关闭附加后重新取屏。字节按到达顺序排队，不做 UTF-8 重新编码，
// 因此多字节字符被拆到两次读取里不会损坏。
type streamBuffer struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	closed bool
	reason *runtime.CloseReason
	err    error

	// cold 保存最近一次收到的 RESIZE，供观察者先应用尺寸再消费后续字节。
	cols, rows int
	haveSize   bool
	focused    bool
	overflow   bool
	received   int
}

func newStreamBuffer() *streamBuffer {
	b := &streamBuffer{}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// push 追加字节。超过硬上限时结束流而不是无限缓冲。
func (b *streamBuffer) push(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if len(b.buf)+len(p) > runtime.BridgeHardCapBytes {
		// 慢消费者：内存受界优先，调用方必须关闭后重新取屏。
		b.overflow = true
		b.closed = true
		b.err = runtime.ErrCreditExhausted
		b.cond.Broadcast()
		return
	}
	b.buf = append(b.buf, p...)
	b.received += len(p)
	b.cond.Broadcast()
}

// read 阻塞读取最多 len(p) 字节。流结束且缓冲为空时返回 io.EOF 或错误。
func (b *streamBuffer) read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(b.buf) == 0 && !b.closed {
		b.cond.Wait()
	}
	if len(b.buf) > 0 {
		n := copy(p, b.buf)
		b.buf = b.buf[n:]
		return n, nil
	}
	if b.err != nil {
		return 0, b.err
	}
	return 0, errStreamClosed
}

// closeWith 由 core 的 CLOSE 帧结束流。
func (b *streamBuffer) closeWith(reason *runtime.CloseReason) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed && b.reason != nil {
		return
	}
	b.closed = true
	b.reason = reason
	b.cond.Broadcast()
}

// closeLocal 由本端主动关闭结束流。
func (b *streamBuffer) closeLocal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.reason == nil {
		b.reason = &runtime.CloseReason{Local: true}
	}
	b.cond.Broadcast()
}

// fail 因连接失效结束流。
func (b *streamBuffer) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed && b.err == nil {
		b.err = err
	}
	b.closed = true
	b.err = err
	b.cond.Broadcast()
}

func (b *streamBuffer) resize(cols, rows int) {
	b.mu.Lock()
	b.cols, b.rows, b.haveSize = cols, rows, true
	b.mu.Unlock()
}

func (b *streamBuffer) focus(focused bool) {
	b.mu.Lock()
	b.focused = focused
	b.mu.Unlock()
}

// closedReason 返回流结束原因，未结束时为 nil。
func (b *streamBuffer) closedReason() *runtime.CloseReason {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reason
}

// pending 返回未消费字节数。
func (b *streamBuffer) pending() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.buf)
}

// totalReceived 返回已收到的总字节数。
func (b *streamBuffer) totalReceived() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.received
}

var errStreamClosed = errors.New("hc0123: stream closed")

// parseCloseReason 解析 core 在 CLOSE 帧里携带的 JSON reason。空 payload 表示本端关闭。
func parseCloseReason(payload []byte) *runtime.CloseReason {
	if len(payload) == 0 {
		return &runtime.CloseReason{Local: true}
	}
	var p CloseReasonPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return &runtime.CloseReason{}
	}
	return &runtime.CloseReason{Reason: p.Reason, ExitCode: p.ExitCode, Signal: p.Signal}
}
