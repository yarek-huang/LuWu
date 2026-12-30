package main

// The production stop port: how StopRun (POST /api/v1/runs/{id}/stop) reaches
// the node a run was started on.
//
// It routes by node through the same hcsource pool the probe, the terminal
// source and the dispatch ports use — one node, one connection — so a stop
// request speaks to the very node process that dispatched the run and saw it
// start. Nothing is decided here: StopAndInspect/Interrupt are the runtime's
// own calls and whether the record they return is a trusted end is judged by
// the dispatch service alone.
//
// A node without a pre-authorised entry point is unreachable here: the pool
// never guesses an entry point, and no connection is opened for it.

import (
	"context"
	"time"

	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/terminal/hcsource"
)

// nodeStopPort implements dispatch.StopPort over the pooled node connections.
type nodeStopPort struct {
	pool *hcsource.Pool
}

var _ dispatch.StopPort = (*nodeStopPort)(nil)

// newNodeStopPort builds the stop port. With no pool (the service runs with no
// node side at all) it is nil, which is the honest "no runtime wired" answer:
// StopRun then records the stop intent and reports it as pending.
func newNodeStopPort(pool *hcsource.Pool) dispatch.StopPort {
	if pool == nil {
		return nil
	}
	return &nodeStopPort{pool: pool}
}

// StopAndInspect asks the node to terminate the bound terminal and returns the
// record the node observed. The connection is the pooled one; a link that went
// away is dropped so the next call opens a fresh one.
func (p *nodeStopPort) StopAndInspect(ctx context.Context, nodeID string, ref runtime.TerminalRef) (runtime.StopResult, error) {
	client, err := p.dial(ctx, nodeID)
	if err != nil {
		return runtime.StopResult{}, err
	}
	result, err := client.StopAndInspect(ctx, ref)
	if err != nil && runtime.IsKind(err, runtime.ErrUnreachable) {
		p.pool.Drop(runtime.NodeID(nodeID), client)
	}
	return result, err
}

// Interrupt asks the node to interrupt the current work of the bound terminal.
// It is an input action and never a stop fact.
func (p *nodeStopPort) Interrupt(ctx context.Context, nodeID string, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error) {
	client, err := p.dial(ctx, nodeID)
	if err != nil {
		return runtime.InterruptResult{}, err
	}
	result, err := client.Interrupt(ctx, ref, timeout)
	if err != nil && runtime.IsKind(err, runtime.ErrUnreachable) {
		p.pool.Drop(runtime.NodeID(nodeID), client)
	}
	return result, err
}

func (p *nodeStopPort) dial(ctx context.Context, nodeID string) (*hc0123.Client, error) {
	if p == nil || p.pool == nil {
		return nil, &runtime.Error{
			Kind:    runtime.ErrUnreachable,
			Message: "luwu: 没有节点连接池，无法向节点发送停止请求",
		}
	}
	if nodeID == "" {
		return nil, &runtime.Error{
			Kind:    runtime.ErrInvalidParams,
			Message: "luwu: 停止请求没有指明节点",
		}
	}
	return p.pool.Dial(ctx, runtime.NodeID(nodeID))
}
