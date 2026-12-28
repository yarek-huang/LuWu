package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hcScript 是一个 hc 替身：hc 没有公认的 --version，装的时候就只核摘要。
func hcScript() []byte { return []byte(script("echo hc")) }

// TestInstallRefusesADigestMismatchAndWritesNothing：摘要不符什么都不装，
// 没有入口、没有记录、也没有留下的临时文件。
func TestInstallRefusesADigestMismatchAndWritesNothing(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	payload := hcScript()

	resp := f.handle(n, Request{
		Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion,
		SHA256: strings.Repeat("a", 64),
	}, payload)
	requireCode(t, resp, CodeDigestMismatch)
	if resp.Install != nil {
		t.Fatalf("被拒绝的安装给出了安装结论: %+v", resp.Install)
	}
	if _, err := os.Stat(filepath.Join(BinDir(f.home), PackageHC)); !os.IsNotExist(err) {
		t.Fatalf("摘要不符却留下了入口: %v", err)
	}
	binDir := BinDir(f.home)
	if names := entryNames(t, binDir); len(names) != 0 {
		t.Fatalf("bin 下留下了东西: %v", names)
	}
	if names := entryNames(t, filepath.Join(InstallRoot(f.home), "state")); len(names) != 0 {
		t.Fatalf("state 下留下了安装记录: %v", names)
	}

	// 没有摘要、形态不认识、包不认识、版本不是固定的那一个，都在写盘之前拒绝。
	cases := []struct {
		name string
		req  Request
		code string
	}{
		{"没有摘要", Request{Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion}, CodeDigestMissing},
		{"摘要写法不对", Request{Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion, SHA256: "abc"}, CodeDigestMissing},
		{"不认识的包", Request{Action: ActionInstall, Package: "not-a-package", Version: "1.0.0", SHA256: sha256Hex(payload)}, CodeUnknownPackage},
		{"hc 不是固定版本", Request{Action: ActionInstall, Package: PackageHC, Version: "0.1.24", SHA256: sha256Hex(payload)}, CodeVersionRefused},
		{"版本号写不成路径", Request{Action: ActionInstall, Package: PackageGit, Version: "../2.0.0", SHA256: sha256Hex(payload)}, CodeVersionRefused},
		{"不认识的形态", Request{Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion, SHA256: sha256Hex(payload), Format: "zip"}, CodeFormatRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireCode(t, f.handle(n, tc.req, payload), tc.code)
			if names := entryNames(t, binDir); len(names) != 0 {
				t.Fatalf("被拒绝的安装留下了东西: %v", names)
			}
		})
	}

	// 空负载也是拒绝，不是"装了一个空文件"。
	empty := f.handle(n, Request{
		Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion, SHA256: sha256Hex(nil),
	}, nil)
	requireCode(t, empty, CodePayloadMissing)
	if names := entryNames(t, binDir); len(names) != 0 {
		t.Fatalf("空负载留下了东西: %v", names)
	}
}

// TestInstallIsIdempotentForTheSameVersionAndDigest：同一版本同一摘要重复安装
// 什么都不写（changed=false）；版本与内容绑死，另一个摘要要拒绝。
func TestInstallIsIdempotentForTheSameVersionAndDigest(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	payload := hcScript()
	digest := sha256Hex(payload)
	req := Request{
		Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion, SHA256: digest,
	}

	first := f.handle(n, req, payload)
	requireOK(t, first)
	if first.Install == nil {
		t.Fatalf("安装没有给出结论: %+v", first)
	}
	entry := filepath.Join(BinDir(f.home), PackageHC)
	if first.Install.Path != entry {
		t.Fatalf("安装路径 = %q，期望 %q", first.Install.Path, entry)
	}
	if !first.Install.Changed || !first.Install.Verified || first.Install.Format != FormatFile {
		t.Fatalf("第一次安装的结论不对: %+v", first.Install)
	}
	info, err := os.Stat(entry)
	if err != nil {
		t.Fatalf("入口没有落地: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("入口不可执行: %v", info.Mode().Perm())
	}
	if raw, err := os.ReadFile(entry); err != nil || string(raw) != string(payload) {
		t.Fatalf("入口内容不是那份负载: %q / %v", raw, err)
	}
	// 装完之后工具清单里就看到了这个包（固定版本 + 安装记录都在）。
	if hc := toolNamed(first.Tools, PackageHC); hc == nil || !hc.Available || hc.Version != PinnedHCVersion {
		t.Fatalf("装完之后的 hc 观测不对: %+v", hc)
	}
	// bin 下除了入口没有别的东西（临时文件已经改名，没留副本）。
	if names := entryNames(t, BinDir(f.home)); len(names) != 1 || names[0] != PackageHC {
		t.Fatalf("bin 下留下了别的东西: %v", names)
	}

	// 第二次：同一版本、同一摘要、同一形态 → 不动磁盘。
	second := f.handle(n, req, payload)
	requireOK(t, second)
	if second.Install == nil || second.Install.Changed {
		t.Fatalf("重复安装应当报告 changed=false: %+v", second.Install)
	}
	if !second.Install.Verified || second.Install.SHA256 != digest {
		t.Fatalf("重复安装的结论不对: %+v", second.Install)
	}
	after, err := os.Stat(entry)
	if err != nil {
		t.Fatalf("重复安装之后入口不见了: %v", err)
	}
	if !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("重复安装改写了入口（mtime %s → %s）", info.ModTime(), after.ModTime())
	}

	// 同一版本、另一个摘要：拒绝，绝不覆盖。
	other := []byte(script("echo other"))
	conflict := f.handle(n, Request{
		Action: ActionInstall, Package: PackageHC, Version: PinnedHCVersion, SHA256: sha256Hex(other),
	}, other)
	requireCode(t, conflict, CodeVersionConflict)
	if raw, err := os.ReadFile(entry); err != nil || string(raw) != string(payload) {
		t.Fatalf("版本冲突之后入口被换了: %q / %v", raw, err)
	}

	// 入口被人换掉之后，同一个版本的同一个摘要要能把它装回来。
	mustWriteFile(t, entry, "被换掉的内容\n", 0o755)
	third := f.handle(n, req, payload)
	requireOK(t, third)
	if third.Install == nil || !third.Install.Changed {
		t.Fatalf("入口被换过之后应当重新装: %+v", third.Install)
	}
	if raw, err := os.ReadFile(entry); err != nil || string(raw) != string(payload) {
		t.Fatalf("重新安装没有把入口装回那份负载: %q / %v", raw, err)
	}
}

// TestInstallGitToolchainTar：git 是工具链形态——tar 解进 toolchains/<包>/<版本>/，
// bin/git 是指向其中入口的相对链接；装完能问出版本；重复安装不重写。
func TestInstallGitToolchainTar(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	tarBytes := tarArchive(t,
		tarEntry{name: "bin/git", mode: 0o755, body: script(`case "$1" in
--version) echo "git version 2.50.1"; exit 0;;
esac
exit 0`)},
		tarEntry{name: "share/doc/README", mode: 0o644, body: "工具链\n"},
	)
	digest := sha256Hex(tarBytes)
	req := Request{
		Action: ActionInstall, Package: PackageGit, Version: "2.50.1", SHA256: digest,
	}

	first := f.handle(n, req, tarBytes)
	requireOK(t, first)
	if first.Install == nil {
		t.Fatalf("安装没有给出结论: %+v", first)
	}
	if first.Install.Format != FormatTar {
		t.Fatalf("git 的默认形态应当是 tar，实际 %q", first.Install.Format)
	}
	if !first.Install.Changed || !first.Install.Verified {
		t.Fatalf("第一次安装的结论不对: %+v", first.Install)
	}

	// bin/git 是一条相对链接，指向解出来的入口。
	entry := filepath.Join(BinDir(f.home), PackageGit)
	info, err := os.Lstat(entry)
	if err != nil {
		t.Fatalf("入口没有落地: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("工具链入口不是链接: %v", info.Mode())
	}
	wantTarget := filepath.Join("..", "toolchains", PackageGit, "2.50.1", "bin", PackageGit)
	if target, terr := os.Readlink(entry); terr != nil || target != wantTarget {
		t.Fatalf("入口指向 %q（%v），期望 %q", target, terr, wantTarget)
	}

	// 解出来的工具链在自己那层下面，压缩包里的文件都在。
	toolchain := filepath.Join(InstallRoot(f.home), "toolchains", PackageGit, "2.50.1")
	if _, err := os.Stat(filepath.Join(toolchain, "bin", "git")); err != nil {
		t.Fatalf("工具链里没有入口: %v", err)
	}
	if _, err := os.Stat(filepath.Join(toolchain, "share", "doc", "README")); err != nil {
		t.Fatalf("工具链里少了归档的其它文件: %v", err)
	}
	// toolchains/git 下只有那个版本目录：那份 tar 装完就没人再看，不该留在磁盘上。
	if names := entryNames(t, filepath.Join(InstallRoot(f.home), "toolchains", PackageGit)); len(names) != 1 || names[0] != "2.50.1" {
		t.Fatalf("toolchains/git 下留下了多余的东西: %v", names)
	}
	if names := entryNames(t, BinDir(f.home)); len(names) != 1 || names[0] != PackageGit {
		t.Fatalf("bin 下留下了多余的东西: %v", names)
	}

	// 装完就真的能问出版本：版本来自这个替身自己的 --version。
	gitTool := toolNamed(first.Tools, PackageGit)
	if gitTool == nil || !gitTool.Available || gitTool.Version != "2.50.1" {
		t.Fatalf("装完之后的 git 观测不对: %+v", gitTool)
	}
	// 这个节点的 git 也就变成了它装过的那一个（bin/git 优先于兜底）。
	if got := n.gitBin(); got != entry {
		t.Fatalf("装过 git 之后节点用的 git = %q，期望 %q", got, entry)
	}

	// 重复安装：不重写，报告 changed=false。
	second := f.handle(n, req, tarBytes)
	requireOK(t, second)
	if second.Install == nil || second.Install.Changed {
		t.Fatalf("重复安装应当报告 changed=false: %+v", second.Install)
	}
	if target, terr := os.Readlink(entry); terr != nil || target != wantTarget {
		t.Fatalf("重复安装动了入口: %q / %v", target, terr)
	}

	// 同一个版本、另一份 tar：拒绝，不覆盖已经解出来的树。
	otherTar := tarArchive(t, tarEntry{name: "bin/git", mode: 0o755, body: script(`echo "git version 9.9.9"`)})
	conflict := f.handle(n, Request{
		Action: ActionInstall, Package: PackageGit, Version: "2.50.1", SHA256: sha256Hex(otherTar),
	}, otherTar)
	requireCode(t, conflict, CodeVersionConflict)
	if raw, err := os.ReadFile(filepath.Join(toolchain, "bin", "git")); err != nil || !strings.Contains(string(raw), "2.50.1") {
		t.Fatalf("版本冲突之后工具链被换了: %q / %v", raw, err)
	}

	// 另一个版本全新安装：多出第二个版本目录，入口指到新版本。
	newer := tarArchive(t, tarEntry{name: "bin/git", mode: 0o755, body: script(`echo "git version 2.51.0"`)})
	upgrade := f.handle(n, Request{
		Action: ActionInstall, Package: PackageGit, Version: "2.51.0", SHA256: sha256Hex(newer),
	}, newer)
	requireOK(t, upgrade)
	if upgrade.Install == nil || !upgrade.Install.Changed {
		t.Fatalf("装另一个版本应当报告 changed=true: %+v", upgrade.Install)
	}
	wantNewer := filepath.Join("..", "toolchains", PackageGit, "2.51.0", "bin", PackageGit)
	if target, terr := os.Readlink(entry); terr != nil || target != wantNewer {
		t.Fatalf("升级之后入口指向 %q（%v），期望 %q", target, terr, wantNewer)
	}
	if names := entryNames(t, filepath.Join(InstallRoot(f.home), "toolchains", PackageGit)); len(names) != 2 {
		t.Fatalf("两个版本应当各占一个目录: %v", names)
	}
}

// TestInstallRefusesAToolchainArchiveThatIsNotUsable：越界的条目、保留名、
// 缺 bin/<包>、跑不起来的程序，都在提交之前拒绝，什么都不留下。
func TestInstallRefusesAToolchainArchiveThatIsNotUsable(t *testing.T) {
	cases := []struct {
		name string
		tar  []byte
	}{
		{"条目是绝对路径", tarArchive(t,
			tarEntry{name: "/tmp/luwu-evil", mode: 0o644, body: "x"},
			tarEntry{name: "bin/git", mode: 0o755, body: script(`echo "git version 2.50.1"`)},
		)},
		{"条目带点段", tarArchive(t,
			tarEntry{name: "bin/../../luwu-evil", mode: 0o644, body: "x"},
			tarEntry{name: "bin/git", mode: 0o755, body: script(`echo "git version 2.50.1"`)},
		)},
		{"条目占用了保留名", tarArchive(t,
			tarEntry{name: markerName, mode: 0o644, body: "{}"},
			tarEntry{name: "bin/git", mode: 0o755, body: script(`echo "git version 2.50.1"`)},
		)},
		{"包里没有可执行的 bin/git", tarArchive(t,
			tarEntry{name: "share/other", mode: 0o644, body: "x"},
		)},
		{"入口跑不起来", tarArchive(t,
			tarEntry{name: "bin/git", mode: 0o755, body: script("exit 3")},
		)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := f.node()
			resp := f.handle(n, Request{
				Action: ActionInstall, Package: PackageGit, Version: "2.50.1", SHA256: sha256Hex(tc.tar),
			}, tc.tar)
			requireCode(t, resp, CodePackageInvalid)
			if resp.Install != nil {
				t.Fatalf("被拒绝的安装给出了安装结论: %+v", resp.Install)
			}
			// 版本目录没有落地，暂存目录也没有留下，bin 里没有入口。
			if names := entryNames(t, filepath.Join(InstallRoot(f.home), "toolchains", PackageGit)); len(names) != 0 {
				t.Fatalf("被拒绝的安装留下了工具链: %v", names)
			}
			if names := entryNames(t, BinDir(f.home)); len(names) != 0 {
				t.Fatalf("被拒绝的安装留下了入口: %v", names)
			}
			if names := entryNames(t, filepath.Join(InstallRoot(f.home), "state")); len(names) != 0 {
				t.Fatalf("被拒绝的安装留下了记录: %v", names)
			}
			// 越界的条目没有写到临时根之外（也没有写到安装根之外）。
			if _, err := os.Stat(filepath.Join(f.root, "luwu-evil")); !os.IsNotExist(err) {
				t.Fatalf("越界的条目被解出来了: %v", err)
			}
			if _, err := os.Stat("/tmp/luwu-evil"); !os.IsNotExist(err) {
				t.Fatalf("绝对路径的条目被解出来了: %v", err)
			}
		})
	}
}
