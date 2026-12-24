package hc0123

import (
	"context"
	"sync"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// AttachSession 是一条终端附加流，实现 runtime.AttachSession。
//
// 只读附加（observe）不收输入、不改尺寸、不转发自动回复；可写附加的输入权由控制服务
// 分配，本类型只在被授权后发送 DATA。关闭附加不等于停止程序。
type AttachSession struct {
	client  *Client
	channel uint32
	buf     *streamBuffer

	mode        runtime.AttachMode
	cols, rows  int
	automatic   bool
	resizeNotes bool

	mu        sync.Mutex
	reported  bool
	consumed  int
	closed    bool
	controlTo bool
}

// AttachObserved 建立只读附加。
func (c *Client) AttachObserved(ctx context.Context, req runtime.AttachRequest) (runtime.AttachSession, error) {
	return c.attach(ctx, req, true)
}

// AttachControlled 建立可写附加。调用前控制服务必须完成输入授权与串行排队。
func (c *Client) AttachControlled(ctx context.Context, req runtime.AttachRequest) (runtime.AttachSession, error) {
	return c.attach(ctx, req, false)
}

func (c *Client) attach(ctx context.Context, req runtime.AttachRequest, observe bool) (runtime.AttachSession, error) {
	cols, rows := req.Cols, req.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	params := map[string]any{
		"terminal": string(req.Terminal),
		"cols":     cols,
		"rows":     rows,
		"observe":  observe,
	}
	if req.History > 0 {
		params["history"] = req.History
	}
	if observe && req.ResizeNotifications {
		params["resize_notifications"] = true
	}

	raw, err := c.call(ctx, methodTerminalAttach, params)
	if err != nil {
		return nil, err
	}
	var res attachResult
	if err := unmarshalResult(raw, &res); err != nil {
		return nil, err
	}
	rec, err := res.Terminal.toRecord()
	if err != nil {
		return nil, err
	}
	_ = rec

	// resize_notifications 与 automatic_input 都是路径协商结果：
	// 只有 attach 结果确认，才可以使用对应能力；否则回退。
	//
	// hello 声明了 automatic_input 但 attach 未确认时，不能用 kind 6：
	// 老 core 会忽略未知本地帧，输入会丢。
	s := &AttachSession{
		client:      c,
		channel:     res.Channel,
		buf:         c.channel(res.Channel),
		cols:        cols,
		rows:        rows,
		automatic:   res.AutomaticInput && c.Capability().AutomaticInputConfirmed(),
		resizeNotes: res.ResizeNotifications && c.Capability().ResizeNotificationsConfirmed(),
	}
	if observe {
		s.mode = runtime.AttachModeObserved
	} else {
		s.mode = runtime.AttachModeControlled
	}
	return s, nil
}

// Mode 返回本次附加的权限模式。
func (s *AttachSession) Mode() runtime.AttachMode { return s.mode }

// Channel 返回上游流通道号。
func (s *AttachSession) Channel() uint32 { return s.channel }

// AutomaticInput 报告本流是否可以使用 AUTOMATIC_INPUT（kind 6）。
// 未确认时调用方必须回退 legacy DATA。
func (s *AttachSession) AutomaticInput() bool { return s.automatic }

// ResizeNotifications 报告 core 是否会在重绘前发 RESIZE。
func (s *AttachSession) ResizeNotifications() bool { return s.resizeNotes }

// Read 读取终端字节流：首屏与后续原始输出。字节保持原有顺序，
// 不在任意 UTF-8 分片处重新编码。
func (s *AttachSession) Read(p []byte) (int, error) {
	return s.buf.read(p)
}

// WriteInput 发送输入字节。只读附加没有输入权。
func (s *AttachSession) WriteInput(p []byte) error {
	if s.mode != runtime.AttachModeControlled {
		return &runtime.Error{Kind: runtime.ErrLuwuInputNotPermitted, Message: "observed attach"}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return &runtime.Error{Kind: runtime.ErrLuwuStreamClosed, Message: "attach closed"}
	}
	s.mu.Unlock()
	return s.client.w.WriteData(s.channel, p)
}

// WriteAutomaticInput 发送终端自动答复字节。只有 hello 与 attach 两端都确认
// 才可以使用；未确认时返回错误，调用方必须回退 DATA。
func (s *AttachSession) WriteAutomaticInput(p []byte) error {
	if !s.automatic {
		return &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "automatic_input not confirmed on this path"}
	}
	if s.mode != runtime.AttachModeControlled {
		return &runtime.Error{Kind: runtime.ErrLuwuInputNotPermitted, Message: "observed attach"}
	}
	return s.client.w.WriteAutomaticInput(s.channel, p)
}

// Resize 改节点终端尺寸。只有当前可写连接可以调用；只读附加只能接收。
func (s *AttachSession) Resize(cols, rows int) error {
	if s.mode != runtime.AttachModeControlled {
		return &runtime.Error{Kind: runtime.ErrLuwuInputNotPermitted, Message: "observed attach"}
	}
	if err := s.client.w.WriteResize(s.channel, cols, rows); err != nil {
		return err
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	s.mu.Unlock()
	return nil
}

// Focus 报告焦点变化。只读附加不发送。
func (s *AttachSession) Focus(focused bool) error {
	if s.mode != runtime.AttachModeControlled {
		return &runtime.Error{Kind: runtime.ErrLuwuInputNotPermitted, Message: "observed attach"}
	}
	return s.client.w.WriteFocus(s.channel, focused)
}

// Consume 确认已写入浏览器的字节数并返还 credit。
// 计费单位是字节而不是字符：多字节字符按实际字节计。
func (s *AttachSession) Consume(n int) error {
	if n <= 0 {
		return nil
	}
	s.mu.Lock()
	s.consumed += n
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return &runtime.Error{Kind: runtime.ErrLuwuStreamClosed, Message: "attach closed"}
	}
	return s.client.w.WriteCredit(s.channel, n)
}

// Close 发送 CLOSE 结束附加流。core 会回一条空 CLOSE。
// 浏览器关闭不等于停止程序。
func (s *AttachSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	err := s.client.w.WriteClose(s.channel, nil)
	s.buf.closeLocal()
	s.client.dropChannel(s.channel)
	return err
}

// Closed 返回流结束原因；仍在附加时为 nil。
func (s *AttachSession) Closed() *runtime.CloseReason {
	return s.buf.closedReason()
}

// Consumed 返回已确认消费的字节数。
func (s *AttachSession) Consumed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consumed
}
