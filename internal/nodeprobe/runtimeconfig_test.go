package nodeprobe

// These tests are about the operator's file, not about any node: every binding
// is checked in memory, and the two transports are injected as a fake launcher
// and a fake connector, so no ssh, hc, node or socket is ever touched.

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// validConfig is the document every acceptance test below starts from: one SSH
// entry point and one local one, each naming its node explicitly.
const validConfig = `{
  "connections": {
    "ssh:box": {
      "node": "node-a",
      "ssh": {"host": "box", "session": "work"}
    },
    "local:here": {
      "node": "node-b",
      "local": {
        "platform": "linux",
        "hc_socket": "/run/user/1000/herdr-core/default.sock",
        "session": "default",
        "home": "/home/ana",
        "xdg_runtime_dir": "/run/user/1000",
        "xdg_state_home": "/home/ana/.local/state",
        "username": "ana",
        "uid": 1000,
        "run_user_dir": true
      }
    }
  }
}`

func TestParseRuntimeConfigAcceptsExplicitBindings(t *testing.T) {
	cfg, err := ParseRuntimeConfig([]byte(validConfig))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	entries := cfg.Entries()
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	// Ordered by connection reference, so the same file always reads the same way.
	if entries[0].ConnectionRef != "local:here" || entries[1].ConnectionRef != "ssh:box" {
		t.Fatalf("entries = %q, %q", entries[0].ConnectionRef, entries[1].ConnectionRef)
	}

	local := entries[0]
	if local.NodeID != "node-b" || local.Local == nil || local.SSH != nil {
		t.Fatalf("local entry = %+v", local)
	}
	if local.Local.NodeID != "node-b" {
		t.Fatalf("local target node = %q", local.Local.NodeID)
	}
	in := local.Local.Input
	if in.Platform != hc0123.Linux || in.HC_SOCKET != "/run/user/1000/herdr-core/default.sock" ||
		in.HC_SESSION != "default" || in.Home != "/home/ana" ||
		in.XDG_RUNTIME_DIR != "/run/user/1000" || in.XDG_STATE_HOME != "/home/ana/.local/state" ||
		in.Username != "ana" || in.UID != 1000 || !in.RunUserDir {
		t.Fatalf("local endpoint input = %+v", in)
	}
	// The node is filled in from the entry, never from the file twice.
	if in.Node != "" {
		t.Fatalf("the local input must not name a node of its own: %q", in.Node)
	}

	ssh := entries[1]
	if ssh.NodeID != "node-a" || ssh.SSH == nil || ssh.Local != nil {
		t.Fatalf("ssh entry = %+v", ssh)
	}
	if ssh.SSH.HostAlias != "box" || ssh.SSH.Session != "work" || ssh.SSH.NodeID != "node-a" {
		t.Fatalf("ssh target = %+v", ssh.SSH)
	}

	if refs := cfg.Refs(); refs["node-a"] != "ssh:box" || refs["node-b"] != "local:here" || len(refs) != 2 {
		t.Fatalf("Refs() = %v", refs)
	}
	if nodes := cfg.Nodes(); len(nodes) != 2 || nodes[0] != "node-a" || nodes[1] != "node-b" {
		t.Fatalf("Nodes() = %v", nodes)
	}
}

func TestParseRuntimeConfigRefuses(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{
			name: "an unknown top level field",
			doc:  `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "box"}}}, "extra": 1}`,
			want: "extra",
		},
		{
			name: "an unknown field inside an entry",
			doc:  `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "box", "port": 22}}}}`,
			want: "port",
		},
		{
			name: "an unknown field inside a local endpoint",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"platform": "linux", "hc_socket": "/tmp/a.sock", "env": "PATH"}}}}`,
			want: "env",
		},
		{
			name: "the same connection reference twice",
			doc: `{"connections": {
				"ssh:box": {"node": "node-a", "ssh": {"host": "box"}},
				"ssh:box": {"node": "node-b", "ssh": {"host": "other"}}
			}}`,
			want: "ssh:box",
		},
		{
			name: "both transports on one reference",
			doc:  `{"connections": {"ref": {"node": "node-a", "ssh": {"host": "box"}, "local": {"platform": "linux", "hc_socket": "/tmp/a.sock"}}}}`,
			want: "ssh",
		},
		{
			name: "no transport at all",
			doc:  `{"connections": {"ref": {"node": "node-a"}}}`,
			want: "ssh",
		},
		{
			name: "one node bound twice",
			doc: `{"connections": {
				"ssh:a": {"node": "node-a", "ssh": {"host": "box"}},
				"ssh:b": {"node": "node-a", "ssh": {"host": "other"}}
			}}`,
			want: "node-a",
		},
		{
			name: "no node on an entry",
			doc:  `{"connections": {"ssh:box": {"ssh": {"host": "box"}}}}`,
			want: "节点",
		},
		{
			name: "an empty connection reference",
			doc:  `{"connections": {"": {"node": "node-a", "ssh": {"host": "box"}}}}`,
			want: "连接引用",
		},
		{
			name: "a connection reference with a space",
			doc:  `{"connections": {"ssh box": {"node": "node-a", "ssh": {"host": "box"}}}}`,
			want: "连接引用",
		},
		{
			name: "a host alias that reads as an option",
			doc:  `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "-oProxyCommand=sh"}}}}`,
			want: "SSH 主机别名",
		},
		{
			name: "a host alias that names another user or port",
			doc:  `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "ana@box"}}}}`,
			want: "SSH 主机别名",
		},
		{
			name: "a session name that could be a path",
			doc:  `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "box", "session": "../x"}}}}`,
			want: "会话名",
		},
		{
			name: "an unknown platform",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"platform": "plan9", "hc_socket": "/tmp/a.sock"}}}}`,
			want: "platform",
		},
		{
			name: "a platform that is not given",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"hc_socket": "/tmp/a.sock"}}}}`,
			want: "platform",
		},
		{
			name: "a local endpoint with no address and no way to compute one",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"platform": "linux"}}}}`,
			want: "state directory",
		},
		{
			name: "a relative socket path",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"platform": "linux", "hc_socket": "a.sock"}}}}`,
			want: "absolute",
		},
		{
			name: "a holder endpoint",
			doc:  `{"connections": {"local:me": {"node": "node-a", "local": {"platform": "linux", "hc_socket": "/run/herdr-core/default.holder.sock"}}}}`,
			want: "holder",
		},
		{
			name: "a socket path over the platform limit",
			doc: `{"connections": {"local:me": {"node": "node-a", "local": {
				"platform": "darwin", "hc_socket": "/tmp/` + strings.Repeat("a", 120) + `.sock"}}}}`,
			want: "too long",
		},
		{
			name: "a windows pipe for another account",
			doc: `{"connections": {"local:me": {"node": "node-a", "local": {
				"platform": "windows", "hc_socket": "\\\\.\\pipe\\herdr-core-other-default.sock",
				"username": "ana", "session": "default"}}}}`,
			want: "another account",
		},
		{
			name: "no connections at all",
			doc:  `{"connections": {}}`,
			want: "connections",
		},
		{
			name: "no connections field",
			doc:  `{}`,
			want: "connections",
		},
		{
			name: "not an object",
			doc:  `[]`,
			want: "解码",
		},
		{
			name: "not JSON",
			doc:  `connections: ssh:box`,
			want: "解码",
		},
		{
			name: "two documents in one file",
			doc:  validConfig + "\n" + validConfig,
			want: "JSON 文档",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRuntimeConfig([]byte(tc.doc))
			if err == nil {
				t.Fatalf("accepted: %s", tc.doc)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to mention %q", err.Error(), tc.want)
			}
		})
	}
}

// TestLoadRuntimeConfigFailsOnAMissingFile: a configuration that is not there is
// a start that fails. A service running with a configuration it could not read
// would look wired and reach nothing.
func TestLoadRuntimeConfigFailsOnAMissingFile(t *testing.T) {
	if _, err := LoadRuntimeConfig(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("a missing configuration file was accepted")
	}
	path := filepath.Join(t.TempDir(), "runtime.json")
	if err := os.WriteFile(path, []byte(validConfig), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := LoadRuntimeConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
}

// fakeConnector opens an in-memory transport on a resolved local endpoint. It is
// the whole of what a local endpoint needs in a test: no socket, no pipe.
type fakeConnector struct {
	mu   sync.Mutex
	eps  []hc0123.Endpoint
	core *sim.Core
}

func (c *fakeConnector) Connect(_ context.Context, ep hc0123.Endpoint) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	c.eps = append(c.eps, ep)
	core := c.core
	if core == nil {
		core = sim.NewCore()
		c.core = core
	}
	c.mu.Unlock()
	client, server := net.Pipe()
	go core.Serve(server)
	return client, nil
}

func (c *fakeConnector) endpoints() []hc0123.Endpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]hc0123.Endpoint(nil), c.eps...)
}

// TestRuntimeConfigBuildRoutesByReference: the probe routes each connection
// reference to the transport it was bound to, and a reference that was never
// bound is unavailable rather than tried on both.
func TestRuntimeConfigBuildRoutesByReference(t *testing.T) {
	cfg, err := ParseRuntimeConfig([]byte(validConfig))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	f := &fakeSSH{t: t}
	conn := &fakeConnector{}
	probe, err := cfg.Build(
		SSHOptions{Start: f.launch, Attempts: 1, Backoff: time.Millisecond},
		LocalOptions{Connector: conn},
	)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sshObs, err := probe.Observe(ctx, Request{NodeID: "node-a", ConnectionRef: "ssh:box"})
	if err != nil {
		t.Fatalf("observe over ssh: %v", err)
	}
	if !sshObs.IdentityConfirmed || sshObs.Result != "pass" {
		t.Fatalf("ssh observation = %+v", sshObs)
	}
	if len(f.argvList()) != 1 {
		t.Fatalf("ssh starts = %d, want 1", len(f.argvList()))
	}

	localObs, err := probe.Observe(ctx, Request{NodeID: "node-b", ConnectionRef: "local:here"})
	if err != nil {
		t.Fatalf("observe over the local endpoint: %v", err)
	}
	if !localObs.IdentityConfirmed {
		t.Fatalf("local observation = %+v", localObs)
	}
	eps := conn.endpoints()
	if len(eps) != 1 || eps[0].Address != "/run/user/1000/herdr-core/default.sock" {
		t.Fatalf("local endpoints dialled = %+v", eps)
	}
	if eps[0].Source != hc0123.SourceExplicit {
		t.Fatalf("endpoint source = %q, want the explicit HC_SOCKET", eps[0].Source)
	}

	// A reference nobody bound is unavailable, and neither transport is tried.
	if _, err := probe.Observe(ctx, Request{NodeID: "node-a", ConnectionRef: "ssh:nope"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unbound reference = %v, want ErrUnavailable", err)
	}
	// A reference bound to one node is not a way to reach another.
	if _, err := probe.Observe(ctx, Request{NodeID: "node-b", ConnectionRef: "ssh:box"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cross-node reference = %v, want ErrUnavailable", err)
	}
	if len(f.argvList()) != 1 || len(conn.endpoints()) != 1 {
		t.Fatal("a refused reference dialled something")
	}
}

// TestRuntimeConfigBuildRefusesALocalEntryWithoutTransport: a local entry point
// needs a connector. Without one the build is refused here rather than showing up
// later as a node that never answers.
func TestRuntimeConfigBuildRefusesALocalEntryWithoutTransport(t *testing.T) {
	cfg, err := ParseRuntimeConfig([]byte(validConfig))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := cfg.Build(SSHOptions{}, LocalOptions{}); err == nil {
		t.Fatal("a local entry point was built with no local transport")
	}
}

// TestRuntimeConfigBuildsOnlyTheTransportsItNeeds: a configuration with only SSH
// entry points has no local transport at all.
func TestRuntimeConfigBuildsOnlyTheTransportsItNeeds(t *testing.T) {
	doc := `{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "box"}}}}`
	cfg, err := ParseRuntimeConfig([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	f := &fakeSSH{t: t}
	probe, err := cfg.Build(SSHOptions{Start: f.launch, Attempts: 1}, LocalOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if probe == nil {
		t.Fatal("no probe was built")
	}
	if _, err := probe.Observe(context.Background(), Request{NodeID: "node-a", ConnectionRef: "local:here"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unbound reference = %v, want ErrUnavailable", err)
	}
}
