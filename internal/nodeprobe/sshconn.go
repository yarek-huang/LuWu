package nodeprobe

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// This file is the transport half of the SSH adapter: one local process and the
// two byte pipes the pinned protocol travels on. Nothing here knows what a node
// is; everything here is about ending a process exactly once.

// Process is one connection attempt's local process: its two byte pipes, its
// exit, and a count of what it wrote to stderr.
//
// The surface is deliberately this small. There is no method that runs a
// command, none that sends a keystroke and no deadline: a blocked read or write
// can only be released by Close, which is exactly what hc0123 assumes of an
// io.ReadWriteCloser.
type Process interface {
	io.ReadWriter
	// Close ends the process: it closes this end's pipes and makes it exit.
	// Calling it more than once is allowed.
	Close() error
	// Wait reaps the process and reports how it ended. It must be called at
	// most once.
	Wait() error
	// Stderr reports how many bytes stderr took and, in this package's own
	// words, what that most likely means. It never returns the text: a remote
	// login can print anything on stderr, including secrets.
	Stderr() (int, string)
}

// startProcess launches one process from an already built argv. It is the only
// place in this package a process is ever started, and the seam a test replaces
// with a fake one, so no test runs a real ssh, hc or node.
type startProcess func(argv []string) (Process, error)

// sshConn is the transport hc0123 speaks the pinned protocol over: the byte
// pipes of one `ssh … hc connect`.
//
// It carries no deadline, so a blocked read or write is released by closing.
// The close arrives from more than one goroutine at once — the handshake
// watchdog, the read loop and the caller — so it takes effect once, and the
// Wait inside it is the one and only Wait on that process.
type sshConn struct {
	p       Process
	once    sync.Once
	waitErr error
}

func (c *sshConn) Read(b []byte) (int, error)  { return c.p.Read(b) }
func (c *sshConn) Write(b []byte) (int, error) { return c.p.Write(b) }

// Close ends and reclaims the connection. A second call does nothing at all:
// no second pipe close, no second Wait.
func (c *sshConn) Close() error {
	c.once.Do(func() {
		// The pipes first: a blocked read here returns, and the far end sees
		// its stdin end, which is what makes `ssh` finish on its own.
		_ = c.p.Close()
		// Then the one Wait.
		c.waitErr = c.p.Wait()
	})
	return nil
}

// diagnosis says why a connection failed, in this package's own words: the exit
// code, how much stderr there was and what it most likely meant. No stderr text
// is quoted.
func (c *sshConn) diagnosis() string {
	parts := []string{}
	if code, ok := exitCodeOf(c.waitErr); ok {
		parts = append(parts, fmt.Sprintf("退出码 %d", code))
	}
	n, hint := c.p.Stderr()
	if n > 0 {
		parts = append(parts, fmt.Sprintf("stderr %d 字节", n))
	}
	if hint != "" {
		parts = append(parts, hint)
	}
	if len(parts) == 0 {
		return "连接已结束"
	}
	return strings.Join(parts, "，")
}

// definitive reports whether ssh's own account of why it ended is an answer
// rather than a flaky link: a host key it will not accept, a login it cannot
// make, an alias it does not know, a node without hc. Another attempt would be
// told the same thing, so the caller must not make one.
func (c *sshConn) definitive() bool {
	_, hint := c.p.Stderr()
	return isDefinitiveHint(hint)
}

// exitCoder is how a process reports its exit code, both for the real
// *exec.ExitError and for a test's fake exit.
type exitCoder interface{ ExitCode() int }

func exitCodeOf(err error) (int, bool) {
	var e exitCoder
	if !errors.As(err, &e) {
		return 0, false
	}
	return e.ExitCode(), true
}

// startOpenSSH starts the OpenSSH client on a pinned argv.
//
// It does not use exec.CommandContext: this connection's lifetime is the
// session's own, not the handshake's. The caller cancels the handshake context
// as soon as the handshake has an answer, so a process tied to that context
// would have a long session killed by the handshake it already finished. Close
// is what ends this process.
func startOpenSSH(argv []string) (Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("nodeprobe: 空 argv")
	}
	// The pipes are ours, not the command's: we decide when each end closes,
	// so a close can never collide with what cmd.Wait does to its own pipes.
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return nil, err
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	// The client needs the operator's own environment to find an agent and a
	// key. This package reads no configuration: ssh reads its own.
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW, errR, errW} {
			f.Close()
		}
		return nil, err
	}
	// The child holds its own copies of these three now, so closing ours is
	// what makes EOF, a blocked read and the exit visible on this side.
	inR.Close()
	outW.Close()
	errW.Close()

	p := &execProcess{cmd: cmd, in: inW, out: outR, errR: errR, tail: &stderrTail{}}
	go p.drain()
	return p, nil
}

// execProcess is one started OpenSSH client.
type execProcess struct {
	cmd  *exec.Cmd
	in   *os.File // we write; the client's stdin
	out  *os.File // we read; the client's stdout
	errR *os.File // the client's stderr, drained into the tail
	tail *stderrTail

	once    sync.Once
	waitErr error
}

func (p *execProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *execProcess) Write(b []byte) (int, error) { return p.in.Write(b) }

// Close closes this end's pipes and ends the client. It does not wait: the single
// Wait is the caller's, through sshConn.
func (p *execProcess) Close() error {
	_ = p.in.Close()
	_ = p.out.Close()
	_ = p.errR.Close()
	if p.cmd.Process != nil {
		// A client already wedged on a link that stopped answering has nothing
		// left to tidy up locally, so it gets no chance to ignore a signal.
		_ = p.cmd.Process.Kill()
	}
	return nil
}

func (p *execProcess) Wait() error {
	p.once.Do(func() { p.waitErr = p.cmd.Wait() })
	return p.waitErr
}

func (p *execProcess) Stderr() (int, string) { return p.tail.digest() }

// drain empties stderr into the bounded tail. Closing errR ends it.
func (p *execProcess) drain() {
	buf := make([]byte, 4096)
	for {
		n, err := p.errR.Read(buf)
		if n > 0 {
			p.tail.write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// stderrTailMax bounds what a failed connection can make this process keep. The
// bytes are kept only to name a reason; they are never returned or logged.
const stderrTailMax = 2048

// stderrTail keeps the head of what a failed connection wrote to stderr.
type stderrTail struct {
	mu   sync.Mutex
	buf  []byte
	size int
}

func (t *stderrTail) write(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.size += len(p)
	if room := stderrTailMax - len(t.buf); room > 0 {
		t.buf = append(t.buf, p[:min(room, len(p))]...)
	}
}

// digest reports the size and the most likely reason, never the text.
func (t *stderrTail) digest() (int, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.size, classifyStderr(string(t.buf))
}

// stderrHints maps a few well known OpenSSH diagnostics onto this package's own
// wording. The point is to turn "the connection did not come up" into something
// a person can act on, not to paraphrase whatever the remote side printed.
//
// definitive marks the ones that are an answer rather than a symptom of a
// flaky link: a host key ssh will not accept, a login it cannot make, an alias
// it does not know, a node with no hc on it. Asking again would be told the
// same thing, so these are never retried. A refused or timed out connection is
// left out of that set: a link coming back is exactly what another attempt is
// for.
var stderrHints = []struct {
	needle     string
	hint       string
	definitive bool
}{
	{"host key verification failed", "主机密钥未通过核验", true},
	{"remote host identification has changed", "主机密钥与已记录的不一致", true},
	{"permission denied", "SSH 认证失败", true},
	{"could not resolve hostname", "SSH 不认识这个主机别名", true},
	{"connection refused", "SSH 连不上主机的端口", false},
	{"connection timed out", "SSH 连不上主机", false},
	{"hc: command not found", "节点上没有 hc", true},
	{"command not found: hc", "节点上没有 hc", true},
	{"hc: not found", "节点上没有 hc", true},
}

func classifyStderr(text string) string {
	hint, _ := classifyStderrReason(text)
	return hint
}

// classifyStderrReason reports both this package's own wording and whether that
// wording is an answer.
func classifyStderrReason(text string) (hint string, definitive bool) {
	lower := strings.ToLower(text)
	for _, h := range stderrHints {
		if strings.Contains(lower, h.needle) {
			return h.hint, h.definitive
		}
	}
	return "", false
}

// isDefinitiveHint reports whether one of this package's own reasons is an
// answer. It is what lets the transport half tell the governance half that
// asking again is pointless without handing over any stderr text.
func isDefinitiveHint(hint string) bool {
	if hint == "" {
		return false
	}
	for _, h := range stderrHints {
		if h.hint == hint {
			return h.definitive
		}
	}
	return false
}
