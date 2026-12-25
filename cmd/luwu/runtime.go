package main

// This file is the assembly of the node side: an operator's --runtime-config
// turns into the probe, the connection pool, the terminal source and the
// dispatch ports. Nothing here decides a policy about nodes: which entry points
// exist is the operator's file, and what a node answers is the node's.
//
// Without --runtime-config none of this exists: the probe is the default one
// that observes nothing, the terminal endpoints answer 503 and the dispatch
// endpoints answer 503. That is the shape this build has always had.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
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

// nodeWiring is everything --runtime-config wires in. The pool is shared by all
// three: an observation, a terminal attach and a dispatch speak to the node over
// the same connection.
type nodeWiring struct {
	probe  nodeprobe.Probe
	source *hcsource.Source
	pool   *hcsource.Pool
	ports  *hcsource.Ports
}

// wireNodes builds the node side of the service from one validated runtime
// configuration. It dials nothing: constructing a source, a pool or a probe has
// no side effect on any node.
func wireNodes(cfg *nodeprobe.RuntimeConfig, t nodeTransports, log *slog.Logger) (*nodeWiring, error) {
	probe, err := cfg.Build(t.ssh, t.local)
	if err != nil {
		return nil, err
	}
	pool := hcsource.NewPool(hcsource.PoolOptions{Refs: cfg.Refs(), Open: probe})
	source := hcsource.New(pool, hcsource.Options{Nodes: cfg.Nodes(), Logger: log})
	return &nodeWiring{
		probe:  probe,
		source: source,
		pool:   pool,
		ports:  hcsource.NewPorts(pool),
	}, nil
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
