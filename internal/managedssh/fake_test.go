package managedssh

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// digestOf is the sha256 a staged package's own .sha256 file carries.
func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// The fake transport below is the whole of what these tests may start: no ssh,
// no ssh-keyscan and no node. Every argv is recorded so a test can assert what
// the manager was willing to run, and every answer is scripted.

// fakeSSH records the argv of every process and answers from a handler.
type fakeSSH struct {
	mu      sync.Mutex
	argvs   [][]string
	handler func(argv []string) (Process, error)
}

func (f *fakeSSH) starter() Starter {
	return func(argv []string) (Process, error) {
		f.mu.Lock()
		f.argvs = append(f.argvs, append([]string(nil), argv...))
		handler := f.handler
		f.mu.Unlock()
		if handler == nil {
			return nil, fmt.Errorf("fake ssh: 没有为 %q 安排应答", argv[len(argv)-1])
		}
		return handler(argv)
	}
}

// calls returns every argv in the order it was started.
func (f *fakeSSH) calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.argvs...)
}

// last returns the last argv started.
func (f *fakeSSH) last() []string {
	calls := f.calls()
	if len(calls) == 0 {
		return nil
	}
	return calls[len(calls)-1]
}

// remotes returns the remote command of every call, which is the last element
// of each argv.
func (f *fakeSSH) remotes() []string {
	out := []string{}
	for _, argv := range f.calls() {
		if len(argv) > 0 {
			out = append(out, argv[len(argv)-1])
		}
	}
	return out
}

// scriptProc is a fake ssh process with scripted stdout and exit.
//
// A process made with newScriptAfterEOF answers only once its stdin has ended,
// which is what a remote command that reads a payload does: the digest it prints
// is the digest of what it actually received.
type scriptProc struct {
	mu       sync.Mutex
	stdin    bytes.Buffer
	stdinEOF bool
	out      *bytes.Reader
	onEOF    func(input string) string
	ready    chan struct{}
	readyDo  sync.Once
	exitErr  error
	stderrN  int
	stderrH  string
	closed   bool
	waited   int
}

func newScriptProc(stdout string, exitErr error) *scriptProc {
	p := &scriptProc{out: bytes.NewReader([]byte(stdout)), exitErr: exitErr, ready: make(chan struct{})}
	p.readyDo.Do(func() { close(p.ready) })
	return p
}

// newScriptAfterEOF makes a process whose stdout is a function of the stdin it
// received, produced the moment that stdin ends.
func newScriptAfterEOF(onEOF func(input string) string) *scriptProc {
	return &scriptProc{onEOF: onEOF, ready: make(chan struct{})}
}

func (p *scriptProc) Read(b []byte) (int, error) {
	<-p.ready
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out == nil {
		return 0, io.EOF
	}
	return p.out.Read(b)
}

func (p *scriptProc) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdin.Write(b)
}

func (p *scriptProc) CloseStdin() error {
	p.mu.Lock()
	already := p.stdinEOF
	p.stdinEOF = true
	input := p.stdin.String()
	onEOF := p.onEOF
	if !already && onEOF != nil {
		p.out = bytes.NewReader([]byte(onEOF(input)))
	}
	p.mu.Unlock()
	if !already && onEOF != nil {
		p.readyDo.Do(func() { close(p.ready) })
	}
	return nil
}

func (p *scriptProc) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	// A reader waiting for output that will now never come is released.
	p.readyDo.Do(func() { close(p.ready) })
	return nil
}

func (p *scriptProc) Wait() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waited++
	return p.exitErr
}

func (p *scriptProc) Stderr() (int, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderrN, p.stderrH
}

// input is what was written to this process's stdin.
func (p *scriptProc) input() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdin.String()
}

// connProc is a fake ssh process whose pipes are one end of an in-memory
// connection: it is what a protocol client can handshake over.
type connProc struct {
	conn net.Conn
	mu   sync.Mutex
}

func (p *connProc) Read(b []byte) (int, error)  { return p.conn.Read(b) }
func (p *connProc) Write(b []byte) (int, error) { return p.conn.Write(b) }
func (p *connProc) CloseStdin() error           { return nil }
func (p *connProc) Close() error                { return p.conn.Close() }
func (p *connProc) Wait() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return nil
}
func (p *connProc) Stderr() (int, string) { return 0, "" }

// blockingProc never answers until it is closed: it is how a test reproduces a
// node that stopped answering, and it reports to the channel once it is closed.
type blockingProc struct {
	once   sync.Once
	closed chan struct{}
	said   chan struct{}
}

func newBlockingProc(said chan struct{}) *blockingProc {
	return &blockingProc{closed: make(chan struct{}), said: said}
}

// Read blocks until the process is closed, then reports EOF.
func (p *blockingProc) Read([]byte) (int, error) {
	// The first read is the signal that the call really reached the process.
	p.once.Do(func() { close(p.said) })
	<-p.closed
	return 0, io.EOF
}

func (p *blockingProc) Write(b []byte) (int, error) { return len(b), nil }
func (p *blockingProc) CloseStdin() error           { return nil }
func (p *blockingProc) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return nil
}

func (p *blockingProc) Wait() error {
	<-p.closed
	return errors.New("exit status 255")
}

func (p *blockingProc) Stderr() (int, string) { return 0, "" }

// testManager builds a manager over a temporary directory with the fake
// transport installed.
func testManager(t *testing.T) (*Manager, *fakeSSH, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := New(dir)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	fake := &fakeSSH{}
	m.WithStarter(fake.starter())
	return m, fake, dir
}

// testHostKey is one valid ssh-ed25519 host key line, with a base64 body that
// decodes. It is a test literal: nothing in this build ever pins it.
const testHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOq4y5oJm1WJ0mGZ5D5v3G2B6uS0Q6M3rV0d8pWcQhLk"

// otherHostKey is a second, different key of the same algorithm.
const otherHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// testProfile is one complete managed profile for a node that does not exist.
func testProfile(nodeID, ref, host string) Profile {
	return Profile{
		NodeID:        nodeID,
		ConnectionRef: ref,
		Host:          host,
		User:          "deploy",
		CredentialRef: "agent",
		HostKey:       testHostKey,
		Root:          "/srv/luwu",
		Port:          2222,
	}
}

// writeKey stages one private key file under DIR/keys with the permissions an
// operator's key is supposed to have.
func writeKey(t *testing.T, dir, name string, perm os.FileMode) string {
	t.Helper()
	keys := filepath.Join(dir, KeysDir)
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	path := filepath.Join(keys, name)
	if err := os.WriteFile(path, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"), perm); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod key: %v", err)
	}
	return path
}

// writePackage stages one node agent package with its own digest file.
func writePackage(t *testing.T, dir, platform string, body []byte) string {
	t.Helper()
	pkgDir := filepath.Join(dir, PackagesDir, platform)
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatalf("mkdir package dir: %v", err)
	}
	path := filepath.Join(pkgDir, NodeAgentName)
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatalf("write package: %v", err)
	}
	digest := digestOf(body)
	if err := os.WriteFile(path+CheckSuffix, []byte(digest+"  "+NodeAgentName+"\n"), 0o600); err != nil {
		t.Fatalf("write checksum: %v", err)
	}
	return digest
}

// resolved is a path with its symbolic links resolved. The managed directory is
// checked physically, so on a machine where the temporary directory is a link
// (/tmp on macOS) the expectation has to be resolved the same way.
func resolved(t *testing.T, path string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %q: %v", path, err)
	}
	return out
}

// optionValue returns the value of one -o option in an argv, and whether it is
// there.
func optionValue(argv []string, name string) (string, bool) {
	prefix := name + "="
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] != "-o" {
			continue
		}
		if strings.HasPrefix(argv[i+1], prefix) {
			return strings.Trim(strings.TrimPrefix(argv[i+1], prefix), `"`), true
		}
	}
	return "", false
}

// hasOption reports whether an argv carries -o name=value, comparing the value
// after unquoting.
func hasOption(argv []string, name, want string) bool {
	got, ok := optionValue(argv, name)
	return ok && got == want
}

// hasFlag reports whether one bare flag appears in an argv.
func hasFlag(argv []string, flag string) bool {
	for _, a := range argv {
		if a == flag {
			return true
		}
	}
	return false
}

// indexOf returns the position of one element, or -1.
func indexOf(argv []string, want string) int {
	for i, a := range argv {
		if a == want {
			return i
		}
	}
	return -1
}
