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
		in.HC_SESSION = "work"
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-work.sock`
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatal(err)
		}
		if ep.Address != `\\.\pipe\herdr-core-ana-work.sock` || ep.Source != SourceExplicit {
			t.Fatalf("address = %q (%s)", ep.Address, ep.Source)
		}
		if ep.Session != "work" {
			t.Errorf("session = %q, want the session the address names", ep.Session)
		}
	})

	t.Run("windows explicit pipe for another session is refused", func(t *testing.T) {
		// 同一个账户下每个会话各有一条 core：地址写着 work，选定的会话却是
		// default，那这条地址代表的就不是这次选定的会话。
		in := windowsInput()
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-work.sock`
		ep, err := SelectEndpoint(in)
		if err == nil {
			t.Fatalf("address = %q, want a refusal for another session's core", ep.Address)
		}
		if !strings.Contains(err.Error(), `session "work"`) || !strings.Contains(err.Error(), `not "default"`) {
			t.Errorf("error = %v, want the two sessions named", err)
		}
		if ep.Address != "" {
			t.Errorf("refusal still returned an address: %q", ep.Address)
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
		in.HC_SESSION = "work"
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

// 验收：Windows 管道名不分大小写。同一根管道的另一种写法不能被当成“自定义名字”
// 放过去——前缀、后缀、.holder. 与账户段/会话段的比较一律不分大小写。
func TestSelectEndpointWindowsPipesAreCaseInsensitive(t *testing.T) {
	base := windowsInput()

	// 同一条管道（本账户本会话）的大小写变体：都必须认出来。
	for _, address := range []string{
		`\\.\pipe\herdr-core-ana-default.sock`,
		`\\.\PIPE\herdr-core-ana-default.sock`,
		`\\.\pipe\HERDR-CORE-ANA-DEFAULT.SOCK`,
		`\\.\Pipe\Herdr-Core-Ana-Default.Sock`,
	} {
		t.Run("own pipe "+address, func(t *testing.T) {
			in := base
			in.HC_SOCKET = address
			ep, err := SelectEndpoint(in)
			if err != nil {
				t.Fatalf("select: %v", err)
			}
			if ep.Address != address {
				t.Errorf("address = %q, want it kept as given", ep.Address)
			}
		})
	}

	// 别人的账户与 holder 管道：换了大小写一样要挡下来。
	refused := []struct{ address, want string }{
		{`\\.\pipe\herdr-core-someoneelse-default.sock`, "another account"},
		{`\\.\pipe\HERDR-CORE-SOMEONEELSE-DEFAULT.SOCK`, "another account"},
		{`\\.\pipe\Herdr-Core-SomeoneElse-Default.Sock`, "another account"},
		{`\\.\pipe\herdr-core-ana-default.holder.sock`, "holder pipe"},
		{`\\.\pipe\herdr-core-ana-default.HOLDER.SOCK`, "holder pipe"},
		{`\\.\PIPE\HERDR-CORE-ANA-DEFAULT.Holder.Sock`, "holder pipe"},
	}
	for _, tc := range refused {
		t.Run("refuse "+tc.address, func(t *testing.T) {
			in := base
			in.HC_SOCKET = tc.address
			ep, err := SelectEndpoint(in)
			if err == nil {
				t.Fatalf("address = %q, want a refusal", ep.Address)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if ep.Address != "" {
				t.Errorf("refusal still returned an address: %q", ep.Address)
			}
		})
	}

	// 会话段也按不分大小写比较：同一账户下同一个会话的另一种写法仍是本会话。
	t.Run("own session in another case is accepted", func(t *testing.T) {
		in := base
		in.HC_SESSION = "work"
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-WORK.sock`
		ep, err := SelectEndpoint(in)
		if err != nil {
			t.Fatalf("select: %v", err)
		}
		if ep.Address != in.HC_SOCKET {
			t.Errorf("address = %q", ep.Address)
		}
	})
}

// 验收：保留命名 herdr-core-<账户>-<会话>.sock 的畸形写法一律拒绝——它们长得像
// herdr-core 的管道却指不出一个具体的账户与会话，既不能当自定义名字放行，
// 也不能当成本账户的管道。
func TestSelectEndpointWindowsMalformedReservedNames(t *testing.T) {
	base := windowsInput()

	malformed := []string{
		`\\.\pipe\herdr-core-.sock`,             // 空
		`\\.\pipe\herdr-core-default.sock`,      // 没有账户段
		`\\.\pipe\herdr-core--default.sock`,     // 账户段为空
		`\\.\pipe\herdr-core-ana-.sock`,         // 会话段为空
		`\\.\pipe\herdr-core-an.a-default.sock`, // 账户段不是 ASCII 字母数字
		`\\.\pipe\HERDR-CORE-DEFAULT.SOCK`,      // 大小写变了也还是保留名
		`\\.\pipe\Herdr-Core-Ana-.Sock`,         // 同上，会话段为空
		`\\.\pipe\herdr-core-ana-..sock`,        // 会话段是 ..
		`\\.\pipe\herdr-core-ana-a:b.sock`,      // 会话段里有非法字符
	}
	for _, address := range malformed {
		t.Run("refuse "+address, func(t *testing.T) {
			in := base
			in.HC_SOCKET = address
			ep, err := SelectEndpoint(in)
			if err == nil {
				t.Fatalf("address = %q, want a refusal for a malformed reserved name", ep.Address)
			}
			if !strings.Contains(err.Error(), "malformed") {
				t.Errorf("error = %v, want it to name the malformed name", err)
			}
			if ep.Address != "" {
				t.Errorf("refusal still returned an address: %q", ep.Address)
			}
		})
	}

	// 不是保留命名的自定义管道照旧放行：本包不替它们决定账户与会话。
	for _, address := range []string{
		`\\.\pipe\custom-core.sock`,
		`\\.\pipe\lwu-pipe`,
		`\\.\pipe\herdr-core-ana-default.pipe`, // 后缀不是 .sock：不是 herdr-core 的管道
	} {
		t.Run("custom "+address, func(t *testing.T) {
			in := base
			in.HC_SOCKET = address
			if _, err := SelectEndpoint(in); err != nil {
				t.Fatalf("select: %v", err)
			}
		})
	}

	// 账户名解析不出账户段时，保留命名里的账户段无从比较，一样拒绝。
	t.Run("no account name to compare with", func(t *testing.T) {
		in := base
		in.Username = "..."
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-default.sock`
		_, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "no account name") {
			t.Fatalf("err = %v, want a refusal: 认不出是不是本账户的管道", err)
		}
	})
}

// 验收：地址里不能有 NUL。底层地址都是 NUL 结尾的 C 字符串，中间的 NUL 会把地址
// 截断成另一个名字：核对过的和连上去的就不是同一个地址了。
func TestSelectEndpointRejectsNULInAddress(t *testing.T) {
	t.Run("unix explicit address", func(t *testing.T) {
		in := linuxInput()
		in.HC_SOCKET = "/tmp/core\x00.sock"
		ep, err := SelectEndpoint(in)
		if err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Fatalf("err = %v, want a NUL refusal", err)
		}
		if ep.Address != "" {
			t.Errorf("refusal still returned an address: %q", ep.Address)
		}
	})

	t.Run("unix config address", func(t *testing.T) {
		in := linuxInput()
		in.ConfigSocket = "/tmp/core.sock\x00.other"
		if _, err := SelectEndpoint(in); err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Fatalf("err = %v, want a NUL refusal", err)
		}
	})

	t.Run("unix derived address", func(t *testing.T) {
		// 运行目录里带 NUL：算出来的地址一样不能用。
		in := linuxInput()
		in.XDG_RUNTIME_DIR = "/run/user/1000\x00x"
		if _, err := SelectEndpoint(in); err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Fatalf("err = %v, want a NUL refusal", err)
		}
	})

	t.Run("windows pipe name", func(t *testing.T) {
		in := windowsInput()
		in.HC_SOCKET = `\\.\pipe\herdr-core-ana-default.sock` + "\x00" + `.evil`
		if _, err := SelectEndpoint(in); err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Fatalf("err = %v, want a NUL refusal", err)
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

// 验收：预取消的 ctx 一次都不连接。连接器是这条路径上唯一有副作用的一步，
// 取消了还去开，等于替调用方建一条他马上要放弃、又没有任何句柄的连接。
func TestDialEndpointPreCanceledDoesNotConnect(t *testing.T) {
	conn := &fakeConnector{connect: func(context.Context, Endpoint) (io.ReadWriteCloser, error) {
		t.Error("the connector was called with a pre-canceled context")
		return nil, errors.New("must not connect")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	in := linuxInput()
	in.HC_SOCKET = "/tmp/explicit.sock"
	client, snap, ep, err := DialEndpoint(ctx, "node-a", in, conn)
	if err == nil {
		t.Fatal("want a refusal: nothing must be dialed with a pre-canceled ctx")
	}
	if client != nil {
		t.Fatalf("a pre-canceled dial returned a client: %v", client)
	}
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Errorf("kind = %v, want luwu_timeout", runtime.KindOf(err))
	}
	var luwu *runtime.Error
	if !errors.As(err, &luwu) {
		t.Fatalf("err = %T, want *runtime.Error", err)
	}
	if !errors.Is(luwu.Cause, context.Canceled) {
		t.Errorf("cause = %v, want the caller's cancellation", luwu.Cause)
	}
	if seen := conn.seen(); len(seen) != 0 {
		t.Fatalf("connector called %d times, want 0", len(seen))
	}
	// 端点仍然解析出来了：调用方看得出这条结论是针对哪个地址的。
	if ep.Address != "/tmp/explicit.sock" {
		t.Errorf("endpoint = %q", ep.Address)
	}
	if snap.Node != "node-a" {
		t.Errorf("snapshot node = %q", snap.Node)
	}
}

// 验收：失败时传输被收回**恰好一次**。
//
// 调用方从来看不到连接器交出的传输，所以“收回”这件事只能由 DialEndpoint 做：
// 漏了就是泄漏，重了就是把别人的传输关第二次。两条失败路径都要对上——
// Dial 没有接管传输（ctx 恰好在 Connect 与 Dial 之间到期）时由这里关一次；
// Dial 已经接管（握手超时、握手被拒）时由连接自己关，这里只是收拢。
func TestDialEndpointReclaimsTheTransportExactlyOnce(t *testing.T) {
	// dialThrough 用注入的连接器走 DialEndpoint：交出的传输与地址无关，
	// 全部是内存管道，没有真实地址。
	dialThrough := func(t *testing.T, ctx context.Context, tr io.ReadWriteCloser) (*Client, runtime.CapabilitySnapshot, error) {
		t.Helper()
		conn := &fakeConnector{connect: func(context.Context, Endpoint) (io.ReadWriteCloser, error) {
			return tr, nil
		}}
		in := linuxInput()
		in.HC_SOCKET = "/tmp/explicit.sock"
		client, snap, _, err := DialEndpoint(ctx, "node-a", in, conn)
		if n := len(conn.seen()); n != 1 {
			t.Fatalf("connector called %d times, want exactly 1", n)
		}
		return client, snap, err
	}

	t.Run("ctx ends between Connect and Dial", func(t *testing.T) {
		tr, _ := dialPipe(t, coreAnswer)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		conn := &fakeConnector{connect: func(context.Context, Endpoint) (io.ReadWriteCloser, error) {
			// 连接已经开好，ctx 恰好在 Dial 动手之前到期：Dial 按本地逻辑收拢，
			// 不接管传输（它没有读者，也没有阻塞要解除）。
			cancel()
			return tr, nil
		}}
		in := linuxInput()
		in.HC_SOCKET = "/tmp/explicit.sock"
		client, _, ep, err := DialEndpoint(ctx, "node-a", in, conn)
		if err == nil {
			t.Fatal("want a timeout: the ctx ended before the handshake started")
		}
		if client != nil {
			t.Fatal("a failed dial must not return a client")
		}
		if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
			t.Errorf("kind = %v, want luwu_timeout", runtime.KindOf(err))
		}
		if ep.Address != "/tmp/explicit.sock" {
			t.Errorf("endpoint = %q", ep.Address)
		}
		if n := len(conn.seen()); n != 1 {
			t.Fatalf("connector called %d times, want 1", n)
		}
		// 没有读者：一个字节都不读写，传输却被收回了一次——不能漏。
		time.Sleep(50 * time.Millisecond)
		if reads, read := tr.readCounts(); reads != 0 || read != 0 {
			t.Errorf("reads = %d (%d bytes), want none", reads, read)
		}
		if writes, written, closes := tr.counts(); writes != 0 || written != 0 || closes != 1 {
			t.Fatalf("writes = %d (%d bytes), closes = %d, want 0/0/1", writes, written, closes)
		}
	})

	t.Run("handshake times out", func(t *testing.T) {
		tr, _ := dialPipe(t, coreSilent)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		client, snap, err := dialThrough(t, ctx, tr)
		if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
			t.Fatalf("err = %v, want luwu_timeout", err)
		}
		if client != nil {
			t.Fatal("a timed out dial must not return a client")
		}
		if snap.Node != "node-a" {
			t.Errorf("snapshot node = %q", snap.Node)
		}
		// 连接已经关过传输：这里不能再关第二次。
		if _, _, closes := tr.counts(); closes != 1 {
			t.Fatalf("transport closes = %d, want exactly 1", closes)
		}
	})

	t.Run("handshake is rejected", func(t *testing.T) {
		clientSide, coreSide := net.Pipe()
		tr := newCountingTransport(clientSide)
		core := newScriptCore(t, coreSide)
		core.helloBody = `{"jsonrpc":"2.0","id":1,"error":{"code":32000,` +
			`"message":"protocol generation 2 not supported",` +
			`"data":{"kind":"unsupported_generation","hint":"this core speaks generation 1"}}}`
		core.stayPlain = true
		core.serve()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, snap, err := dialThrough(t, ctx, tr)
		if err == nil {
			t.Fatal("a refused hello must not dial successfully")
		}
		if client != nil {
			t.Fatal("a rejected dial must not return a client")
		}
		if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
			t.Errorf("kind = %v, want luwu_incompatible", runtime.KindOf(err))
		}
		// 拒绝的握手留下的是可用的能力快照；连接本身不再交给调用方。
		if snap.Report.Decision != runtime.Rejected {
			t.Errorf("decision = %s, want rejected", snap.Report.Decision)
		}
		// 握手被拒时连接还活着，收拢它的正是 DialEndpoint 这一次 Close。
		if _, _, closes := tr.counts(); closes != 1 {
			t.Fatalf("transport closes = %d, want exactly 1", closes)
		}
	})

	t.Run("the peer disappears during the handshake", func(t *testing.T) {
		clientSide, coreSide := net.Pipe()
		tr := newCountingTransport(clientSide)
		// 对端一个字节都不答就消失：握手写不出去，连接按不可达收拢。
		_ = coreSide.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := dialThrough(t, ctx, tr)
		if err == nil {
			t.Fatal("a vanished peer must not dial successfully")
		}
		if client != nil {
			t.Fatal("a failed dial must not return a client")
		}
		if _, _, closes := tr.counts(); closes != 1 {
			t.Fatalf("transport closes = %d, want exactly 1", closes)
		}
	})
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
