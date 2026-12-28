// Package provision is the central assembly of a managed node (issue #60,
// v0.2.0): the control service connects to a node it registered, verifies the
// host key a person pinned, installs the packages the node needs, observes the
// node again, and — for a project repository — brings a fixed commit to a path
// on the node and leaves a pending binding behind.
//
// Three boundaries shape everything here:
//
//   - a managed connection is explicit. Nothing is adopted, scanned into
//     existence or trusted on first use: a profile exists because a person
//     registered a host, a port, an account and a host key they verified
//     themselves, and every job re-checks that pinned key before it writes;
//   - a job is a record before it is a side effect. The request and every step
//     are persisted in one transaction before the first remote call, so a
//     process that dies mid-flight leaves a job in `unknown`, never a silent
//     half-write. A restarted service reconciles that state in its own
//     database only: it never replays a remote write it cannot know the end of;
//   - what the node does is reported, never assumed. The capability snapshot a
//     provisioning job leaves behind comes from a trusted observation of the
//     node; a successful install never confirms an identity, and a distribution
//     leaves a pending binding a person still confirms.
//
// This package owns no transport: internal/managedssh does the SSH side and
// internal/nodeagent the node side, and the types below are that protocol
// itself (aliases, not copies) so nothing here can drift from it.
package provision

import (
	"context"
	"io"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// Profile is the managed connection of one node: what a person registered and
// what every job re-verifies before it writes. It is internal/managedssh's own
// profile: the control service registers the very value it stored, so there is
// one shape of "which node, which host, which pinned host key".
type Profile = managedssh.Profile

// Request and Response are one node agent call, as internal/nodeagent defines
// it — the request line the agent reads on stdin and the one JSON document it
// answers with.
type (
	Request  = nodeagent.Request
	Response = nodeagent.Response
	Tool     = nodeagent.Tool
	// Installation / Distribution are the two conclusions a job reads back.
	Installation = nodeagent.Installation
	Distribution = nodeagent.Distribution
)

// The node agent actions and payload formats this package uses.
const (
	// ActionInventory asks the node what it is and what it has: OS, arch and
	// the coding programs it reports. It writes nothing.
	ActionInventory = nodeagent.ActionInventory
	// ActionInstall installs one package from the payload the control service
	// sends. The node verifies the checksum before it installs anything.
	ActionInstall = nodeagent.ActionInstall
	// ActionDistribute hands the node a bundle at a fixed commit for one path.
	ActionDistribute = nodeagent.ActionDistribute

	// FormatFile is one program's bytes; FormatTar is a git package, which the
	// node unpacks into its own toolchain directory.
	FormatFile = nodeagent.FormatFile
	FormatTar  = nodeagent.FormatTar
)

// Connector is the managed connection layer this package drives. It is exactly
// the managed-connection method set of internal/managedssh.Manager, so the
// wiring layer hands the manager over as is:
//
//	provision.New(provision.Options{Connector: ctrlCfg.ManagedNodes, ...})
//
// Left nil (the default in a build without managed nodes) nothing is enabled:
// every provisioning endpoint answers 503 and no job is ever started.
type Connector interface {
	// Dir is the directory an operator pre-staged the node packages in:
	// <Dir>/packages/linux-{amd64,arm64}/{hc,git,codex} with a .sha256 and a
	// .version beside each. internal/managedssh stages the node agent itself
	// in the same directories under its own name.
	Dir() string
	// Scan reports the host key the node presents, as "algorithm base64". It
	// writes nothing; the caller compares it with the pinned key.
	Scan(ctx context.Context, p Profile) (string, error)
	// Register makes the connection available to Call. The registry is
	// authoritative: a call for a node that was never registered is refused.
	Register(p Profile) error
	// Bootstrap installs the node side of the connection (the agent the calls
	// go to) from the staged package.
	Bootstrap(ctx context.Context, p Profile) error
	// Call issues one node agent call, carrying payload when the action needs
	// one.
	Call(ctx context.Context, p Profile, req Request, payload io.Reader) (Response, error)
}

// compile time proof that the real manager is the connector, so the wiring
// layer cannot hand over something else.
var _ Connector = (*managedssh.Manager)(nil)
