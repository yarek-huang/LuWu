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

// SSHTarget is one pre-authorised node entry point: the node it is for, the SSH
// host alias that reaches it and the hc session to speak to there. The adapter
// builds its argv from these fields and accepts no command, argument, path or
// port from anywhere else.
type SSHTarget struct {
	// NodeID is the one node this entry point is bound to. A binding is a pair
	// — this node, this alias — and not an alias that will talk to whoever asks:
	// dialling a different node through it is refused before any process is
	// started. It is only ever compared, never passed to a shell or an argv.
	NodeID runtime.NodeID
	// HostAlias is a Host name from the operator's own SSH configuration. It is
	// a binding an operator registers, never a string taken from a request,
	// a browser or a connection reference.
	HostAlias string
	// Session is the hc session on the node (`hc connect --session`). Empty
	// means that node's default session.
	Session string
}

// The only shapes these fields may take. ssh joins the remote command into one
// line for the remote login shell, so the alias and the session must be too
// narrow to read as an option, a separator or another command: both must start
// with a letter or a digit, so neither can begin with `-` and neither can turn
// into an ssh option or a second hc flag. A host alias may carry neither `@`
// nor `:`, so a binding cannot quietly name another user or another port.
var (
	sshNodePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	sshAliasPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	sshSessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// valid says whether this target is one this adapter is willing to build an
// argv from. It is checked when an operator binds it and again before it is
// ever used, so an argv can never be assembled out of an unchecked value.
func (t SSHTarget) valid() error {
	if t.NodeID == "" {
		return errors.New("nodeprobe: 绑定必须指明它属于哪个节点")
	}
	if !sshNodePattern.MatchString(string(t.NodeID)) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的节点标识", t.NodeID)
	}
	if !sshAliasPattern.MatchString(t.HostAlias) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的 SSH 主机别名", t.HostAlias)
	}
	if t.Session != "" && !sshSessionPattern.MatchString(t.Session) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的 hc 会话名", t.Session)
	}
	return nil
}

// Pinned defaults. Attempts covers the read-only connect and handshake only.
const (
	defaultSSHAttempts   = 3
	defaultSSHBackoff    = 500 * time.Millisecond
	defaultSSHMaxBackoff = 4 * time.Second
	// defaultSSHIdentityTimeout bounds the one server.status an observation
	// makes. A node that answers the handshake and then says nothing must not
	// hang the observation: the read is cut, the connection is closed and the
	// process is reaped once.
	defaultSSHIdentityTimeout = 5 * time.Second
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
	// IdentityTimeout bounds the one server.status an observation reads. Zero
	// takes the default; a shorter caller context still wins.
	IdentityTimeout time.Duration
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

// Bind pre-authorises one node entry point: this connection reference, for this
// node, at this host alias. A reference bound here is the only way that entry
// point is ever dialled.
//
// The binding is refused, and nothing recorded, when the target is not a plain
// host alias — anything that could read as a command, an option, another user
// or another port — or when it does not name a node. A reference is bound once:
// binding it again is an error rather than a silent overwrite, so what an
// operator authorised cannot be swapped out from under a running service.
func (s *SSHConnect) Bind(connectionRef string, target SSHTarget) error {
	if connectionRef == "" {
		return errors.New("nodeprobe: 连接引用不能为空")
	}
	if err := target.valid(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.bindings[connectionRef]; taken {
		return fmt.Errorf("nodeprobe: 连接引用 %q 已经绑定过，不覆盖", connectionRef)
	}
	s.bindings[connectionRef] = target
	return nil
}

// bound reports whether this adapter was authorised for one reference. It is
// what lets a probe route a reference to the one transport it was bound to.
func (s *SSHConnect) bound(connectionRef string) bool {
	_, ok := s.target(connectionRef)
	return ok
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
// A binding is a pair, so the node asked for must be the node that reference was
// bound to. Dialling another node through an authorised alias is refused here,
// before a process is started: an alias the operator trusts for one machine is
// not a licence to reach a second one through it.
//
// Only the handshake is ever retried, and it reads: this type has no method that
// dispatches a run, sends input or kills a terminal, so a retry here can only
// repeat a hello. What may be retried is a link that went away, and nothing
// else — see retryable.
func (s *SSHConnect) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	snap := runtime.CapabilitySnapshot{Node: node}
	target, ok := s.target(connectionRef)
	if !ok {
		return nil, snap, fmt.Errorf("%w: %s 不是已预授权的 SSH 入口", ErrUnavailable, connectionRef)
	}
	if node == "" {
		return nil, snap, fmt.Errorf("%w: %s 必须指明要观测的节点", ErrUnavailable, connectionRef)
	}
	if node != target.NodeID {
		return nil, snap, fmt.Errorf("%w: %s 绑定的是节点 %s，不能用来观测 %s",
			ErrUnavailable, connectionRef, target.NodeID, node)
	}
	if err := target.valid(); err != nil {
		// Bind already refused anything else; this is the same check at the
		// other end, so no argv can ever be built from an unchecked value.
		return nil, snap, fmt.Errorf("%w: %s: %v", ErrUnavailable, connectionRef, err)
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
		res := s.attempt(ctx, target, node)
		snap = res.snap
		if res.err == nil {
			return res.client, snap, nil
		}
		last = res.err
		if !retryable(ctx, res, snap) {
			return nil, snap, res.err
		}
	}
	return nil, snap, last
}

// attemptResult is one try: either a live connection, or why it did not come
// up. definitive carries what ssh itself said about the failure, in this
// package's own words, so the retry decision never has to read the error text.
type attemptResult struct {
	client     *hc0123.Client
	snap       runtime.CapabilitySnapshot
	definitive bool
	err        error
}

// attempt tries once: start the process and finish the pinned handshake on its
// byte pipes. On the way out the connection is either handed over (success) or
// already closed and reclaimed.
func (s *SSHConnect) attempt(ctx context.Context, target SSHTarget, node runtime.NodeID) attemptResult {
	p, err := s.start(sshArgv(s.binary(), target))
	if err != nil {
		return attemptResult{
			snap:       runtime.CapabilitySnapshot{Node: node},
			definitive: true,
			err:        fmt.Errorf("%w: %w", errStartFailed, err),
		}
	}
	conn := &sshConn{p: p}
	client, snap, dialErr := hc0123.Dial(ctx, node, conn)
	if dialErr == nil {
		return attemptResult{client: client, snap: snap}
	}
	// The handshake has no answer, was refused, or the caller gave up: this
	// connection is of no further use. hc0123 may already have closed it (its
	// watchdog, or its read loop), and sshConn closes once either way.
	_ = conn.Close()
	return attemptResult{
		snap:       snap,
		definitive: conn.definitive(),
		err:        fmt.Errorf("nodeprobe: %s 建连失败（%s）: %w", target.HostAlias, conn.diagnosis(), dialErr),
	}
}

// retryable says whether a failed read-only connect may be tried again.
//
// Only a link that went away is worth another hello, and this type has no
// dispatch, input or stop entry point, so a retry can only repeat a read-only
// handshake. Everything else is an answer, and asking again would be told the
// same thing:
//
//   - the node refused, or its generation is not the pinned one;
//   - ssh said why it ended and that reason is an answer rather than a flaky
//     link — a host key it will not accept, a login it cannot make, an alias it
//     does not know, a node without hc;
//   - the client never started on this side, so nothing about the link is known;
//   - an explicit RPC rejection, a payload that does not decode, or a handshake
//     that ran out of time: none of those is a connection that came back;
//   - the caller gave up.
func retryable(ctx context.Context, res attemptResult, snap runtime.CapabilitySnapshot) bool {
	if ctx.Err() != nil || errors.Is(res.err, errStartFailed) {
		return false
	}
	if res.definitive {
		return false
	}
	// A rejection is a decision the node already made: asking again would only
	// get the same answer out of it.
	if snap.Report.Decision == runtime.Rejected || runtime.IsKind(res.err, runtime.ErrLuwuIncompatible) {
		return false
	}
	// The allow list is one kind long on purpose: the transport going away. A
	// decode failure, an RPC error the node sent back, a timeout — each of those
	// is already an answer from the far end, not a link that flapped.
	return runtime.IsKind(res.err, runtime.ErrUnreachable)
}

// Observe looks at a node through a pre-authorised entry point.
//
// It reads: a handshake and one server.status, no dispatch and no input. The
// connection is closed and reclaimed as soon as the observation is done — an
// observation is a visit, not a session.
//
// The one server.status is bounded twice over: by IdentityTimeout and by the
// caller's own ctx, whichever ends first. A bound only holds if the wait can be
// cut, and the transport is an io.ReadWriteCloser with no deadline of its own,
// so a watchdog closes the connection when the bound is reached. That is what
// releases a read or a write stuck on a node that stopped answering. Close is
// idempotent and the process is reaped once, so the watchdog and the deferred
// Close below cannot reap it twice.
//
// An identity the node did not prove is not a pass: the observation says
// unknown, and only a refusal outranks that.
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
	// not identify the process behind it. It is read under its own bound, and
	// anything short of a complete identity leaves IdentityConfirmed false.
	idCtx, cancelIdentity := context.WithTimeout(ctx, s.identityTimeout())
	stopWatchdog := closeOnExpiry(idCtx, client)
	id, idErr := client.NodeIdentity(idCtx)
	stopWatchdog()
	cancelIdentity()
	if idErr == nil && id.Complete() {
		obs.RuntimeInstanceRef = fmt.Sprintf("%s#%d", id.CoreID, id.CorePid)
		obs.IdentityConfirmed = true
	}
	obs.Result = observationResult(obs.Decision, obs.IdentityConfirmed)
	return obs, nil
}

// closeOnExpiry closes the connection when ctx ends, so a read or a write stuck
// on the transport returns instead of hanging past its bound. It is what makes
// a deadline a real bound on a transport that has none of its own. The returned
// function stops the watchdog; calling it is required.
//
// Close is idempotent and the process is reaped once, so this cannot collide
// with the caller's own Close.
func closeOnExpiry(ctx context.Context, client *hc0123.Client) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		// The bound was reached with a request still in flight: cut it.
		_ = client.Close()
	}()
	return func() { once.Do(func() { close(done) }) }
}

// observationResult is the one place the three words an observation can end in
// are decided. A refusal blocks; an identity the node did not prove is unknown;
// only both together are a pass. A handshake says what the node offers, never
// who is behind it.
func observationResult(decision string, identityConfirmed bool) string {
	switch {
	case decision == string(runtime.Rejected):
		return "blocked"
	case !identityConfirmed:
		return "unknown"
	default:
		return "pass"
	}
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

func (s *SSHConnect) identityTimeout() time.Duration {
	if s.opts.IdentityTimeout > 0 {
		return s.opts.IdentityTimeout
	}
	return defaultSSHIdentityTimeout
}
