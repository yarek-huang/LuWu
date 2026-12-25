package hc0123

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 帧格式（v0.1.23 schema/README.md “Framed mode”）：
//
//	[channel u32 LE][kind u8][len u32 LE][payload]
//
// 头部 9 字节，payload 最多 16 MiB。
const (
	frameHeaderLen = 9
	HeaderLen      = frameHeaderLen
)

// 帧 kind。首站只实现 v0.1.23 定义的 0–6；master 新增的 kind 7 不属于首轮。
const (
	KindData           uint8 = 0
	KindCredit         uint8 = 1
	KindClose          uint8 = 2
	KindResize         uint8 = 3
	KindFocus          uint8 = 4
	KindFacts          uint8 = 5
	KindAutomaticInput uint8 = 6
)

// MaxPayload 是单帧 payload 上限。
const MaxPayload = runtime.FramePayloadLimit

// ChannelJSONRPC 是承载 JSON-RPC 消息的通道。
const ChannelJSONRPC uint32 = 0

// ErrFrameTooLarge 表示帧长度超出固定协议上限。解析器在分配前拒绝。
var ErrFrameTooLarge = errors.New("hc0123: frame payload exceeds limit")

// ErrUnknownKind 表示收到固定发行版没有定义的帧 kind。
var ErrUnknownKind = errors.New("hc0123: unknown frame kind")

// Frame 是一帧。
type Frame struct {
	Channel uint32
	Kind    uint8
	Payload []byte
}

// ReadFrame 从 r 读取一帧。
//
// 它处理分包（头部或 payload 被拆成多次读取）、粘包（一次读到多帧，由调用方循环读取）、
// 零长度 payload 与长度溢出：长度在分配之前就与上限比较。
//
// kind 必须在固定发行版 v0.1.23 的帧表里（0–6）。同版本 master 的 kind 7
// （SIZE_CONTROL）不属于这个发行版：收到它就按未知处理并**明确报错**，
// 而不是猜它的语义、也不是悄悄忽略——一条连接上出现帧表之外的 kind，
// 说明对端说的不是这个固定协议。
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [frameHeaderLen]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	f := Frame{
		Channel: binary.LittleEndian.Uint32(hdr[0:4]),
		Kind:    hdr[4],
	}
	length := binary.LittleEndian.Uint32(hdr[5:9])
	if uint64(length) > MaxPayload {
		// 先校验长度再分配：不因一个坏头部申请 4 GiB。
		return Frame{}, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, length)
	}
	if !KnownKind(f.Kind) {
		// 先判 kind 再读 payload：不为了一个不认识的 kind 先收下 16 MiB。
		return Frame{}, fmt.Errorf("%w: %d", ErrUnknownKind, f.Kind)
	}
	if length > 0 {
		f.Payload = make([]byte, length)
		if _, err := io.ReadFull(r, f.Payload); err != nil {
			return Frame{}, err
		}
	}
	return f, nil
}

// EncodeFrame 把一帧编码成字节。写入前同样校验长度与 kind：这个实现只说固定发行版
// 的帧表（0–6），不会替调用方发出一条自己读不回来的帧。
func EncodeFrame(f Frame) ([]byte, error) {
	if len(f.Payload) > MaxPayload {
		return nil, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, len(f.Payload))
	}
	if !KnownKind(f.Kind) {
		return nil, fmt.Errorf("%w: %d", ErrUnknownKind, f.Kind)
	}
	out := make([]byte, frameHeaderLen+len(f.Payload))
	binary.LittleEndian.PutUint32(out[0:4], f.Channel)
	out[4] = f.Kind
	binary.LittleEndian.PutUint32(out[5:9], uint32(len(f.Payload)))
	copy(out[frameHeaderLen:], f.Payload)
	return out, nil
}

// Writer 串行写帧与消息。一个连接上可能有多个 goroutine 写（并发的 JSON-RPC 调用、
// 流数据、credit 返还），因此写入必须原子：两条消息不能交错在同一行或同一帧里。
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

// NewWriter 返回帧写入器。
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// writeAll 把 p 写完。
//
// 底层写入可能短写（Write 返回的 n 小于 len(p)，尤其是 net.Pipe 与管道这类
// 一次写不完的传输）：只写一次会静默丢掉剩下的字节，帧与消息就断了。
// n == 0 且没有错误视为短写错误，否则会在这里空转。
func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// WriteFrame 写一帧。
func (w *Writer) WriteFrame(f Frame) error {
	buf, err := EncodeFrame(f)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return writeAll(w.w, buf)
}

// WriteMessage 写一条 JSON-RPC 消息，按连接当前模式选择写法。
//
// plain 模式是一行一条（行尾换行）；framed 模式是 channel 0 上的一条 DATA 帧，
// payload 就是这条消息的 JSON 本身——固定发行版的 framed 通道不按行读，
// 因此不额外补换行。两种写法走同一把锁，因此并发调用不会互相截断。
func (w *Writer) WriteMessage(framed bool, payload []byte) error {
	if framed {
		return w.WriteFrame(Frame{Channel: ChannelJSONRPC, Kind: KindData, Payload: payload})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return writeAll(w.w, append(payload, '\n'))
}

// WriteData 在指定通道写 DATA 帧。
func (w *Writer) WriteData(channel uint32, payload []byte) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindData, Payload: payload})
}

// WriteCredit 在指定通道返还 credit（u32 LE 字节数）。
func (w *Writer) WriteCredit(channel uint32, n int) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindCredit, Payload: EncodeCredit(n)})
}

// WriteClose 在指定通道发送 CLOSE。viewer 侧 payload 为空；core 侧可带 JSON reason。
func (w *Writer) WriteClose(channel uint32, reason []byte) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindClose, Payload: reason})
}

// WriteResize 在指定通道发送 RESIZE（u16 LE cols/rows）。
func (w *Writer) WriteResize(channel uint32, cols, rows int) error {
	payload, err := EncodeResize(cols, rows)
	if err != nil {
		return err
	}
	return w.WriteFrame(Frame{Channel: channel, Kind: KindResize, Payload: payload})
}

// WriteFocus 在指定通道发送 FOCUS。
func (w *Writer) WriteFocus(channel uint32, focused bool) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindFocus, Payload: EncodeFocus(focused)})
}

// WriteFacts 在指定通道发送 FACTS（JSON display facts）。
func (w *Writer) WriteFacts(channel uint32, facts []byte) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindFacts, Payload: facts})
}

// WriteAutomaticInput 在指定通道发送 AUTOMATIC_INPUT。只有 hello 与 attach
// 两端都确认 automatic_input 才可以使用；否则必须回退 legacy DATA。
func (w *Writer) WriteAutomaticInput(channel uint32, payload []byte) error {
	return w.WriteFrame(Frame{Channel: channel, Kind: KindAutomaticInput, Payload: payload})
}

// EncodeCredit 编码 CREDIT payload：u32 LE 已消费字节数。
func EncodeCredit(n int) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, uint32(n))
	return out
}

// DecodeCredit 解码 CREDIT payload。长度必须正好是 4 字节。
func DecodeCredit(payload []byte) (int, error) {
	if len(payload) != 4 {
		return 0, decodeErr("credit payload is %d bytes", len(payload))
	}
	return int(binary.LittleEndian.Uint32(payload)), nil
}

// EncodeResize 编码 RESIZE payload：u16 LE cols, u16 LE rows。
func EncodeResize(cols, rows int) ([]byte, error) {
	if cols < 0 || cols > 0xFFFF || rows < 0 || rows > 0xFFFF {
		return nil, decodeErr("resize out of range cols=%d rows=%d", cols, rows)
	}
	out := make([]byte, 4)
	binary.LittleEndian.PutUint16(out[0:2], uint16(cols))
	binary.LittleEndian.PutUint16(out[2:4], uint16(rows))
	return out, nil
}

// DecodeResize 解码 RESIZE payload。
func DecodeResize(payload []byte) (cols, rows int, err error) {
	if len(payload) != 4 {
		return 0, 0, decodeErr("resize payload is %d bytes", len(payload))
	}
	return int(binary.LittleEndian.Uint16(payload[0:2])), int(binary.LittleEndian.Uint16(payload[2:4])), nil
}

// EncodeFocus 编码 FOCUS payload：1 获焦，0 失焦。
func EncodeFocus(focused bool) []byte {
	if focused {
		return []byte{1}
	}
	return []byte{0}
}

// DecodeFocus 解码 FOCUS payload。
func DecodeFocus(payload []byte) (bool, error) {
	if len(payload) != 1 {
		return false, decodeErr("focus payload is %d bytes", len(payload))
	}
	switch payload[0] {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, decodeErr("focus payload value %d", payload[0])
	}
}

// CloseReasonPayload 是 core 在 CLOSE 帧里携带的 JSON reason。
// 字段与终端记录的 reason 一致：exited、killed、server_stop 等。
type CloseReasonPayload struct {
	Reason   string `json:"reason"`
	ExitCode *int   `json:"exit_code"`
	Signal   *int   `json:"signal"`
}

// KnownKind 报告该 kind 是否属于固定发行版 v0.1.23 的帧表。
func KnownKind(kind uint8) bool {
	switch kind {
	case KindData, KindCredit, KindClose, KindResize, KindFocus, KindFacts, KindAutomaticInput:
		return true
	default:
		return false
	}
}
