package nodeprobe

// This file is the managed transport of a node: a node the control service
// itself reaches over SSH with a credential the operator staged, an address and
// a host key a person pinned. internal/managedssh does the SSH side; this file
// is what turns it into the two things the rest of the service asks a node for:
// an observation and a live connection.
//
// Managed nodes are registered while the service runs, so unlike the static
// transports in this package nothing here is bound at construction. Every
// routing decision is made when a node is asked for, against the registry the
// manager holds right now — a node registered a second ago is reachable, and a
// node that was never registered is not.
//
// Off by default: without --managed-nodes-dir nothing here is constructed, and
// the service keeps the shape it always had.

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// defaultManagedCallTimeout bounds the one inventory call an observation makes
// after the node proved its identity.
const defaultManagedCallTimeout = 10 * time.Second

// The two words an observation ends in that this file names itself; the third,
// "blocked", is a refusal the handshake already decided (see observationResult).
const (
	observationPass    = "pass"
	observationUnknown = "unknown"
)

// ManagedOptions tunes the managed transport. The zero value is the pinned
// default.
type ManagedOptions struct {
	// IdentityTimeout bounds the one server.status an observation reads. Zero
	// takes the default; a shorter caller context still wins.
	IdentityTimeout time.Duration
	// CallTimeout bounds the one inventory call made after a trusted identity.
	// Zero takes the default.
	CallTimeout time.Duration
	// Now is the clock of the observation time. Zero means time.Now.
	Now func() time.Time
}

// ManagedConnect observes and dials managed nodes through the manager that
// holds their registrations.
type ManagedConnect struct {
	mgr *managedssh.Manager
	opt ManagedOptions

	mu    sync.Mutex
	epoch int64
}

var _ Probe = (*ManagedConnect)(nil)

// NewManagedConnect builds the managed transport over one manager. It dials
// nothing until asked, and it refuses every reference the manager has not
// registered.
func NewManagedConnect(mgr *managedssh.Manager, opts ManagedOptions) *ManagedConnect {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.IdentityTimeout <= 0 {
		opts.IdentityTimeout = defaultSSHIdentityTimeout
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = defaultManagedCallTimeout
	}
	return &ManagedConnect{mgr: mgr, opt: opts}
}

// bound reports whether one connection reference is registered right now. It is
// what lets the router send a reference to this transport, and it is asked on
// every request: a registration made while the service runs is picked up here.
func (c *ManagedConnect) bound(connectionRef string) bool {
	if c == nil || c.mgr == nil || connectionRef == "" {
		return false
	}
	_, ok := c.mgr.ProfileByRef(connectionRef)
	return ok
}

// Dial opens a live connection to one managed node.
//
// A reference is a pair — this reference, this node — and the manager refuses
// the other node before a process is started. A reference that was never
// registered is refused here rather than guessed at.
func (c *ManagedConnect) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	if c == nil || c.mgr == nil {
		return nil, runtime.CapabilitySnapshot{Node: node},
			fmt.Errorf("%w: 这个构建没有托管连接", ErrUnavailable)
	}
	client, snap, err := c.mgr.DialHC(ctx, connectionRef, string(node))
	if err != nil {
		return nil, snap, err
	}
	return client, snap, nil
}

// Observe looks at one managed node.
//
// It reads: the pinned handshake, the runtime instance identity, and — only
// after the node proved that identity — the node agent's own inventory, which
// is where the managed tools come from.
//
// The order is the point. A handshake says what a node offers, not who is
// behind it, so a node whose identity is not proven is not a pass and its agent
// is not asked anything: an unauthenticated node does not get to report tools
// the service would then believe. An identity that is proven and an inventory
// that does not come back is not a pass either — the observation says unknown
// rather than calling a node ready on half an answer.
func (c *ManagedConnect) Observe(ctx context.Context, req Request) (Observation, error) {
	c.mu.Lock()
	c.epoch++
	epoch := fmt.Sprintf("managed-epoch-%d", c.epoch)
	c.mu.Unlock()

	profile, ok := c.profileFor(req)
	if !ok {
		return Observation{}, fmt.Errorf("%w: %s 不是已登记的托管连接", ErrUnavailable, req.ConnectionRef)
	}
	client, snap, err := c.Dial(ctx, req.ConnectionRef, runtime.NodeID(req.NodeID))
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
		ObservedAt:      c.opt.Now(),
	}
	// The pinned host key was already checked by ssh itself: the managed
	// known_hosts holds one line per registered node and StrictHostKeyChecking
	// is on, so a connection that came up came up on the key that was pinned.
	obs.IdentityEvidenceRef = "host-key:" + profile.HostKeyDigest()

	idCtx, cancelIdentity := context.WithTimeout(ctx, c.opt.IdentityTimeout)
	stopWatchdog := closeOnExpiry(idCtx, client)
	id, idErr := client.NodeIdentity(idCtx)
	stopWatchdog()
	cancelIdentity()
	if idErr == nil && id.Complete() {
		obs.RuntimeInstanceRef = fmt.Sprintf("%s#%d", id.CoreID, id.CorePid)
		obs.IdentityConfirmed = true
	}
	obs.Result = observationResult(obs.Decision, obs.IdentityConfirmed)
	if obs.Result != observationPass {
		// Unauthenticated is not a pass, and an unauthenticated node is not
		// asked for its tools: nothing it said would count.
		return obs, nil
	}

	callCtx, cancelCall := context.WithTimeout(ctx, c.opt.CallTimeout)
	resp, callErr := c.mgr.Call(callCtx, profile, nodeagent.Request{Action: nodeagent.ActionInventory}, nil)
	cancelCall()
	if callErr != nil {
		// The identity is proven but the tool list did not come back: that is
		// an unknown answer, not a pass.
		obs.Result = observationUnknown
		return obs, nil
	}
	obs.Tools = toolStates(resp.Tools)
	return obs, nil
}

// profileFor returns the registered profile an observation is about.
func (c *ManagedConnect) profileFor(req Request) (managedssh.Profile, bool) {
	if c == nil || c.mgr == nil {
		return managedssh.Profile{}, false
	}
	profile, ok := c.mgr.ProfileByRef(req.ConnectionRef)
	if !ok {
		return managedssh.Profile{}, false
	}
	if req.NodeID != "" && req.NodeID != profile.NodeID {
		return managedssh.Profile{}, false
	}
	return profile, true
}

// toolStates projects the node agent's tool list onto what an observation
// reports. What the node did not report stays unreported: an absent tool is
// absent, not unavailable-but-assumed.
func toolStates(tools []nodeagent.Tool) []ToolState {
	if len(tools) == 0 {
		return nil
	}
	out := make([]ToolState, 0, len(tools))
	for _, t := range tools {
		out = append(out, ToolState{
			Name:      t.Name,
			Version:   t.Version,
			Available: t.Available,
			Detail:    t.Detail,
		})
	}
	return out
}
