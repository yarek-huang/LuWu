package nodeprobe

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// This file is the opt in local transport of a node: an hc v0.1.23 endpoint on
// this host, resolved by the pinned release's own rules from the inputs an
// operator wrote down, and dialled through a connector the caller injects.
//
// Nothing here reads the host's own configuration: no environment variable, no
// config.toml, no pipe enumeration and no file system probe. Every address
// comes from the binding, and a binding is a pair — this node, this reference —
// so an alias authorised for one node cannot be used to reach a second one.
//
// Off by default: nothing in this build constructs this type, so
// control.Config.NodeProbe stays empty and no endpoint is dialled. Even when it
// is wired, only a reference that was explicitly bound here is ever dialled.

// LocalTarget is one pre-authorised local node entry point: the node it is for
// and the endpoint inputs that resolve to it.
//
// The inputs are the whole of what the pinned release's endpoint rules take
// (hc0123.EndpointInput): an explicit socket or pipe address, or the inputs
// from which that address is computed. None of them is read from this process's
// environment — they come from the operator's own file.
type LocalTarget struct {
	// NodeID is the one node this entry point is bound to. Dialling a different
	// node through it is refused before any transport is opened.
	NodeID runtime.NodeID
	// Input is the endpoint input. Its Node field is filled in from NodeID, so a
	// binding cannot name two different nodes.
	Input hc0123.EndpointInput
}

// valid says whether this target is one this adapter is willing to resolve.
// It is checked when an operator binds it and again before it is ever used.
//
// The endpoint is resolved here rather than trusted: an input that cannot name
// one address (an unknown platform, a session name that could not be a
// directory, a holder endpoint, a path over the platform's limit) is refused at
// the binding, not discovered as a failed observation later.
func (t LocalTarget) valid() error {
	if t.NodeID == "" {
		return errors.New("nodeprobe: 绑定必须指明它属于哪个节点")
	}
	if !sshNodePattern.MatchString(string(t.NodeID)) {
		return fmt.Errorf("nodeprobe: %q 不是可绑定的节点标识", t.NodeID)
	}
	if t.Input.Node != "" && t.Input.Node != t.NodeID {
		return fmt.Errorf("nodeprobe: 端点输入属于节点 %q，不是 %q", t.Input.Node, t.NodeID)
	}
	in := t.Input
	in.Node = t.NodeID
	if _, err := hc0123.SelectEndpoint(in); err != nil {
		return fmt.Errorf("nodeprobe: 本机端点无法解析: %w", err)
	}
	return nil
}

// input is the endpoint input with the node filled in.
func (t LocalTarget) input() hc0123.EndpointInput {
	in := t.Input
	in.Node = t.NodeID
	return in
}

// LocalOptions tunes the local adapter. The zero value is the pinned default,
// and with no binding registered it dials nothing at all.
type LocalOptions struct {
	// Connector opens the transport on a resolved endpoint. Left nil no local
	// endpoint can be dialled at all: this package implements no real
	// connection of its own, and a test injects an in-memory one.
	Connector hc0123.Connector
	// IdentityTimeout bounds the one server.status an observation reads. Zero
	// takes the default; a shorter caller context still wins.
	IdentityTimeout time.Duration
	// Now is the clock of the observation time. Zero means time.Now.
	Now func() time.Time
}

// LocalConnect observes a node through a local hc endpoint. It is a Probe, so
// an operator can wire it in place of the default, but only after binding the
// entry points they mean to use.
type LocalConnect struct {
	opts LocalOptions

	mu       sync.Mutex
	bindings map[string]LocalTarget
	epoch    int64
}

var _ Probe = (*LocalConnect)(nil)

// NewLocalConnect builds an adapter with no bindings: it refuses every
// connection reference and opens no transport until an operator binds one.
func NewLocalConnect(opts LocalOptions) *LocalConnect {
	return &LocalConnect{opts: opts, bindings: map[string]LocalTarget{}}
}

// Bind pre-authorises one node entry point: this connection reference, for this
// node, at this endpoint.
//
// The binding is refused, and nothing recorded, when the target names no node,
// names two, or cannot resolve to one address. A reference is bound once:
// binding it again is an error rather than a silent overwrite, so what an
// operator authorised cannot be swapped out from under a running service.
func (l *LocalConnect) Bind(connectionRef string, target LocalTarget) error {
	if connectionRef == "" {
		return errors.New("nodeprobe: 连接引用不能为空")
	}
	if err := target.valid(); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, taken := l.bindings[connectionRef]; taken {
		return fmt.Errorf("nodeprobe: 连接引用 %q 已经绑定过，不覆盖", connectionRef)
	}
	l.bindings[connectionRef] = target
	return nil
}

// bound reports whether this adapter was authorised for one reference.
func (l *LocalConnect) bound(connectionRef string) bool {
	_, ok := l.target(connectionRef)
	return ok
}

// target returns the pre-authorised binding of one reference. An unknown
// reference is not a failed observation: nothing was ever authorised there.
func (l *LocalConnect) target(connectionRef string) (LocalTarget, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.bindings[connectionRef]
	return t, ok
}

// Dial resolves one pre-authorised entry point and performs the pinned
// handshake on it.
//
// It tries once: once the address is selected it is the address, and a node
// that does not answer is unreachable rather than "try another core". The
// handshake is the pinned one and sends one hello, never a retry.
//
// A binding is a pair, so the node asked for must be the node that reference was
// bound to. Dialling another node through an authorised endpoint is refused
// here, before any transport is opened.
//
// The returned connection is the caller's: it does not hang on ctx and Close
// ends it.
func (l *LocalConnect) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, hc0123.Endpoint, error) {
	target, ok := l.target(connectionRef)
	if !ok {
		return nil, runtime.CapabilitySnapshot{Node: node}, hc0123.Endpoint{},
			fmt.Errorf("%w: %s 不是已预授权的本机入口", ErrUnavailable, connectionRef)
	}
	if node == "" {
		return nil, runtime.CapabilitySnapshot{Node: node}, hc0123.Endpoint{},
			fmt.Errorf("%w: %s 必须指明要观测的节点", ErrUnavailable, connectionRef)
	}
	if node != target.NodeID {
		return nil, runtime.CapabilitySnapshot{Node: node}, hc0123.Endpoint{},
			fmt.Errorf("%w: %s 绑定的是节点 %s，不能用来观测 %s",
				ErrUnavailable, connectionRef, target.NodeID, node)
	}
	if err := target.valid(); err != nil {
		// Bind already refused anything else; this is the same check at the
		// other end, so no address is ever dialled from an unchecked input.
		return nil, runtime.CapabilitySnapshot{Node: node}, hc0123.Endpoint{},
			fmt.Errorf("%w: %s: %v", ErrUnavailable, connectionRef, err)
	}
	client, snap, ep, err := hc0123.DialEndpoint(ctx, node, target.input(), l.opts.Connector)
	if err != nil {
		return nil, snap, ep, fmt.Errorf("%w: %s: %w", ErrUnavailable, connectionRef, err)
	}
	return client, snap, ep, nil
}

// Observe looks at a node through a pre-authorised local endpoint.
//
// It reads: a handshake and one server.status, no dispatch and no input. The
// connection is closed and reclaimed as soon as the observation is done — an
// observation is a visit, not a session.
//
// The one server.status is bounded twice over: by IdentityTimeout and by the
// caller's own ctx, whichever ends first. The transport is an
// io.ReadWriteCloser with no deadline of its own, so a watchdog closes the
// connection when the bound is reached; that is what releases a read stuck on a
// node that stopped answering.
//
// The resolved address is deliberately not carried in the observation: a local
// path is not identity evidence. An identity the node did not prove is not a
// pass, and only a refusal outranks that.
func (l *LocalConnect) Observe(ctx context.Context, req Request) (Observation, error) {
	l.mu.Lock()
	l.epoch++
	epoch := fmt.Sprintf("local-epoch-%d", l.epoch)
	l.mu.Unlock()

	client, snap, _, err := l.Dial(ctx, req.ConnectionRef, runtime.NodeID(req.NodeID))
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
		ObservedAt:      l.now(),
	}
	// The runtime instance identity is a node side fact: a handshake alone does
	// not identify the process behind it. It is read under its own bound, and
	// anything short of a complete identity leaves IdentityConfirmed false.
	idCtx, cancelIdentity := context.WithTimeout(ctx, l.identityTimeout())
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

func (l *LocalConnect) now() time.Time {
	if l.opts.Now != nil {
		return l.opts.Now()
	}
	return time.Now()
}

func (l *LocalConnect) identityTimeout() time.Duration {
	if l.opts.IdentityTimeout > 0 {
		return l.opts.IdentityTimeout
	}
	return defaultSSHIdentityTimeout
}

// BoundProbe is the probe an operator's runtime configuration wires in: every
// connection reference is bound to exactly one transport — an SSH host alias, a
// local hc endpoint, or a managed connection registered while the service runs
// — and an observation is routed to the transport that reference was bound to.
//
// A reference bound to none of them is unavailable. There is no fallback from
// one transport to another: a reference that names an SSH entry point is never
// dialled locally, and the other way round.
type BoundProbe struct {
	ssh     *SSHConnect
	local   *LocalConnect
	managed *ManagedConnect
}

var _ Probe = (*BoundProbe)(nil)

// NewBoundProbe builds a probe over the two static transports. Either may be
// nil: a configuration with only SSH entry points has no local transport at all.
// Managed connections are added with WithManaged, and a build without them has
// none.
func NewBoundProbe(ssh *SSHConnect, local *LocalConnect) *BoundProbe {
	return &BoundProbe{ssh: ssh, local: local}
}

// WithManaged adds the managed transport to the routing. It returns the probe
// so a caller can chain it, and it is safe to call with nil: a build that has
// no managed nodes keeps exactly the routing it had.
func (p *BoundProbe) WithManaged(m *ManagedConnect) *BoundProbe {
	if p != nil {
		p.managed = m
	}
	return p
}

// Observe routes one observation to the transport its reference was bound to.
func (p *BoundProbe) Observe(ctx context.Context, req Request) (Observation, error) {
	switch {
	case p.ssh != nil && p.ssh.bound(req.ConnectionRef):
		return p.ssh.Observe(ctx, req)
	case p.local != nil && p.local.bound(req.ConnectionRef):
		return p.local.Observe(ctx, req)
	case p.managed != nil && p.managed.bound(req.ConnectionRef):
		// Asked when the observation is made, not when the service started: a
		// node registered a moment ago is reachable now.
		return p.managed.Observe(ctx, req)
	default:
		return Observation{}, fmt.Errorf("%w: %s 没有绑定任何传输", ErrUnavailable, req.ConnectionRef)
	}
}

// Dial opens a live connection to a node through the entry point its reference
// was bound to. It is the same routing as Observe without the visit, so a
// long lived connection and an observation can never disagree about which
// transport a reference names.
func (p *BoundProbe) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	switch {
	case p.ssh != nil && p.ssh.bound(connectionRef):
		return p.ssh.Dial(ctx, connectionRef, node)
	case p.local != nil && p.local.bound(connectionRef):
		client, snap, _, err := p.local.Dial(ctx, connectionRef, node)
		return client, snap, err
	case p.managed != nil && p.managed.bound(connectionRef):
		return p.managed.Dial(ctx, connectionRef, node)
	default:
		return nil, runtime.CapabilitySnapshot{Node: node},
			fmt.Errorf("%w: %s 没有绑定任何传输", ErrUnavailable, connectionRef)
	}
}
