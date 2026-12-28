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
	// 顺序固定：hc、git、codex、luwu-node。
	wantTools := []string{PackageHC, PackageGit, PackageCodex, PackageLuwuNode}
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
	// 认证检查固定两条：codex-login 与 codex-auth。这台机器上没有凭据，两条都在。
	if len(resp.Auth) != 2 {
		t.Fatalf("认证检查条数 = %d，期望 2: %+v", len(resp.Auth), resp.Auth)
	}
	if resp.Auth[0].Name != "codex-login" || resp.Auth[1].Name != "codex-auth" {
		t.Fatalf("认证检查的顺序 = %q, %q", resp.Auth[0].Name, resp.Auth[1].Name)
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
	if len(again.Auth) != 2 {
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
