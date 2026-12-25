package hc0123

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 本文件是端点解析的确定性验收：输入全是假数据（注入的环境快照、假 config 字段、
// 假平台），没有任何真实的套接字、管道、配置文件或进程。

// darwinInput 是一个 macOS 上的注入快照。
func darwinInput() EndpointInput {
	return EndpointInput{
		Node:     "node-a",
		Platform: Darwin,
		Home:     "/Users/ana",
	}
}

// linuxInput 是一个 Linux 上的注入快照。
func linuxInput() EndpointInput {
	return EndpointInput{
		Node:            "node-a",
		Platform:        Linux,
		Home:            "/home/ana",
		XDG_RUNTIME_DIR: "/run/user/1000",
		UID:             1000,
	}
}

// windowsInput 是一个 Windows 上的注入快照。
func windowsInput() EndpointInput {
	return EndpointInput{
		Node:     "node-a",
		Platform: Windows,
		Username: "ana",
	}
}

// 验收：三平台各自的默认端点按固定发行版的规则算出来。
func TestSelectEndpointPerPlatformDefaults(t *testing.T) {
	tests := []struct {
		name       string
		in         EndpointInput
		address    string
		holder     string
		kind       EndpointKind
		source     EndpointSource
		session    string
		mustAssert bool
	}{
		{
			// macOS 没有 XDG_RUNTIME_DIR、/run/user/<uid> 也不存在：落到状态目录。
			name:    "darwin state dir",
			in:      darwinInput(),
			address: "/Users/ana/.local/state/herdr-core/default/default.sock",
			holder:  "/Users/ana/.local/state/herdr-core/default/default.holder.sock",
			kind:    EndpointUnixSocket,
			source:  SourceStateDir,
			session: "default",
		},
		{
			name:    "linux runtime dir",
			in:      linuxInput(),
			address: "/run/user/1000/herdr-core/default.sock",
			holder:  "/run/user/1000/herdr-core/default.holder.sock",
			kind:    EndpointUnixSocket,
			source:  SourceRuntimeDir,
			session: "default",
		},
		{
			// 没有 XDG_RUNTIME_DIR 但有 /run/user/<uid>（某些 ssh 登录）。
			name: "linux run user dir",
			in: EndpointInput{
				Node:       "node-a",
				Platform:   Linux,
				Home:       "/home/ana",
				UID:        501,
				RunUserDir: true,
			},
			address: "/run/user/501/herdr-core/default.sock",
			holder:  "/run/user/501/herdr-core/default.holder.sock",
			kind:    EndpointUnixSocket,
			source:  SourceRuntimeDir,
			session: "default",
		},
		{
			// 两处都没有运行目录：套接字在状态目录里。
			name: "linux state dir fallback",
			in: EndpointInput{
				Node:           "node-a",
				Platform:       Linux,
				Home:           "/home/ana",
				XDG_STATE_HOME: "/var/lib/ana/state",
			},
			address: "/var/lib/ana/state/herdr-core/default/default.sock",
			holder:  "/var/lib/ana/state/herdr-core/default/default.holder.sock",
			kind:    EndpointUnixSocket,
			source:  SourceStateDir,
			session: "default",
		},
		{
			// Windows：管道名按账户与会话命名，账户段只保留 ASCII 字母数字。
			name:    "windows named pipe",
			in:      EndpointInput{Node: "node-a", Platform: Windows, Username: "first.last"},
			address: `\\.\pipe\herdr-core-firstlast-default.sock`,
			holder:  `\\.\pipe\herdr-core-firstlast-default.holder.sock`,
			kind:    EndpointNamedPipe,
			source:  SourceNamedPipe,
			session: "default",
		},
		{
			name: "windows named pipe with session",
			in: EndpointInput{
				Node:       "node-a",
				Platform:   Windows,
				Username:   "ana",
				HC_SESSION: "work",
			},
			address: `\\.\pipe\herdr-core-ana-work.sock`,
			holder:  `\\.\pipe\herdr-core-ana-work.holder.sock`,
			kind:    EndpointNamedPipe,
			source:  SourceNamedPipe,
			session: "work",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ep, err := SelectEndpoint(tc.in)
			if err != nil {
				t.Fatalf("select: %v", err)
			}
			if ep.Address != tc.address {
				t.Errorf("address = %q, want %q", ep.Address, tc.address)
			}
			if ep.HolderAddress != tc.holder {
				t.Errorf("holder = %q, want %q", ep.HolderAddress, tc.holder)
			}
			if ep.Kind != tc.kind {
				t.Errorf("kind = %q, want %q", ep.Kind, tc.kind)
			}
			if ep.Source != tc.source {
				t.Errorf("source = %q, want %q", ep.Source, tc.source)
			}
			if ep.Session != tc.session {
				t.Errorf("session = %q, want %q", ep.Session, tc.session)
			}
			if ep.Node != tc.in.Node {
				t.Errorf("node = %q, want %q", ep.Node, tc.in.Node)
			}
			// 选定的端点永远不是 holder 端点：holder 属于节点进程内部。
			if strings.Contains(endpointBase(ep.Address), ".holder.") {
				t.Errorf("address %q is a holder endpoint", ep.Address)
			}
		})
	}
}

// 验收：优先级是 HC_SOCKET > config socket > 运行目录 > 状态目录，且**不回退**。
func TestSelectEndpointPriorityIsSingleAddress(t *testing.T) {
	t.Run("hc_socket wins over everything", func(t *testing.T) {
		in := linuxInput()
		in.HC_SOCKET = "/tmp/explicit.sock"
		in.ConfigSocket = "/tmp/config.sock"
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatal(err)
		}
		if ep.Address != "/tmp/explicit.sock" || ep.Source != SourceExplicit {
			t.Fatalf("address = %q (%s), want the explicit one", ep.Address, ep.Source)
		}
		if ep.HolderAddress != "/tmp/explicit.holder.sock" {
			t.Errorf("holder = %q", ep.HolderAddress)
		}
	})

	t.Run("config socket wins over runtime dir", func(t *testing.T) {
		in := linuxInput()
		in.ConfigSocket = "/tmp/config.sock"
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatal(err)
		}
		if ep.Address != "/tmp/config.sock" || ep.Source != SourceConfig {
			t.Fatalf("address = %q (%s), want the config one", ep.Address, ep.Source)
		}
	})

	t.Run("windows explicit pipe is not replaced by the discovered one", func(t *testing.T) {
		in := windowsInput()
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-work.sock`
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatal(err)
		}
		if ep.Address != `\\.\pipe\herdr-core-ana-work.sock` || ep.Source != SourceExplicit {
			t.Fatalf("address = %q (%s)", ep.Address, ep.Source)
		}
		if ep.Session != "default" {
			// 地址由调用方指定时，地址本身就是会话选择；这里不改写它。
			t.Errorf("session = %q", ep.Session)
		}
	})
}

// 验收：指定了地址就不会被悄悄绕开。地址不合格时是**报错**，不是换一个来源。
func TestSelectEndpointNeverSilentlyBypassesTheSpecifiedAddress(t *testing.T) {
	base := linuxInput()
	base.ConfigSocket = "/tmp/config.sock"

	tests := []struct {
		name string
		edit func(in *EndpointInput)
		want string
	}{
		{
			name: "relative explicit address",
			edit: func(in *EndpointInput) { in.HC_SOCKET = "t7.sock" },
			want: "not an absolute socket path",
		},
		{
			name: "relative config address",
			edit: func(in *EndpointInput) { in.HC_SOCKET = ""; in.ConfigSocket = "t7.sock" },
			want: "not an absolute socket path",
		},
		{
			name: "explicit holder endpoint",
			edit: func(in *EndpointInput) { in.HC_SOCKET = "/run/user/1000/herdr-core/default.holder.sock" },
			want: "holder endpoint",
		},
		{
			name: "config holder endpoint",
			edit: func(in *EndpointInput) { in.HC_SOCKET = ""; in.ConfigSocket = "/tmp/h.holder.sock" },
			want: "holder endpoint",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.edit(&in)
			ep, err := SelectEndpoint(in)
			if err == nil {
				t.Fatalf("address = %q, want refusal: a bad specified address must not fall back", ep.Address)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if !runtime.IsKind(err, runtime.ErrUnreachable) {
				t.Errorf("kind = %v, want unreachable", runtime.KindOf(err))
			}
			if ep.Address != "" {
				t.Errorf("refusal still returned an address: %q", ep.Address)
			}
		})
	}
}

// 验收：Windows 上的管道按账户与会话隔离，别人的管道与 holder 管道都不是连接目标。
func TestSelectEndpointWindowsAccountAndSessionBoundaries(t *testing.T) {
	base := windowsInput()

	t.Run("another account's pipe is refused", func(t *testing.T) {
		in := base
		in.HC_SOCKET = `\\.\pipe\herdr-core-someoneelse-default.sock`
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "another account") {
			t.Fatalf("err = %v, want refusal for another account", err)
		}
	})

	t.Run("holder pipe is refused", func(t *testing.T) {
		in := base
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-default.holder.sock`
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "holder") {
			t.Fatalf("err = %v, want refusal for a holder pipe", err)
		}
	})

	t.Run("a plain path is not a Windows endpoint", func(t *testing.T) {
		in := base
		in.HC_SOCKET = "/tmp/core.sock"
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "not a named pipe") {
			t.Fatalf("err = %v, want refusal for a non-pipe address", err)
		}
	})

	t.Run("a pipe with a directory separator is refused", func(t *testing.T) {
		in := base
		in.HC_SOCKET = `\\.\pipe\sub\herdr-core-ana-default.sock`
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "single named pipe name") {
			t.Fatalf("err = %v, want refusal for a nested pipe name", err)
		}
	})

	t.Run("our own account's pipe is accepted", func(t *testing.T) {
		in := base
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-work.sock`
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatalf("select: %v", err)
		}
		if ep.Address != in.HC_SOCKET {
			t.Errorf("address = %q", ep.Address)
		}
	})

	t.Run("an account name that resolves to nothing is refused", func(t *testing.T) {
		in := base
		in.Username = "..." // 只保留 ASCII 字母数字后为空
		if ep, err := SelectEndpoint(in); err == nil {
			t.Fatalf("address = %q, want refusal: 没有账户段就不能安全地命名管道", ep.Address)
		}
	})

	t.Run("an explicitly named custom pipe is allowed", func(t *testing.T) {
		// 调用方指定的、不符合 herdr-core 命名规则的管道不是“别人的 core”。
		in := base
		in.HC_SOCKET = `\\.\pipe\custom-core.sock`
		if _, err := SelectEndpoint(in); err != nil {
			t.Fatalf("select: %v", err)
		}
	})
}

// 验收：会话名进目录名与管道名，因此非法名字必须拒绝，而不是拼出路径来。
func TestSelectEndpointSessionNames(t *testing.T) {
	base := darwinInput()

	ok := []struct{ raw, want string }{
		{"", "default"},
		{"  ", "default"},
		{" work ", "work"},
		{"My-Test.1", "My-Test.1"},
	}
	for _, tc := range ok {
		in := base
		in.HC_SESSION = tc.raw
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatalf("session %q: %v", tc.raw, err)
		}
		if ep.Session != tc.want {
			t.Errorf("session %q = %q, want %q", tc.raw, ep.Session, tc.want)
		}
		if !strings.Contains(ep.Address, "/herdr-core/"+tc.want+"/") {
			t.Errorf("address %q does not carry the session %q", ep.Address, tc.want)
		}
	}

	bad := []string{"..", ".", "a/b", `a\b`, "a:b", "a\x00b", "a\tb", "a b/c"}
	for _, raw := range bad {
		in := base
		in.HC_SESSION = raw
		if ep, err := SelectEndpoint(in); err == nil {
			t.Errorf("session %q accepted as %q", raw, ep.Address)
		}
	}
}

// 验收：平台规则是注入的；平台不明或状态目录无从算起时拒绝，不猜。
func TestSelectEndpointRefusesToGuess(t *testing.T) {
	t.Run("unknown platform", func(t *testing.T) {
		in := darwinInput()
		in.Platform = "plan9"
		if _, err := SelectEndpoint(in); err == nil {
			t.Fatal("unknown platform must be refused")
		}
	})

	t.Run("no home and no state home", func(t *testing.T) {
		in := EndpointInput{Node: "node-a", Platform: Darwin}
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "home directory") {
			t.Fatalf("err = %v, want refusal: 不把地址算成 /.local/state", err)
		}
	})
}

// 验收：路径上限按平台与固定发行版一致（地址与 holder 一侧的最长形式都要放得下）。
func TestSelectEndpointPathLengthBoundary(t *testing.T) {
	// 地址 = <state home>/herdr-core/<session>/<session>.sock；
	// 最长形式 = holder 端点（地址去掉 .sock 加 .holder.sock）+ 1 + 8 位十六进制。
	fixed := "/herdr-core/default/default.sock"
	for _, tc := range []struct {
		platform Platform
		max      int
	}{
		{Darwin, maxSocketPathDarwin},
		{Linux, maxSocketPathLinux},
	} {
		// holder 端点比地址长 7 个字节（".holder"），加 1 个点与 8 位十六进制。
		budget := tc.max - len(fixed) - len(".holder") - 1 - holderIDHexLen
		in := EndpointInput{
			Node:           "node-a",
			Platform:       tc.platform,
			XDG_STATE_HOME: "/" + strings.Repeat("a", budget-1),
		}
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatalf("%s: exact bound refused: %v", tc.platform, err)
		}
		if len(ep.Address) != tc.max-len(".holder")-1-holderIDHexLen {
			t.Fatalf("%s: address length = %d", tc.platform, len(ep.Address))
		}
		// 多一个字节就超限。
		in.XDG_STATE_HOME += "a"
		if ep, err := SelectEndpoint(in); err == nil {
			t.Fatalf("%s: over-long path accepted: %q", tc.platform, ep.Address)
		}
	}

	t.Run("windows pipe length limit", func(t *testing.T) {
		in := windowsInput()
		// 管道名 = `\\.\pipe\herdr-core-<账户>-default.sock`；
		// 上限同样按 holder 一侧的最长形式算（地址 + ".holder" + 1 + 8 位十六进制）。
		prefix := `\\.\pipe\herdr-core-`
		suffix := "-default.sock"
		addressCap := maxSocketPathWindows - len(".holder") - 1 - holderIDHexLen
		in.Username = strings.Repeat("u", addressCap-len(prefix)-len(suffix))
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatalf("exact bound refused: %v", err)
		}
		if len(ep.Address) != addressCap {
			t.Fatalf("pipe name length = %d, want %d", len(ep.Address), addressCap)
		}
		// 多一个账户字符就超限。
		in.Username += "u"
		if ep, err := SelectEndpoint(in); err == nil {
			t.Fatalf("over-long pipe name accepted: %d bytes", len(ep.Address))
		}
	})
}

// 验收：端点与节点一一绑定，不跨节点。
func TestEndpointIsBoundToItsNode(t *testing.T) {
	in := darwinInput()
	ep, err := SelectEndpoint(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := ep.CheckNode("node-a"); err != nil {
		t.Fatalf("same node: %v", err)
	}
	if err := ep.CheckNode("node-b"); err == nil {
		t.Fatal("an endpoint of node-a must not serve node-b")
	}
	if err := ep.CheckNode(""); err == nil {
		t.Fatal("an unnamed node must be refused")
	}
}

// fakeConnector 是注入的连接器：它不打开任何真实地址，只把调用记下来并交出一条
// 内存管道（或一个错误）。
type fakeConnector struct {
	mu        sync.Mutex
	endpoints []Endpoint
	connect   func(ctx context.Context, ep Endpoint) (io.ReadWriteCloser, error)
}

func (f *fakeConnector) Connect(ctx context.Context, ep Endpoint) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	f.endpoints = append(f.endpoints, ep)
	f.mu.Unlock()
	if f.connect == nil {
		return nil, errors.New("fake connector: no transport")
	}
	return f.connect(ctx, ep)
}

func (f *fakeConnector) seen() []Endpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Endpoint(nil), f.endpoints...)
}

// 验收：注入的连接器把选定的端点接进既有的 Dial；握手只发生一次。
func TestDialEndpointUsesTheInjectedConnectorOnce(t *testing.T) {
	clientSide, coreSide := net.Pipe()
	core := newScriptCore(t, coreSide)
	core.serve()

	conn := &fakeConnector{connect: func(context.Context, Endpoint) (io.ReadWriteCloser, error) {
		return clientSide, nil
	}}
	in := linuxInput()
	in.HC_SOCKET = "/tmp/explicit.sock"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, snap, ep, err := DialEndpoint(ctx, "node-a", in, conn)
	if err != nil {
		t.Fatalf("dial endpoint: %v", err)
	}
	defer client.Close()
	defer clientSide.Close()

	if sock, _ := core.counts(); sock < 1 {
		t.Fatal("the fake core never saw a hello")
	}
	seen := conn.seen()
	if len(seen) != 1 {
		t.Fatalf("connector called %d times, want exactly 1", len(seen))
	}
	if seen[0].Address != "/tmp/explicit.sock" || seen[0].Node != "node-a" {
		t.Fatalf("connector saw %+v", seen[0])
	}
	if ep.Address != "/tmp/explicit.sock" {
		t.Errorf("returned endpoint = %+v", ep)
	}
	if snap.Node != "node-a" {
		t.Errorf("snapshot node = %q", snap.Node)
	}
	if snap.Report.Decision == runtime.Rejected {
		t.Errorf("snapshot decision = %s (%v)", snap.Report.Decision, snap.Report.Reasons)
	}
}

// 验收：连接器失败就是不可达；不会换下一个来源再试一次。
func TestDialEndpointDoesNotRetryOrFallBack(t *testing.T) {
	boom := errors.New("no such socket")
	conn := &fakeConnector{connect: func(context.Context, Endpoint) (io.ReadWriteCloser, error) {
		return nil, boom
	}}
	in := linuxInput()
	in.HC_SOCKET = "/tmp/explicit.sock"
	in.ConfigSocket = "/tmp/config.sock"

	client, snap, ep, err := DialEndpoint(context.Background(), "node-a", in, conn)
	if err == nil {
		t.Fatal("want an error")
	}
	if client != nil {
		t.Fatal("a failed dial must not return a client")
	}
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Errorf("kind = %v, want unreachable", runtime.KindOf(err))
	}
	if !errors.Is(err, boom) {
		t.Errorf("cause = %v, want the connector error", err)
	}
	seen := conn.seen()
	if len(seen) != 1 {
		t.Fatalf("connector called %d times, want 1 (no fallback)", len(seen))
	}
	if seen[0].Address != "/tmp/explicit.sock" {
		t.Errorf("connector was given %q, want only the specified address", seen[0].Address)
	}
	if ep.Address != "/tmp/explicit.sock" {
		t.Errorf("endpoint = %q", ep.Address)
	}
	if snap.Node != "node-a" {
		t.Errorf("snapshot node = %q", snap.Node)
	}
	if strings.Contains(err.Error(), "/tmp/config.sock") {
		t.Errorf("error mentions the fallback address: %v", err)
	}
}

// 验收：跨节点的输入被拒绝，连接器一次都不被调用。
func TestDialEndpointRefusesAnotherNode(t *testing.T) {
	conn := &fakeConnector{}
	in := darwinInput()
	in.Node = "node-b"
	_, _, ep, err := DialEndpoint(context.Background(), "node-a", in, conn)
	if err == nil {
		t.Fatal("want a refusal")
	}
	if !strings.Contains(err.Error(), "node-b") || !strings.Contains(err.Error(), "node-a") {
		t.Errorf("error = %v", err)
	}
	if len(conn.seen()) != 0 {
		t.Fatalf("connector was called %d times, want 0", len(conn.seen()))
	}
	if ep.Address != "" {
		t.Errorf("refusal returned endpoint %q", ep.Address)
	}
}

// 验收：没有注入连接器就报错，而不是去找一个真实地址连上。
func TestDialEndpointNeedsAConnector(t *testing.T) {
	in := darwinInput()
	_, _, _, err := DialEndpoint(context.Background(), "node-a", in, nil)
	if err == nil || !strings.Contains(err.Error(), "no connector") {
		t.Fatalf("err = %v, want a missing-connector refusal", err)
	}
}

// 验收：端点的错误是可判定的运行时错误，不是裸字符串。
func TestEndpointErrorKind(t *testing.T) {
	in := EndpointInput{Node: "node-a", Platform: Darwin} // 既无 home 也无状态目录
	_, err := SelectEndpoint(in)
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("kind = %v, want unreachable", runtime.KindOf(err))
	}
	var re *runtime.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %T, want *runtime.Error", err)
	}
	if re.Hint != "" {
		t.Errorf("hint = %q, want empty", re.Hint)
	}
}
