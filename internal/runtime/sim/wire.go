package sim

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
)

// 帧格式按固定发行版 v0.1.23：channel u32 LE | kind u8 | len u32 LE | payload。
// 这里独立实现一份，而不是复用被测包的编解码器，这样编解码测试才有意义。
const (
	frameHeaderLen = 9
	maxPayload     = 16 * 1024 * 1024
)

const (
	kindData           = 0
	kindCredit         = 1
	kindClose          = 2
	kindResize         = 3
	kindFocus          = 4
	kindFacts          = 5
	kindAutomaticInput = 6
)

type wireFrame struct {
	channel uint32
	kind    uint8
	payload []byte
}

// wireConn 是模拟 core 一侧的连接。写操作由一个互斥量串行化：
// JSON-RPC 回复与流数据可能来自不同 goroutine。
type wireConn struct {
	nc net_Conn
	br *bufio.Reader

	wmu  sync.Mutex
	cond *sync.Cond

	smu       sync.Mutex
	framed    bool
	streams   map[uint32]*simStream
	closed    bool
	closeOnce sync.Once
}

// net_Conn 是测试用连接接口，避免把 net.Conn 的完整面暴露给模拟端。
type net_Conn interface {
	io.Reader
	io.Writer
	io.Closer
}

func newWireConn(nc net_Conn) *wireConn {
	c := &wireConn{nc: nc, br: bufio.NewReaderSize(nc, 32*1024), streams: map[uint32]*simStream{}}
	c.cond = sync.NewCond(&c.wmu)
	return c
}

func readWireFrame(r io.Reader) (wireFrame, error) {
	var hdr [frameHeaderLen]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return wireFrame{}, err
	}
	f := wireFrame{
		channel: binary.LittleEndian.Uint32(hdr[0:4]),
		kind:    hdr[4],
	}
	n := binary.LittleEndian.Uint32(hdr[5:9])
	if int(n) > maxPayload {
		return wireFrame{}, errors.New("sim: frame too large")
	}
	if n > 0 {
		f.payload = make([]byte, n)
		if _, err := io.ReadFull(r, f.payload); err != nil {
			return wireFrame{}, err
		}
	}
	return f, nil
}

func writeWireFrame(w io.Writer, f wireFrame) error {
	if len(f.payload) > maxPayload {
		return errors.New("sim: frame too large")
	}
	buf := make([]byte, frameHeaderLen+len(f.payload))
	binary.LittleEndian.PutUint32(buf[0:4], f.channel)
	buf[4] = f.kind
	binary.LittleEndian.PutUint32(buf[5:9], uint32(len(f.payload)))
	copy(buf[frameHeaderLen:], f.payload)
	_, err := w.Write(buf)
	return err
}

// writePlain 在 plain 模式写一行 JSON。
func (c *wireConn) writePlain(line []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.nc.Write(append(line, '\n'))
	return err
}

// writeFrame 在 framed 模式写一帧。
func (c *wireConn) writeFrame(f wireFrame) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeWireFrame(c.nc, f)
}

// sendFrame 按当前模式写帧：plain 模式不支持流通道。
func (c *wireConn) sendFrame(f wireFrame) error {
	c.smu.Lock()
	framed := c.framed
	closed := c.closed
	c.smu.Unlock()
	if closed {
		return errors.New("sim: connection closed")
	}
	if !framed {
		return errors.New("sim: stream frame requires framed mode")
	}
	return c.writeFrame(f)
}

func (c *wireConn) close() {
	c.closeOnce.Do(func() {
		c.smu.Lock()
		c.closed = true
		c.smu.Unlock()
		_ = c.nc.Close()
	})
}

// simStream 是模拟 core 的一条流通道。
type simStream struct {
	ch     uint32
	conn   *wireConn
	credit int
	behind int
	// pending 是已经生成但受 credit 限制尚未发出的字节。
	pending []byte
	closed  bool
	// repaints 记录了多少次以重绘代替积压。
	repaints int
	// sent 是已发出的总字节数。
	sent int
	mu   sync.Mutex
}

func newSimStream(ch uint32, conn *wireConn) *simStream {
	return &simStream{ch: ch, conn: conn, credit: 256 * 1024}
}

// push 追加要发给 viewer 的字节，并在 credit 允许范围内立刻发出。
func (s *simStream) push(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = append(s.pending, p...)
	if len(s.pending) > 4*1024*1024 {
		// viewer 落后超过 4 MiB：以新屏重绘代替积压（原始输出不保证无损）。
		s.pending = nil
		s.repaints++
		_ = s.conn.sendFrame(wireFrame{channel: s.ch, kind: kindData,
			payload: []byte("\x1b[2J\x1b[H")})
		return
	}
	s.flushLocked()
}

// flushLocked 在 credit 内发送待发字节。credit 不足时停下等待 CREDIT。
func (s *simStream) flushLocked() {
	for s.credit > 0 && len(s.pending) > 0 {
		n := len(s.pending)
		if n > s.credit {
			n = s.credit
		}
		if n > maxPayload {
			n = maxPayload
		}
		chunk := append([]byte(nil), s.pending[:n]...)
		s.pending = s.pending[n:]
		if err := s.conn.sendFrame(wireFrame{channel: s.ch, kind: kindData, payload: chunk}); err != nil {
			return
		}
		s.credit -= n
		s.behind += n
		s.sent += n
	}
}

// give 收到 viewer 的 CREDIT：额度增加并继续发送。
func (s *simStream) give(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credit += n
	s.behind -= n
	if s.behind < 0 {
		s.behind = 0
	}
	s.flushLocked()
}

func (s *simStream) closeWith(reason string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.conn.sendFrame(wireFrame{channel: s.ch, kind: kindClose, payload: []byte(reason)})
}

func (s *simStream) stats() (sent, pending, repaints int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent, len(s.pending), s.repaints
}

// sortedKeys 返回排序后的 map 键，保证 JSON 行稳定。
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var errConnClosed = fmt.Errorf("sim: connection closed")
