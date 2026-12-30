package managedssh

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// The actions a managed node agent answers. This is the whole set the node
// itself accepts, so a request with any other action is refused here before a
// process is started: the ssh client is never a general purpose remote shell.
const (
	ActionInventory  = nodeagent.ActionInventory
	ActionInstall    = nodeagent.ActionInstall
	ActionDistribute = nodeagent.ActionDistribute
	ActionPrepare    = nodeagent.ActionPrepare
	ActionResidual   = nodeagent.ActionResidual
	ActionCleanup    = nodeagent.ActionCleanup
)

// maxResponseBytes bounds one answer from a node agent. It is the agent's own
// limit, so a response the node was willing to send is never cut here.
const maxResponseBytes = nodeagent.MaxResponseSize

// validAction says whether this package is willing to send one request at all.
func validAction(action string) error {
	switch action {
	case ActionInventory, ActionInstall, ActionDistribute, ActionPrepare, ActionResidual, ActionCleanup:
		return nil
	case "":
		return fmt.Errorf("managedssh: 请求没有指明动作")
	default:
		return fmt.Errorf("managedssh: 动作 %q 不在受支持的动作之内", action)
	}
}

// Call runs one node agent request on a managed node and returns its answer.
//
// The exchange is the agent's own contract: one line of JSON on stdin, then the
// payload up to EOF, and exactly one JSON document on stdout. Nothing is put on
// a command line: the remote command is the fixed literal that runs the staged
// node agent, and every field of the request travels in the JSON.
//
// The profile must be registered. The registry is authoritative: the fields the
// caller states have to agree with the registration, and anything the caller
// leaves empty is taken from it, so a call cannot reach a host an operator did
// not authorise.
//
// A node that reports a failure in Response.Error is not a failure of the
// transport: both the response and an error are returned, so the caller has the
// node's own answer and knows it failed.
//
// ctx bounds the whole call. A node that stops answering ends with the context,
// not with the control service waiting.
func (m *Manager) Call(ctx context.Context, p Profile, req nodeagent.Request, payload io.Reader) (nodeagent.Response, error) {
	var resp nodeagent.Response
	prof, err := m.resolve(p)
	if err != nil {
		return resp, err
	}
	if err := validAction(req.Action); err != nil {
		return resp, err
	}
	// One node, one root. A request may leave the root to the registration or
	// repeat it; naming a different one is refused, so no call can reach outside
	// the root an operator authorised.
	switch req.Root {
	case "":
		req.Root = prof.Root
	case prof.Root:
	default:
		return resp, fmt.Errorf("managedssh: 请求的根目录 %q 不是节点 %q 登记的 %q",
			req.Root, prof.NodeID, prof.Root)
	}

	argv, err := m.argv(prof, cmdNodeAgent)
	if err != nil {
		return resp, err
	}
	line, err := nodeagent.EncodeRequest(req)
	if err != nil {
		return resp, fmt.Errorf("managedssh: 请求无法编码成一行 JSON: %w", err)
	}
	var body io.Reader = bytes.NewReader(line)
	if payload != nil {
		body = io.MultiReader(bytes.NewReader(line), payload)
	}

	out, err := m.runOne(ctx, argv, body, maxResponseBytes)
	if err != nil {
		return resp, fmt.Errorf("managedssh: 节点 %s 的 %s 请求失败: %w", prof.NodeID, req.Action, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return resp, fmt.Errorf("managedssh: 节点 %s 的 %s 请求没有返回任何 JSON", prof.NodeID, req.Action)
	}
	resp, err = nodeagent.ReadResponse(bytes.NewReader(out))
	if err != nil {
		return nodeagent.Response{}, fmt.Errorf("managedssh: 节点 %s 的回执无法解析: %w", prof.NodeID, err)
	}
	if resp.Error != "" {
		return resp, fmt.Errorf("managedssh: 节点 %s 报告 %s 失败：%s", prof.NodeID, req.Action, resp.Error)
	}
	return resp, nil
}
