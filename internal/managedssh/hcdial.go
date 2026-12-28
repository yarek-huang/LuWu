package managedssh

import (
	"context"
	"fmt"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// DialHC opens the pinned runtime's own connection to one managed node: the
// fixed ssh argv, the managed credential and the fixed remote command that runs
// the hc installed under the managed bin directory.
//
// A connection reference is a pair — this reference, this node — so asking for
// another node through it is refused before a process is started. An
// unregistered reference is refused for the same reason: nothing was ever
// authorised there.
//
// ctx bounds the connect and the handshake only. Once the handshake has an
// answer, cancelling ctx ends nothing: a session's lifetime is its own. Close
// ends it, and closing reaps the ssh client once.
func (m *Manager) DialHC(ctx context.Context, connectionRef, node string) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	snap := runtime.CapabilitySnapshot{Node: runtime.NodeID(node)}
	if m == nil {
		return nil, snap, ErrClosed
	}
	prof, ok := m.ProfileByRef(connectionRef)
	if !ok {
		return nil, snap, fmt.Errorf("%w: %s 不是已登记的托管连接", ErrNotRegistered, connectionRef)
	}
	if node != "" && node != prof.NodeID {
		return nil, snap, fmt.Errorf("%w: %s 登记给节点 %q，不能用来连接 %q",
			ErrNotRegistered, connectionRef, prof.NodeID, node)
	}
	if err := ctx.Err(); err != nil {
		return nil, snap, fmt.Errorf("managedssh: 连接 %s 之前就已取消: %w", connectionRef, err)
	}
	argv, err := m.argv(prof, cmdHCConnect)
	if err != nil {
		return nil, snap, err
	}
	starter := m.starterFunc()
	p, err := starter(argv)
	if err != nil {
		return nil, snap, fmt.Errorf("managedssh: 无法启动到节点 %s 的 ssh 客户端: %w", prof.NodeID, err)
	}
	conn := &procConn{p: p}
	client, dialed, err := hc0123.Dial(ctx, runtime.NodeID(prof.NodeID), conn)
	if err != nil {
		// The handshake has no answer or was refused: this connection is of no
		// further use. hc0123 may already have closed it, and procConn closes
		// and reaps once either way.
		_ = conn.Close()
		_, hint := conn.stderr()
		reason := hint
		if reason == "" {
			reason = "握手没有完成"
		}
		return nil, dialed, fmt.Errorf("managedssh: 到节点 %s 的托管连接失败（%s）: %w",
			prof.NodeID, reason, err)
	}
	return client, dialed, nil
}
