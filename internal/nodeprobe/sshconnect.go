package nodeprobe

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// This file is the opt in real transport of a node: an OpenSSH client carrying
// the pinned release's own `hc connect` byte bridge.
//
// The contract is the fixed release's, not an invented one. `hc connect` says of
// itself "Speak the protocol over stdin/stdout (`ssh box hc connect`)", and it
// copies bytes between its stdin/stdout and the core unchanged, plain or framed.
// That makes three demands this adapter cannot leave to the operator: no remote
// PTY (a terminal, not a byte channel), nobody to answer a question (no
// password, passphrase or host key prompt), and nothing printed to stdout by the
// remote login. The same release's machine documentation says of a custom
// connection command that it must carry stdin and stdout unchanged, ask no
// questions and request no remote PTY. The pinned argv below is those demands.
//
// Off by default: nothing in this build constructs this type, so
// control.Config.NodeProbe stays empty and no node is dialled. Even when it is
// wired, only a target that was explicitly bound here is ever dialled.
//
// It is not a copy of anything: the shape (a pre-authorised alias, a fixed argv,
// one lifetime for the connection) follows LuWu's own plan, and both upstream
// repositories were read for their contracts only.

// SSHTarget is one pre-authorised node entry point: an SSH host alias and the hc
// session to reach there. The adapter builds its argv from these two fields and
// accepts no command, argument, path or port from anywhere else.
type SSHTarget struct {
	// HostAlias is a Host name from the operator's own SSH configuration. It is
	// a binding an operator registers, never a string taken from a request,
	// a browser or a connection reference.
	HostAlias string
	// Session is the hc session on the node (`hc connect --session`). Empty
	// means that node's default session.
	Session string
}

// The only two shapes these fields may take. ssh joins the remote command into
// one line for the remote login shell, so both values must be too narrow to read
// as an option, a separator or another command. A host alias may carry neither
// `@` nor `:`, so a binding cannot quietly name another user or another port.
var (
	sshAliasPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	sshSessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// Pinned defaults. Attempts covers the read-only connect and handshake only.
const (
	defaultSSHAttempts   = 3
	defaultSSHBackoff    = 500 * time.Millisecond
	defaultSSHMaxBackoff = 4 * time.Second
)

// errStartFailed means this side did not even get a process going: it is not a
// flaky link, and trying again would not make it start.
var errStartFailed = errors.New("nodeprobe: SSH 客户端没起来")

// SSHOptions tunes the adapter. The zero value is the pinned default, and with
// no binding registered it dials nothing at all.
type SSHOptions struct {
	// Binary is the OpenSSH client. Empty means the `ssh` on PATH.
	Binary string
	// Attempts bounds how many times the read-only connect and handshake may be
	// tried for one observation. Zero takes the default.
	Attempts int
	// Backoff is the wait before the second attempt; it doubles, up to
	// MaxBackoff. Zero takes the default.
	Backoff time.Duration
	// MaxBackoff bounds that wait. Zero takes the default.
	MaxBackoff time.Duration
	// Start launches the process. Left nil it is the real OpenSSH client; a
	// test replaces it so no test starts ssh, hc or a node.
	Start startProcess
}

// SSHConnect observes a node through an OpenSSH client and the pinned runtime's
// own `hc connect`. It is a Probe, so an operator can wire it in place of the
// default, but only after binding the entry points they mean to use.
type SSHConnect struct {
	opts SSHOptions

	mu       sync.Mutex
	bindings map[string]SSHTarget
	epoch    int64
}

var _ Probe = (*SSHConnect)(nil)

// NewSSHConnect builds an adapter with no bindings: it refuses every connection
// reference and starts no process until an operator binds one.
func NewSSHConnect(opts SSHOptions) *SSHConnect {
	return &SSHConnect{opts: opts, bindings: map[string]SSHTarget{}}
}

// Bind pre-authorises one node entry point. A reference bound here is the only
// way that entry point is ever dialled, and the target must be a plain host
// alias: anything that could read as a command, an option, another user or
// another port is refused, and no binding is recorded.
func (s *SSHConnect) Bind(connectionRef string, target SSHTarget) error {
	if connectionRef == "" {
		return errors.New("nodeprobe: 连接引用不能为空")
	}
	if !sshAliasPattern.MatchString(target.HostAlias) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的 SSH 主机别名", target.HostAlias)
	}
	if target.Session != "" && !sshSessionPattern.MatchString(target.Session) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的 hc 会话名", target.Session)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings[connectionRef] = target
	return nil
}

// target returns the pre-authorised binding of one reference. An unknown
// reference is not a failed observation: nothing was ever authorised there.
func (s *SSHConnect) target(connectionRef string) (SSHTarget, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.bindings[connectionRef]
	return t, ok
}

// sshArgv builds the one argv this adapter will ever run.
//
// Every element is a constant of this file except the host alias and the session
// name, both already checked against their pattern. Each pinned option answers a
// requirement of the plan:
//
//	-T                          a byte channel, not a terminal
//	BatchMode=yes               no person: no password, passphrase or key prompt
//	StrictHostKeyChecking=yes   an unknown or changed host key fails, never prompts
//	LogLevel=ERROR              the client says less, on a stream we do not quote
//	ConnectTimeout / ServerAlive  a dead link is noticed by ssh itself, which then
//	                            exits; that exit is the disconnect hc0123 sees
//	ForwardAgent/X11=no         no forwarding of the operator's credentials
//	ClearAllForwardings=yes     no -L/-R/-D, not even from the config: no local port
//	PermitLocalCommand=no       no local command from the config
//	Tunnel=no                   no tunnel device
//	ControlMaster/Path=no/none  this connection's lifetime is its own, not a
//	                            shared master's
func sshArgv(binary string, target SSHTarget) []string {
	argv := []string{
		binary,
		"-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "Tunnel=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		target.HostAlias,
		"hc", "connect",
	}
	if target.Session != "" {
		argv = append(argv, "--session", target.Session)
	}
	return argv
}

// Dial performs the pinned handshake over one pre-authorised entry point and
// returns the live connection.
//
// The returned connection does not hang on ctx. ctx bounds this connect and this
// handshake; once the handshake has an answer, cancelling ctx ends nothing,
// because a session's lifetime is its own and not the handshake's. Close ends it.
//
// Only the handshake is ever retried, and it reads: this type has no method that
// dispatches a run, sends input or kills a terminal, so a retry here can only
// repeat a hello. A refusal or a generation mismatch is the node's answer, not a
// symptom of a flaky link: it is not retried.
func (s *SSHConnect) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	snap := runtime.CapabilitySnapshot{Node: node}
	target, ok := s.target(connectionRef)
	if !ok {
		return nil, snap, fmt.Errorf("%w: %s 不是已预授权的 SSH 入口", ErrUnavailable, connectionRef)
	}
	if err := ctx.Err(); err != nil {
		// Cancelled before we even start: no process, no retry.
		return nil, snap, fmt.Errorf("%w: %s: %w", ErrUnavailable, connectionRef, err)
	}

	wait := s.backoff()
	var last error
	for attempt := 1; attempt <= s.attempts(); attempt++ {
		if attempt > 1 {
			if err := sleep(ctx, wait); err != nil {
				return nil, snap, fmt.Errorf("%w: %s: 重试前的等待被取消: %w", ErrUnavailable, connectionRef, err)
			}
			if wait *= 2; wait > s.maxBackoff() {
				wait = s.maxBackoff()
			}
		}
		client, observed, err := s.attempt(ctx, target, node)
		snap = observed
		if err == nil {
			return client, snap, nil
		}
		last = err
		if !retryable(ctx, err, snap) {
			return nil, snap, err
		}
	}
	return nil, snap, last
}

// attempt tries once: start the process and finish the pinned handshake on its
// byte pipes. On the way out the connection is either handed over (success) or
// already closed and reclaimed.
func (s *SSHConnect) attempt(ctx context.Context, target SSHTarget, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	p, err := s.start(sshArgv(s.binary(), target))
	if err != nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, fmt.Errorf("%w: %w", errStartFailed, err)
	}
	conn := &sshConn{p: p}
	client, snap, dialErr := hc0123.Dial(ctx, node, conn)
	if dialErr == nil {
		return client, snap, nil
	}
	// The handshake has no answer, was refused, or the caller gave up: this
	// connection is of no further use. hc0123 may already have closed it (its
	// watchdog, or its read loop), and sshConn closes once either way.
	_ = conn.Close()
	return nil, snap, fmt.Errorf("nodeprobe: %s 建连失败（%s）: %w", target.HostAlias, conn.diagnosis(), dialErr)
}

// retryable says whether a failed read-only connect may be tried again.
func retryable(ctx context.Context, err error, snap runtime.CapabilitySnapshot) bool {
	if ctx.Err() != nil || errors.Is(err, errStartFailed) {
		return false
	}
	if runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		return false
	}
	// A rejection is a decision the node already made: asking again would only
	// get the same answer out of it.
	return snap.Report.Decision != runtime.Rejected
}

// Observe looks at a node through a pre-authorised entry point.
//
// It reads: a handshake and one server.status, no dispatch and no input. The
// connection is closed and reclaimed as soon as the observation is done — an
// observation is a visit, not a session.
func (s *SSHConnect) Observe(ctx context.Context, req Request) (Observation, error) {
	s.mu.Lock()
	s.epoch++
	epoch := fmt.Sprintf("ssh-epoch-%d", s.epoch)
	s.mu.Unlock()

	client, snap, err := s.Dial(ctx, req.ConnectionRef, runtime.NodeID(req.NodeID))
	if err != nil {
		return Observation{}, err
	}
	defer client.Close()

	obs := Observation{
		ConnectionRef:   req.ConnectionRef,
		ConnectionEpoch: epoch,
		Generation:      int64(snap.Hello.Generation),
		Version:         snap.Hello.Version,
		Methods:         append([]string(nil), snap.Hello.Methods...),
		Features:        append([]string(nil), snap.Hello.Features...),
		SchemaDigest:    snap.SchemaDigest,
		SchemaMatches:   snap.SchemaDigestMatches,
		Decision:        string(snap.Report.Decision),
		Missing:         append([]string(nil), snap.Report.MissingMethods...),
		Degradations:    append([]string(nil), snap.Report.Degradations...),
		ObservedAt:      time.Now(),
	}
	// The runtime instance identity is a node side fact: a handshake alone does
	// not identify the process behind it.
	if id, idErr := client.NodeIdentity(ctx); idErr == nil && id.Complete() {
		obs.RuntimeInstanceRef = fmt.Sprintf("%s#%d", id.CoreID, id.CorePid)
		obs.IdentityConfirmed = true
	}
	obs.Result = "pass"
	if obs.Decision == string(runtime.Rejected) {
		obs.Result = "blocked"
	}
	if !obs.IdentityConfirmed {
		obs.Result = "unknown"
	}
	return obs, nil
}

// sleep waits d and can be cancelled, which is what makes the backoff a bound
// on the work rather than a promise to keep trying.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *SSHConnect) binary() string {
	if s.opts.Binary != "" {
		return s.opts.Binary
	}
	return "ssh"
}

func (s *SSHConnect) start(argv []string) (Process, error) {
	if s.opts.Start != nil {
		return s.opts.Start(argv)
	}
	return startOpenSSH(argv)
}

func (s *SSHConnect) attempts() int {
	if s.opts.Attempts > 0 {
		return s.opts.Attempts
	}
	return defaultSSHAttempts
}

func (s *SSHConnect) backoff() time.Duration {
	if s.opts.Backoff > 0 {
		return s.opts.Backoff
	}
	return defaultSSHBackoff
}

func (s *SSHConnect) maxBackoff() time.Duration {
	if s.opts.MaxBackoff > 0 {
		return s.opts.MaxBackoff
	}
	return defaultSSHMaxBackoff
}
