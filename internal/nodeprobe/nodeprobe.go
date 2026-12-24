// Package nodeprobe is the seam through which the control service observes a
// node.
//
// Everything here is an observation the node itself produced: the capability
// handshake of the pinned runtime protocol, the runtime instance identity and
// the coding programs the node reports. A preflight only treats these as
// evidence. What a person or a browser claims about a node is stored
// separately as a client report and is displayed as such (§5.5, §7.1).
package nodeprobe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// ErrUnavailable means there is no connection to the node: this build has no
// real transport, so a node without a simulated endpoint cannot be observed.
var ErrUnavailable = errors.New("nodeprobe: no node connection is available")

// Request describes the node and the entry point to observe.
type Request struct {
	NodeID        string
	NodeName      string
	ConnectionRef string
	AllowedRoot   string
	OS            string
}

// ToolState is one coding program as the node reported it.
type ToolState struct {
	Name      string
	Version   string
	Available bool
	Detail    string
}

// Observation is one trusted observation of a node through one entry point.
type Observation struct {
	ConnectionRef       string
	ConnectionEpoch     string
	RuntimeInstanceRef  string
	Generation          int64
	Version             string
	Methods             []string
	Features            []string
	Tools               []ToolState
	SchemaDigest        string
	SchemaMatches       bool
	Decision            string
	Missing             []string
	Degradations        []string
	Result              string
	IdentityEvidenceRef string
	IdentityConfirmed   bool
	ObservedAt          time.Time
}

// Probe observes one node.
type Probe interface {
	Observe(ctx context.Context, req Request) (Observation, error)
}

// UnavailableProbe is the default probe of this build: no node connection
// exists, so nothing can be observed and every check says so instead of
// inventing a result.
type UnavailableProbe struct{}

// Observe always reports that no connection is available.
func (UnavailableProbe) Observe(context.Context, Request) (Observation, error) {
	return Observation{}, ErrUnavailable
}

// Endpoint is one simulated node entry point. It describes what the simulated
// runtime answers, so a test can reproduce an incompatible generation, a
// missing method or a missing coding program.
type Endpoint struct {
	// Version is the release the simulated core reports.
	Version string
	// Generation is the protocol generation it reports.
	Generation uint32
	// Features are the hello features it declares. Nil means the pinned set.
	Features []string
	// WithoutFeatures removes named features from the declaration.
	WithoutFeatures []string
	// MissingMethods removes named methods from the hello method table.
	MissingMethods []string
	// Tools is what the node reports about the coding programs installed.
	Tools []ToolState
	// HostFingerprint is the host identity evidence the operator verified.
	HostFingerprint string
	// Reachable=false makes the endpoint refuse to connect.
	Reachable bool
}

// Sim is a probe backed by the simulated runtime of the fixed release. It is
// used by the deterministic tests; the production build wires a real transport
// in its place without changing anything above this interface.
type Sim struct {
	mu        sync.Mutex
	endpoints map[string]Endpoint
	now       func() time.Time
	epoch     int64
}

// NewSim builds an empty simulated probe. An unknown entry point is reported
// as unavailable, never as an empty but passing observation.
func NewSim() *Sim {
	return &Sim{endpoints: map[string]Endpoint{}, now: time.Now}
}

// WithClock overrides the clock of the simulated probe.
func (s *Sim) WithClock(now func() time.Time) *Sim {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
	return s
}

// Set registers what one entry point answers.
func (s *Sim) Set(connectionRef string, ep Endpoint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endpoints[connectionRef] = ep
}

// Observe dials the simulated core over an in-memory pipe, performs the pinned
// handshake and reports what it saw.
func (s *Sim) Observe(ctx context.Context, req Request) (Observation, error) {
	s.mu.Lock()
	ep, ok := s.endpoints[req.ConnectionRef]
	s.epoch++
	epoch := fmt.Sprintf("epoch-%d", s.epoch)
	now := s.now()
	s.mu.Unlock()

	if !ok || !ep.Reachable {
		return Observation{}, fmt.Errorf("%w: %s", ErrUnavailable, req.ConnectionRef)
	}

	opts := []sim.Option{}
	if ep.Version != "" {
		opts = append(opts, sim.WithVersion(ep.Version))
	}
	if ep.Generation != 0 {
		opts = append(opts, sim.WithGeneration(ep.Generation))
	}
	if ep.Features != nil {
		opts = append(opts, sim.WithFeatures(ep.Features))
	}
	for _, name := range ep.WithoutFeatures {
		opts = append(opts, sim.WithoutFeature(name))
	}
	if len(ep.MissingMethods) > 0 {
		opts = append(opts, sim.WithoutMethods(ep.MissingMethods...))
	}
	core := sim.NewCore(opts...)
	clientSide, coreSide := net.Pipe()
	go core.Serve(coreSide)

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, snap, err := hc0123.Dial(dialCtx, runtime.NodeID(req.NodeID), clientSide)
	if client != nil {
		defer client.Close()
	}
	defer clientSide.Close()
	if err != nil && !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		return Observation{}, fmt.Errorf("nodeprobe: dial %s: %w", req.ConnectionRef, err)
	}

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
		ObservedAt:      now,
	}

	// The runtime instance identity is a node side fact: only a node that
	// answers server.status can be identified, and a handshake alone is not
	// enough to claim the node's identity.
	if client != nil {
		if id, idErr := client.NodeIdentity(dialCtx); idErr == nil && id.Complete() {
			obs.RuntimeInstanceRef = fmt.Sprintf("%s#%d", id.CoreID, id.CorePid)
			obs.IdentityConfirmed = true
		}
	}
	if ep.HostFingerprint != "" {
		// The host key the operator verified is recorded as additional
		// evidence; on its own it does not confirm the runtime instance.
		obs.IdentityEvidenceRef = "host-key:" + ep.HostFingerprint
	}

	obs.Tools = append([]ToolState(nil), ep.Tools...)
	obs.Result = "pass"
	if obs.Decision == string(runtime.Rejected) {
		obs.Result = "blocked"
	}
	if !obs.IdentityConfirmed {
		obs.Result = "unknown"
	}
	return obs, nil
}
