package managedssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// This file is the transport half: one local process and the two byte pipes the
// remote command travels on. Nothing here knows what a node is; everything here
// is about ending a process exactly once and never leaking its stderr.

// The two binaries this package runs. Both come from PATH unless a caller says
// otherwise; neither is ever assembled from a request.
const (
	defaultSSHBinary  = "ssh"
	defaultScanBinary = "ssh-keyscan"
)

// Process is one managed ssh client process: its two byte pipes, its exit and a
// count of what it wrote to stderr.
//
// The surface is this small on purpose. There is no method that runs a second
// command and none that carries a deadline: a blocked read or write can only be
// released by Close, which is exactly what the protocol client above assumes of
// an io.ReadWriteCloser.
type Process interface {
	// Read reads the process's stdout.
	io.Reader
	// Write writes the process's stdin.
	io.Writer
	// CloseStdin closes this end of stdin, which is what gives the remote
	// command its EOF. Calling it more than once is allowed.
	CloseStdin() error
	// Close ends the process now: it closes this end's pipes and makes it exit.
	// It does not reap it. Calling it more than once is allowed.
	Close() error
	// Wait reaps the process and reports how it ended. It is called once.
	Wait() error
	// Stderr reports how many bytes stderr took and, in this package's own
	// words, what that most likely means. It never returns the text: a remote
	// login can print anything on stderr, including a secret.
	Stderr() (int, string)
}

// Starter launches one managed ssh client from an argv this package built. It
// is the only place a process is ever started, and the seam a test replaces, so
// no test starts ssh, ssh-keyscan or a node.
type Starter func(argv []string) (Process, error)

// startProcess is the real starter: the OpenSSH client, with pipes this side
// owns so a close can never collide with what cmd.Wait does to its own pipes.
func startProcess(argv []string) (Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("managedssh: 空 argv")
	}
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
	// The client needs the operator's environment to reach an ssh-agent. It
	// reads no configuration file: -F is pinned to a device that is empty.
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW, errR, errW} {
			f.Close()
		}
		return nil, err
	}
	// The child holds its own copies now; closing ours is what makes EOF and a
	// blocked read visible on this side.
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

	inOnce  sync.Once
	once    sync.Once
	waitErr error
}

func (p *execProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *execProcess) Write(b []byte) (int, error) { return p.in.Write(b) }

// CloseStdin gives the client its EOF, which is what makes a remote command
// finish on its own.
func (p *execProcess) CloseStdin() error {
	var err error
	p.inOnce.Do(func() { err = p.in.Close() })
	return err
}

// Close closes this end's pipes and ends the client. It does not wait: the one
// Wait is the caller's.
func (p *execProcess) Close() error {
	_ = p.CloseStdin()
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

// stderrTailMax bounds what a failed command can make this process keep. The
// bytes are kept only to name a reason; they are never returned or logged.
const stderrTailMax = 2048

// stderrTail keeps the head of what a failed command wrote to stderr.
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

// stderrHints turns "the command did not work" into something a person can act
// on, in this package's own words. The remote text is never quoted.
var stderrHints = []struct {
	needle string
	hint   string
}{
	{"host key verification failed", "主机密钥未通过核验"},
	{"remote host identification has changed", "主机密钥与登记的不一致"},
	{"permission denied", "SSH 认证失败"},
	{"could not resolve hostname", "SSH 解析不了这个主机名"},
	{"connection refused", "SSH 连不上主机的端口"},
	{"connection timed out", "SSH 连不上主机"},
	{"no such file or directory", "节点上没有这个文件或命令"},
	{"command not found", "节点上没有这个命令"},
	{"not found", "节点上没有这个命令"},
	{"read-only file system", "节点上的文件系统是只读的"},
	{"no space left on device", "节点上的磁盘空间不足"},
}

func classifyStderr(text string) string {
	lower := strings.ToLower(text)
	for _, h := range stderrHints {
		if strings.Contains(lower, h.needle) {
			return h.hint
		}
	}
	return ""
}

// exitCoder is how a process reports its exit code, both for the real
// *exec.ExitError and for a test's fake exit.
type exitCoder interface{ ExitCode() int }

// describeExit says how a run ended, in this package's own words: the exit
// code, how much stderr there was and what it most likely meant.
func describeExit(err error, p Process) string {
	parts := []string{}
	var coder exitCoder
	if errors.As(err, &coder) {
		parts = append(parts, fmt.Sprintf("退出码 %d", coder.ExitCode()))
	}
	if p != nil {
		if n, hint := p.Stderr(); n > 0 || hint != "" {
			if n > 0 {
				parts = append(parts, fmt.Sprintf("stderr %d 字节", n))
			}
			if hint != "" {
				parts = append(parts, hint)
			}
		}
	}
	if len(parts) == 0 {
		return "远程命令已结束"
	}
	return strings.Join(parts, "，")
}

// procConn is the io.ReadWriteCloser the protocol client speaks over: the byte
// pipes of one managed `ssh … hc connect`.
//
// It carries no deadline, so a blocked read or write is released by closing.
// The close arrives from more than one goroutine at once — the handshake
// watchdog, the read loop and the caller — so it takes effect once, and the
// Wait inside it is the one and only Wait on that process.
type procConn struct {
	p Process

	once    sync.Once
	waitErr error
}

func (c *procConn) Read(b []byte) (int, error)  { return c.p.Read(b) }
func (c *procConn) Write(b []byte) (int, error) { return c.p.Write(b) }

func (c *procConn) Close() error {
	c.once.Do(func() {
		// The pipes first: a blocked read returns and the far end sees its
		// stdin end, which is what makes ssh finish on its own.
		_ = c.p.Close()
		c.waitErr = c.p.Wait()
	})
	return nil
}

// stderr reports the same digest the process does, for a failed connection.
func (c *procConn) stderr() (int, string) { return c.p.Stderr() }

// errOutputTooLarge means the command wrote more than the caller allowed. It is
// an answer, not a flaky link: nothing that follows could be trusted anyway.
var errOutputTooLarge = errors.New("managedssh: 命令输出超过上限")

// readBounded reads r to EOF but never keeps more than limit bytes. A reader
// that keeps going past the limit ends the read here: the caller kills the
// process and reports an answer instead of growing a buffer without bound.
func readBounded(r io.Reader, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = defaultOutputLimit
	}
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			if buf.Len()+n > limit {
				return buf.Bytes(), errOutputTooLarge
			}
			buf.Write(chunk[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf.Bytes(), nil
			}
			return buf.Bytes(), err
		}
	}
}

// defaultOutputLimit bounds what one managed command may print.
const defaultOutputLimit = 4 << 20

// defaultRunTimeout bounds one managed ssh command that was given no deadline of
// its own.
//
// Every command this package runs is short: a version, a platform, an inventory,
// one answer. A caller that forgot to bound the call would otherwise hold the
// node's lock — and the request it belongs to — for as long as the far end kept
// the pipe open, and nothing on this side would end it. Ten minutes is far more
// than any of those commands needs and still finite.
//
// This is not the hc session. A persistent connection is opened by DialHC, which
// runs no command to completion and is bounded by its own handshake context, so
// nothing here ever ends it.
const defaultRunTimeout = 10 * time.Minute

// WithRunTimeout replaces the bound above. Zero keeps the default. It is the
// seam a test uses to watch the bound take effect without waiting ten minutes.
func (m *Manager) WithRunTimeout(d time.Duration) *Manager {
	if m == nil {
		return m
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runTimeout = d
	return m
}

// runTimeoutOrDefault is the bound one command gets when the caller set none.
func (m *Manager) runTimeoutOrDefault() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runTimeout > 0 {
		return m.runTimeout
	}
	return defaultRunTimeout
}

// runOne runs one fixed argv command to completion: it writes stdin (when there
// is any), reads stdout up to limit, waits for the exit and reports.
//
// ctx bounds the whole call: a command still running when ctx ends is killed,
// so no managed call can hang the control service. A caller that gave no
// deadline at all gets defaultRunTimeout, which ends the command the same way
// and still respects the parent being cancelled. A run that ended because ctx
// ended says so rather than reporting the kill as the remote's answer.
func (m *Manager) runOne(ctx context.Context, argv []string, stdin io.Reader, limit int) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("managedssh: 空 argv")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("managedssh: 调用之前就已取消: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.runTimeoutOrDefault())
		defer cancel()
	}
	starter := m.starterFunc()
	p, err := starter(argv)
	if err != nil {
		return nil, fmt.Errorf("managedssh: 无法启动 %s: %w", argv[0], err)
	}

	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(done) }) }
	defer stop()
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			_ = p.Close()
		}
	}()

	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		if stdin != nil {
			_, _ = io.Copy(p, stdin)
		}
		_ = p.CloseStdin()
	}()

	out, readErr := readBounded(p, limit)
	if errors.Is(readErr, errOutputTooLarge) {
		_ = p.Close()
		_ = p.Wait()
		<-wrote
		return nil, fmt.Errorf("managedssh: 远程命令输出超过 %d 字节上限", limit)
	}
	waitErr := p.Wait()
	<-wrote

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("managedssh: 远端调用被取消: %w", err)
	}
	if waitErr != nil {
		return nil, fmt.Errorf("managedssh: 远程命令失败（%s）: %w", describeExit(waitErr, p), waitErr)
	}
	return out, nil
}

// starterFunc returns the current starter, so a manager whose seam was replaced
// while another goroutine dials still sees one consistent value.
func (m *Manager) starterFunc() Starter {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.starter == nil {
		return startProcess
	}
	return m.starter
}

// bin returns the ssh binary and the key scan binary this manager was given.
func (m *Manager) bins() (ssh, keyscan string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ssh, keyscan = m.binary, m.scanBinary
	if ssh == "" {
		ssh = defaultSSHBinary
	}
	if keyscan == "" {
		keyscan = defaultScanBinary
	}
	return ssh, keyscan
}
