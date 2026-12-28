package main

// This file is the assembly of the node side: an operator's --runtime-config
// and --managed-nodes-dir turn into the probe, the connection pool, the terminal
// source and the dispatch ports. Nothing here decides a policy about nodes:
// which entry points exist is the operator's, and what a node answers is the
// node's.
//
// There are two ways in and they share everything below the probe:
//
//   - --runtime-config FILE binds the connection references the operator wrote
//     down at start up. It is read once and never changes.
//   - --managed-nodes-dir DIR lets the control service connect to nodes it
//     registered itself, over SSH with a credential the operator staged. Those
//     registrations arrive while the service runs, so the probe, the pool, the
//     terminal source and the dispatch ports all ask the registry again on
//     every call: a node registered a moment ago is reachable without a
//     restart, and the same pooled connection serves all four of them.
//
// Without either flag none of this exists: the probe is the default one that
// observes nothing, the terminal endpoints answer 503 and the dispatch
// endpoints answer 503. That is the shape this build has always had.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/terminal/hcsource"
)

// nodeTransports is what the wiring is given to reach a node. Production passes
// the real OpenSSH client and the real local socket connector; a test replaces
// both, so no test starts ssh, hc or a node.
type nodeTransports struct {
	ssh   nodeprobe.SSHOptions
	local nodeprobe.LocalOptions
}

// defaultTransports is the production pair: the `ssh` on PATH carrying the
// pinned release's own `hc connect`, and a Unix socket dial for a local hc
// endpoint.
func defaultTransports() nodeTransports {
	return nodeTransports{local: nodeprobe.LocalOptions{Connector: unixConnector{}}}
}

// unixConnector opens a transport on one resolved local endpoint.
//
// Only a Unix socket is implemented. A Windows named pipe is refused here rather
// than half-implemented: a half-working pipe would be a connection that sometimes
// silently reaches nothing.
type unixConnector struct{}

// Connect opens the transport of one resolved endpoint.
func (unixConnector) Connect(ctx context.Context, ep hc0123.Endpoint) (io.ReadWriteCloser, error) {
	if ep.Kind != hc0123.EndpointUnixSocket {
		return nil, fmt.Errorf("luwu: 端点 %s 不是 Unix 套接字（%s），这个构建不实现这种本机传输",
			ep.Address, ep.Kind)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", ep.Address)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// nodeWiring is everything the node side wires in. The pool is shared by all of
// them: an observation, a terminal attach, a dispatch and a managed node call
// speak to the node over the same connection.
type nodeWiring struct {
	probe  nodeprobe.Probe
	source *hcsource.Source
	pool   *hcsource.Pool
	ports  *hcsource.Ports
	// workspaces is the dispatcher's workspace port: a worktree is prepared on
	// the node the attempt runs on, never on the control machine for a node
	// that is elsewhere.
	workspaces *managedssh.Workspaces
	// managed is the registry of managed connections, nil when this service was
	// started without a managed directory.
	managed *managedssh.Manager
}

// nodeSideOptions is everything the node side is assembled from.
type nodeSideOptions struct {
	// Static is the operator's runtime configuration file, already parsed. Nil
	// when the service was started without one.
	Static *nodeprobe.RuntimeConfig
	// Managed is the registry of managed connections. Nil when the service was
	// started without a managed directory.
	Managed *managedssh.Manager
	// Transports reach a node. Production passes defaultTransports; a test
	// replaces them.
	Transports nodeTransports
	// Git runs git for the nodes whose workspace is on this machine.
	Git    gitops.Runner
	Logger *slog.Logger
}

// wireNodes builds the node side from one validated runtime configuration. It
// dials nothing: constructing a source, a pool or a probe has no side effect on
// any node.
func wireNodes(cfg *nodeprobe.RuntimeConfig, t nodeTransports, log *slog.Logger) (*nodeWiring, error) {
	return wireNodeSide(nodeSideOptions{Static: cfg, Transports: t, Logger: log})
}

// wireNodeSide builds the node side from whichever entry points the operator
// gave: a static runtime configuration, a managed node directory, or both.
//
// Nothing here dials a node. What it does is put one probe, one pool and one
// source in place that all resolve a node when they are asked, so a managed
// registration that lands later is reachable by every one of them.
func wireNodeSide(opt nodeSideOptions) (*nodeWiring, error) {
	if opt.Static == nil && opt.Managed == nil {
		return nil, errors.New("luwu: 既没有运行时配置也没有托管节点目录，没有可装配的节点入口")
	}
	log := opt.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	var (
		probe      *nodeprobe.BoundProbe
		staticRefs map[runtime.NodeID]string
		staticList []runtime.NodeID
		localNodes []string
	)
	if opt.Static != nil {
		built, err := opt.Static.Build(opt.Transports.ssh, opt.Transports.local)
		if err != nil {
			return nil, err
		}
		probe = built
		staticRefs = opt.Static.Refs()
		staticList = opt.Static.Nodes()
		for _, e := range opt.Static.Entries() {
			// A node the operator bound to an endpoint on this machine is the
			// only kind whose workspace this service may touch locally.
			if e.Local != nil {
				localNodes = append(localNodes, string(e.NodeID))
			}
		}
	}
	if probe == nil {
		probe = nodeprobe.NewBoundProbe(nil, nil)
	}

	var dynamic hcsource.Resolver
	if opt.Managed != nil {
		// The static configuration is reserved first: a managed registration
		// that would take one of its nodes or references is refused rather
		// than quietly replacing an entry point the operator wrote down.
		if err := opt.Managed.Reserve(nodeIDs(staticList), refsOf(staticRefs)); err != nil {
			return nil, err
		}
		probe = probe.WithManaged(nodeprobe.NewManagedConnect(opt.Managed, nodeprobe.ManagedOptions{}))
		dynamic = managedResolver{mgr: opt.Managed}
	}

	pool := hcsource.NewPool(hcsource.PoolOptions{Refs: staticRefs, Open: probe, Dynamic: dynamic})
	source := hcsource.New(pool, hcsource.Options{Nodes: staticList, Logger: log})
	return &nodeWiring{
		probe:  probe,
		source: source,
		pool:   pool,
		ports:  hcsource.NewPorts(pool),
		workspaces: managedssh.NewWorkspaces(managedssh.WorkspacesOptions{
			Manager: opt.Managed,
			Local:   localNodes,
			Git:     opt.Git,
		}),
		managed: opt.Managed,
	}, nil
}

// managedResolver joins the connection pool to the managed registry: the pool
// asks it which reference a node is reachable through right now, so a node
// registered while the service runs is reachable without re-wiring anything.
type managedResolver struct {
	mgr *managedssh.Manager
}

var _ hcsource.Resolver = managedResolver{}

// Ref returns the connection reference one node is registered under now.
func (r managedResolver) Ref(node runtime.NodeID) (string, bool) {
	if r.mgr == nil {
		return "", false
	}
	return r.mgr.Ref(string(node))
}

// Nodes returns every node the registry binds right now.
func (r managedResolver) Nodes() []runtime.NodeID {
	if r.mgr == nil {
		return nil
	}
	ids := r.mgr.Nodes()
	out := make([]runtime.NodeID, 0, len(ids))
	for _, id := range ids {
		out = append(out, runtime.NodeID(id))
	}
	return out
}

func nodeIDs(nodes []runtime.NodeID) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, string(node))
	}
	return out
}

func refsOf(refs map[runtime.NodeID]string) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref)
	}
	return out
}

// Close ends the terminal source and then every node connection. Closing the
// source first stops the attach streams; closing the pool after that ends the
// connections they were reading from. Neither stops anything on a node: closing
// a connection is not stopping a program.
func (w *nodeWiring) Close() error {
	if w == nil {
		return nil
	}
	var first error
	if w.source != nil {
		if err := w.source.Close(); err != nil {
			first = err
		}
	}
	if w.pool != nil {
		if err := w.pool.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}
