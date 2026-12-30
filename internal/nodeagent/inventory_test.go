package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// toolNamed 按名字挑出一条工具观测（顺序是固定的，但判定按名字读）。
func toolNamed(tools []Tool, name string) *Tool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

// authNamed 按名字挑出一条认证检查。
func authNamed(checks []AuthCheck, name string) *AuthCheck {
	for i := range checks {
		if checks[i].Name == name {
			return &checks[i]
		}
	}
	return nil
}

// TestInventoryReportsEveryToolAndCheckEvenWhenAbsent：受管工具与本地认证检查
// 每次都出现，缺哪一条都会让"没有那个工具"和"没检查过"变成同一个样子。
func TestInventoryReportsEveryToolAndCheckEvenWhenAbsent(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	resp := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, resp)
	if resp.Action != ActionInventory {
		t.Fatalf("响应没有回显动作: %q", resp.Action)
	}
	if resp.AgentVersion != AgentVersion {
		t.Fatalf("代理版本 = %q，期望 %q", resp.AgentVersion, AgentVersion)
	}
	// 顺序固定：hc、git、codex、claude、pi、luwu-node。
	wantTools := []string{PackageHC, PackageGit, PackageCodex, ToolClaude, ToolPi, PackageLuwuNode}
	if len(resp.Tools) != len(wantTools) {
		t.Fatalf("工具条数 = %d，期望 %d", len(resp.Tools), len(wantTools))
	}
	for i, name := range wantTools {
		if resp.Tools[i].Name != name {
			t.Fatalf("第 %d 条工具 = %q，期望 %q", i, resp.Tools[i].Name, name)
		}
		if resp.Tools[i].Available {
			t.Fatalf("沙盒里什么都没装，%s 却被报成可用: %+v", name, resp.Tools[i])
		}
	}
	// 认证检查固定四条：codex-login、codex-auth、claude-auth、pi-auth。这台机器上
	// 没有凭据，四条都在。
	if len(resp.Auth) != 4 {
		t.Fatalf("认证检查条数 = %d，期望 4: %+v", len(resp.Auth), resp.Auth)
	}
	wantAuth := []string{"codex-login", "codex-auth", "claude-auth", "pi-auth"}
	for i, name := range wantAuth {
		if resp.Auth[i].Name != name {
			t.Fatalf("认证检查第 %d 条 = %q，期望 %q", i, resp.Auth[i].Name, name)
		}
	}
	for _, check := range resp.Auth {
		if check.Present {
			t.Fatalf("沙盒里没有凭据，%s 却报成有: %+v", check.Name, check)
		}
	}
	if login := authNamed(resp.Auth, "codex-login"); login == nil ||
		!strings.Contains(login.Detail, "status=codex-not-found") {
		t.Fatalf("没装 codex 时的登录检查不对: %+v", login)
	}
	// 这个包不看 ~/.ssh：那里放着一把私钥，观测里也不该出现与它有关的检查。
	if got := authNamed(resp.Auth, "git-ssh-key"); got != nil {
		t.Fatalf("response 里出现了与 ~/.ssh 有关的检查: %+v", got)
	}
	mustWriteFile(t, filepath.Join(f.home, ".ssh", "id_ed25519"), "PRIVATE-KEY-NEVER-READ\n", 0o600)
	again := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, again)
	if len(again.Auth) != 4 {
		t.Fatalf("放了 ~/.ssh 之后认证检查变了: %+v", again.Auth)
	}
	if got := authNamed(again.Auth, "git-ssh-key"); got != nil {
		t.Fatalf("~/.ssh 被检查了: %+v", got)
	}
	// 凭据内容一个字都不进响应与证据。
	for _, line := range append(append([]string{}, again.Evidence...), responseText(t, again)...) {
		if strings.Contains(line, "PRIVATE-KEY-NEVER-READ") {
			t.Fatalf("私钥内容漏进了响应: %q", line)
		}
	}
}

// TestInventoryReportsCodexUnavailableWhenLoginStatusFails：装得上不等于能用。
// `codex login status` 失败时，工具不可用，检查也说没登录。
func TestInventoryReportsCodexUnavailableWhenLoginStatusFails(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	codex := []byte(script(`case "$1" in
--version) echo "codex-cli 0.20.0"; exit 0;;
login) exit 1;;
esac
exit 0`))
	installed := f.handle(n, Request{
		Action: ActionInstall, Package: PackageCodex, Version: "0.20.0", SHA256: sha256Hex(codex),
	}, codex)
	requireOK(t, installed)
	if installed.Install == nil || !installed.Install.Changed {
		t.Fatalf("codex 应当装得上: %+v", installed.Install)
	}
	// 装完那一刻的观测里它就已经不算可用了。
	if tool := toolNamed(installed.Tools, PackageCodex); tool == nil || tool.Available {
		t.Fatalf("登录状态失败的 codex 被报成了可用: %+v", tool)
	}

	resp := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, resp)
	tool := toolNamed(resp.Tools, PackageCodex)
	if tool == nil {
		t.Fatalf("响应里没有 codex 这一条: %+v", resp.Tools)
	}
	if tool.Available {
		t.Fatalf("`codex login status` 失败了，codex 却被报成可用: %+v", tool)
	}
	if tool.Version != "0.20.0" {
		t.Fatalf("codex 版本 = %q，期望 0.20.0", tool.Version)
	}
	if !strings.Contains(tool.Detail, "login=required") {
		t.Fatalf("codex 的说明里没有说清要登录: %q", tool.Detail)
	}
	login := authNamed(resp.Auth, "codex-login")
	if login == nil {
		t.Fatalf("没有 codex-login 这条检查: %+v", resp.Auth)
	}
	if login.Present {
		t.Fatalf("登录状态失败却报成已登录: %+v", login)
	}
	if !strings.Contains(login.Detail, "status=not-logged-in") || !strings.Contains(login.Detail, "exit=1") {
		t.Fatalf("登录检查的说明不对: %q", login.Detail)
	}
}

// TestInventoryRequiresCodexVersionAndLoginToAgree：登录状态子命令说成功还不够，
// `--version` 也得真跑得起来——两件事都成立才算可用。
func TestInventoryRequiresCodexVersionAndLoginToAgree(t *testing.T) {
	cases := []struct {
		name      string
		boxy      string
		available bool
		loggedIn  bool
		detail    string
	}{
		{
			name: "登录与版本都成功",
			boxy: script(`case "$1" in
--version) echo "codex-cli 0.20.0"; exit 0;;
login) exit 0;;
esac
exit 0`),
			available: true,
			loggedIn:  true,
		},
		{
			name: "登录成功但版本问不出来",
			boxy: script(`case "$1" in
--version) exit 1;;
login) exit 0;;
esac
exit 0`),
			// 登录这一条照实报成功（工具自己说登录了），但工具整体不算可用：
			// `--version` 都起不来的 codex 不该因为登录状态说成功就被当成本事。
			available: false,
			loggedIn:  true,
			detail:    "runnable=false",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := f.node()
			// 直接放进受管入口：这一条测的是观测，不是安装。
			mustWriteFile(t, filepath.Join(BinDir(f.home), PackageCodex), tc.boxy, 0o755)

			resp := f.handle(n, Request{Action: ActionInventory}, nil)
			requireOK(t, resp)
			tool := toolNamed(resp.Tools, PackageCodex)
			if tool == nil {
				t.Fatalf("没有 codex 这一条: %+v", resp.Tools)
			}
			if tool.Available != tc.available {
				t.Fatalf("codex 可用 = %v，期望 %v（说明 %q）", tool.Available, tc.available, tool.Detail)
			}
			login := authNamed(resp.Auth, "codex-login")
			if login == nil {
				t.Fatalf("没有 codex-login 这条检查: %+v", resp.Auth)
			}
			if login.Present != tc.loggedIn {
				t.Fatalf("codex-login present = %v，期望 %v: %+v", login.Present, tc.loggedIn, login)
			}
			if tc.detail != "" && !strings.Contains(tool.Detail, tc.detail) {
				t.Fatalf("codex 的说明里没有 %q: %q", tc.detail, tool.Detail)
			}
		})
	}
}

// TestProbeHandsTheToolTheNodesOwnHome：探针把树放在临时家目录里时，交给工具的
// HOME 也是那一个——否则一次 inventory 就会让工具去读真实用户的凭据。
func TestProbeHandsTheToolTheNodesOwnHome(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	seen := filepath.Join(f.home, "seen-home.txt")
	codex := []byte(script(`case "$1" in
--version) echo "codex-cli 0.20.0"; exit 0;;
esac
echo "$HOME" > "` + seen + `"
exit 0`))
	mustWriteFile(t, filepath.Join(BinDir(f.home), PackageCodex), string(codex), 0o755)

	resp := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, resp)
	if tool := toolNamed(resp.Tools, PackageCodex); tool == nil || !tool.Available {
		t.Fatalf("替身 codex 应当可用: %+v", tool)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("替身没有被跑到: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != f.home {
		t.Fatalf("探针交给工具的 HOME = %q，期望这台节点的家目录 %q", got, f.home)
	}
}

// TestInventoryReportsCredentialFilesWithoutReadingThem：凭据文件只按存在性与
// 权限位回答，内容不进响应，宽权限照实说出来。
func TestInventoryReportsCredentialFilesWithoutReadingThem(t *testing.T) {
	cases := []struct {
		name    string
		mode    os.FileMode
		present bool
		detail  string
	}{
		{"只有所有者能读", 0o600, true, "mode=0600"},
		{"同机其他用户也能读", 0o644, true, "group_or_world_accessible=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := f.node()
			mustWriteFile(t, codexAuthPath(f.home), "SECRET-TOKEN-NEVER-READ\n", tc.mode)
			if err := os.Chmod(codexAuthPath(f.home), tc.mode); err != nil {
				t.Fatalf("chmod: %v", err)
			}

			resp := f.handle(n, Request{Action: ActionInventory}, nil)
			requireOK(t, resp)
			check := authNamed(resp.Auth, "codex-auth")
			if check == nil {
				t.Fatalf("没有 codex-auth 这条检查: %+v", resp.Auth)
			}
			if check.Present != tc.present {
				t.Fatalf("codex-auth present = %v，期望 %v: %+v", check.Present, tc.present, check)
			}
			if !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("codex-auth 的说明 = %q，期望含有 %q", check.Detail, tc.detail)
			}
			for _, line := range responseText(t, resp) {
				if strings.Contains(line, "SECRET-TOKEN-NEVER-READ") {
					t.Fatalf("凭据内容漏进了响应: %q", line)
				}
			}
		})
	}

	t.Run("凭据位置上是一条链接就不算有凭据", func(t *testing.T) {
		f := newFixture(t)
		n := f.node()
		elsewhere := filepath.Join(f.root, "elsewhere.json")
		mustWriteFile(t, elsewhere, "SECRET\n", 0o600)
		mustMkdirAll(t, filepath.Dir(codexAuthPath(f.home)), 0o755)
		if err := os.Symlink(elsewhere, codexAuthPath(f.home)); err != nil {
			t.Fatalf("建链接: %v", err)
		}
		resp := f.handle(n, Request{Action: ActionInventory}, nil)
		requireOK(t, resp)
		check := authNamed(resp.Auth, "codex-auth")
		if check == nil || check.Present {
			t.Fatalf("指向别处的凭据链接被当成了有凭据: %+v", check)
		}
		if !strings.Contains(check.Detail, "symlink=true") {
			t.Fatalf("凭据链接没有在说明里说清: %q", check.Detail)
		}
	})
}

// TestInventoryProbesClaudeAndPi：claude 与 pi 只在节点上观测，不进受管包清单；
// 找到可执行文件并且 --version 起得来才算可用，起不来就照实报不可用并说明原因。
func TestInventoryProbesClaudeAndPi(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		version   string
		script    string
		available bool
		detail    string
		wantVer   string
	}{
		{
			name: "claude 版本可问", tool: ToolClaude, script: script(`case "$1" in
--version) echo "2.1.7 (Claude Code)"; exit 0;;
esac
exit 0`),
			available: true, wantVer: "2.1.7",
		},
		{
			name: "pi 版本可问", tool: ToolPi, script: script(`case "$1" in
--version) echo "pi 0.42.0"; exit 0;;
esac
exit 0`),
			available: true, wantVer: "0.42.0",
		},
		{
			name: "claude 起不来", tool: ToolClaude, script: script(`case "$1" in
--version) exit 1;;
esac
exit 0`),
			available: false, detail: "runnable=false",
		},
		{
			name: "pi 起不来", tool: ToolPi, script: script(`exit 127`),
			available: false, detail: "runnable=false",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := f.node()
			mustWriteFile(t, filepath.Join(BinDir(f.home), tc.tool), tc.script, 0o755)

			resp := f.handle(n, Request{Action: ActionInventory}, nil)
			requireOK(t, resp)
			tool := toolNamed(resp.Tools, tc.tool)
			if tool == nil {
				t.Fatalf("没有 %s 这一条: %+v", tc.tool, resp.Tools)
			}
			if tool.Available != tc.available {
				t.Fatalf("%s 可用 = %v，期望 %v（说明 %q）", tc.tool, tool.Available, tc.available, tool.Detail)
			}
			if tc.wantVer != "" && tool.Version != tc.wantVer {
				t.Fatalf("%s 版本 = %q，期望 %q", tc.tool, tool.Version, tc.wantVer)
			}
			if tc.detail != "" && !strings.Contains(tool.Detail, tc.detail) {
				t.Fatalf("%s 的说明里没有 %q: %q", tc.tool, tc.detail, tool.Detail)
			}
			if !strings.Contains(tool.Detail, "source=install") {
				t.Fatalf("%s 没有报告来源: %q", tc.tool, tool.Detail)
			}
		})
	}
}

// TestInventoryProbesClaudeAndPiFromPath：受管入口里没有时，PATH 上的同名可执行
// 文件也算找到；受管入口优先。没有可执行文件时报 path=none。
func TestInventoryProbesClaudeAndPiFromPath(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	// 夹具把 PATH 收成沙盒里的一条（见 newFixture）。
	mustWriteFile(t, filepath.Join(f.root, "sandbox-bin", ToolClaude), script(`echo "1.0.0"`), 0o755)

	resp := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, resp)
	tool := toolNamed(resp.Tools, ToolClaude)
	if tool == nil || !tool.Available {
		t.Fatalf("PATH 上的 claude 没有被探到: %+v", tool)
	}
	if !strings.Contains(tool.Detail, "source=path") || tool.Version != "1.0.0" {
		t.Fatalf("PATH 上的 claude 说明不对: %+v", tool)
	}
	if pi := toolNamed(resp.Tools, ToolPi); pi == nil || pi.Available || !strings.Contains(pi.Detail, "path=none") {
		t.Fatalf("没有 pi 时应当报不可用: %+v", pi)
	}
}

// TestInventoryReportsClaudeAndPiCredentials：claude 与 pi 的凭据文件只按存在性与
// 权限位观测，不读内容，也不影响工具是否可用。
func TestInventoryReportsClaudeAndPiCredentials(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	mustWriteFile(t, claudeAuthPath(f.home), "CLAUDE-SECRET-NEVER-READ\n", 0o600)
	if err := os.Chmod(claudeAuthPath(f.home), 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	mustWriteFile(t, piAuthPath(f.home), "PI-SECRET-NEVER-READ\n", 0o644)
	if err := os.Chmod(piAuthPath(f.home), 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	resp := f.handle(n, Request{Action: ActionInventory}, nil)
	requireOK(t, resp)
	claude := authNamed(resp.Auth, "claude-auth")
	if claude == nil || !claude.Present {
		t.Fatalf("claude-auth 没有被报成有凭据: %+v", claude)
	}
	if !strings.Contains(claude.Detail, "mode=0600") {
		t.Fatalf("claude-auth 的说明 = %q", claude.Detail)
	}
	pi := authNamed(resp.Auth, "pi-auth")
	if pi == nil || !pi.Present {
		t.Fatalf("pi-auth 没有被报成有凭据: %+v", pi)
	}
	if !strings.Contains(pi.Detail, "mode=0644") || !strings.Contains(pi.Detail, "group_or_world_accessible=true") {
		t.Fatalf("pi-auth 的说明 = %q", pi.Detail)
	}
	// 凭据文件在，不代表工具可用：没有可执行文件时 claude/pi 仍然不可用。
	if tool := toolNamed(resp.Tools, ToolClaude); tool == nil || tool.Available {
		t.Fatalf("只有凭据文件没有可执行文件，claude 不该被报成可用: %+v", tool)
	}
	for _, line := range responseText(t, resp) {
		if strings.Contains(line, "SECRET-NEVER-READ") {
			t.Fatalf("凭据内容漏进了响应: %q", line)
		}
	}
}

// TestClaudeAndPiAreNotInstallable：探测用的 claude/pi 不进受管包清单，install 仍然
// 只认原来那几个包名。
func TestClaudeAndPiAreNotInstallable(t *testing.T) {
	for _, name := range []string{ToolClaude, ToolPi} {
		if _, ok := managedPackages[name]; ok {
			t.Fatalf("%s 不应该在 managedPackages 里", name)
		}
	}
	f := newFixture(t)
	n := f.node()
	body := []byte("whatever")
	resp := f.handle(n, Request{
		Action: ActionInstall, Package: ToolClaude, Version: "1.0.0", SHA256: sha256Hex(body),
	}, body)
	requireCode(t, resp, CodeUnknownPackage)
}
