// Windows 检出对路径有两套规则，macOS 与 Linux 都看不见，出问题时已经是别人的
// CI 里的事：构建 51737002726 的 win-x64 作业就死在
// `invalid path 'internal/runtime/testdata/aux/cases.json'` 上（#40），因为 `aux`
// 是 Windows 的保留设备名。本文件把「受版本控制的路径里不许有保留名」这条钉在
// 本地：`git ls-files -z` 列出索引里的每一条路径，逐个组件过一遍。
//
// 检查只读索引，不碰网络、不碰用户配置（环境由 internal/gitops 的 Executor 清好：
// 丢掉继承的 GIT_*，`GIT_CONFIG_NOSYSTEM=1` 与 `GIT_CONFIG_GLOBAL=<空设备>` 让
// 用户的 gitconfig 不参与，也不许 git 开口问人）。没有 .git 的源码包跳过。
package ci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// windowsReservedNames 是 Windows 的保留设备名。它们不是「不太好用」，而是
// 根本不能被当成文件名：NTFS 把它们解析成设备，检出这一步就失败。
var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// reservedComponent 判断一个路径组件是不是 Windows 保留设备名。
//
// 判的是**第一个点之前**的那一段（`AUX.txt` 在 Windows 上一样是设备），不分
// 大小写（`aux`、`Aux`、`AUX` 是同一个设备），尾随空格也不算数。
func reservedComponent(component string) bool {
	base := component
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " \t")
	if base == "" {
		return false
	}
	return windowsReservedNames[strings.ToUpper(base)]
}

// reservedComponent 本身得有牙：放宽任何一条（折大小写、看扩展名）都会让它漏。
func TestReservedComponentRecognisesWindowsDeviceNames(t *testing.T) {
	reserved := []string{
		"aux", "AUX", "Aux", "aux.txt", "AUX.json", "Aux .jsonl",
		"con", "CON", "con.go", "prn", "nul", "nul.log",
		"com1", "COM9", "com1.json", "lpt1", "LPT9", "lpt1.txt",
	}
	for _, component := range reserved {
		if !reservedComponent(component) {
			t.Errorf("%q 是 Windows 保留设备名，应当被认出来", component)
		}
	}
	ordinary := []string{
		"auxiliary", "auxdata", "aux-1", "aux_2", "console", "content",
		"nulls", "com10", "com0", "lpt", "lpt10", "claude", "cli-observations",
		"go.mod", "", ".", "..",
	}
	for _, component := range ordinary {
		if reservedComponent(component) {
			t.Errorf("%q 不是 Windows 保留设备名，不该被拦下", component)
		}
	}
}

// trackedPaths 读索引里的每一条路径。`-z` 让 git 原样输出：空格、引号、非 ASCII
// 的路径不会被 C 风格转义成别的字符串，检查才不会看错对象。
func trackedPaths(t *testing.T, root string) []string {
	t.Helper()
	// Executor 用的是干净的 git 环境：不带继承来的 GIT_*，不读用户的 gitconfig，
	// 也不问人。只有起不来 git 才是错误。
	res, err := gitops.Executor{}.Run(context.Background(), root, []string{"ls-files", "-z"})
	if err != nil {
		if errors.Is(err, gitops.ErrGitUnavailable) {
			t.Skipf("这台机器上起不来 git，跳过索引路径检查: %v", err)
		}
		t.Fatalf("git ls-files -z: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("git ls-files -z 退出码 %d：%s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	// Executor 的输出有 1 MiB 上限，截断过的清单会切出半个路径——那时候宁可不说话，
	// 也不能拿半份清单当全份。
	if len(res.Stdout) >= 1<<20 {
		t.Skipf("git ls-files -z 的输出到了 1 MiB 上限，清单可能被截断，跳过")
	}
	var paths []string
	for _, entry := range strings.Split(res.Stdout, "\x00") {
		if entry != "" {
			paths = append(paths, entry)
		}
	}
	return paths
}

// 受版本控制的路径里，任何一级组件都不许是 Windows 保留设备名。
func TestNoTrackedPathComponentIsAWindowsReservedName(t *testing.T) {
	root := repoRoot(t)
	// 源码包（没有 .git）里索引不存在，也就没有「检出」这回事：跳过，不猜。
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Skipf("这棵树没有 .git（源码包），跳过保留名检查: %v", err)
	}
	paths := trackedPaths(t, root)
	// 空清单不算通过：跑错了目录、或者索引读空了，都会得到一个空的清单。
	for _, want := range []string{"go.mod", "internal/ci/workflows_test.go"} {
		if !slices.Contains(paths, want) {
			t.Fatalf("索引里没有 %s（共 %d 条路径）：清单不是这棵树的", want, len(paths))
		}
	}
	for _, path := range paths {
		for _, component := range strings.Split(path, "/") {
			if reservedComponent(component) {
				t.Errorf("%s 的路径组件 %q 是 Windows 保留设备名：Windows 上检出会失败（#40）",
					path, component)
			}
		}
	}
}
