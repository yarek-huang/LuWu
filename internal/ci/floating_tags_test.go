// Behaviour checks for .github/scripts/should-tag-floating.mjs (#93).
//
// The script decides whether a published release may move the floating tags
// (latest / <major>.<minor> / <major>). These tests run it the way
// publish-image.yml does — VERSION and PRERELEASE through the environment,
// the releases JSON on stdin, the answer in $GITHUB_OUTPUT — and cover the
// cases the old releases/latest check got wrong: a backfilled old release
// (0.2.3 published after 0.2.4), a prerelease, and a normal newer release.
package ci

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// withEnvOverrides drops the given keys from base and appends the pairs, so a
// variable already set in the shell can never shadow what a test passes.
func withEnvOverrides(base []string, pairs ...string) []string {
	drop := map[string]bool{}
	for i := 0; i+1 < len(pairs); i += 2 {
		drop[pairs[i]] = true
	}
	out := make([]string, 0, len(base)+len(pairs)/2)
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		if drop[key] {
			continue
		}
		out = append(out, kv)
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, pairs[i]+"="+pairs[i+1])
	}
	return out
}

// runShouldTagFloating runs the script exactly like the floating step does and
// returns stdout plus what was appended to $GITHUB_OUTPUT.
func runShouldTagFloating(t *testing.T, version string, prerelease bool, releases string) (string, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过 should-tag-floating.mjs 的行为测试")
	}
	outputFile := filepath.Join(t.TempDir(), "github-output")
	cmd := exec.Command(node, filepath.Join(repoRoot(t), ".github", "scripts", "should-tag-floating.mjs"))
	cmd.Dir = repoRoot(t)
	cmd.Env = withEnvOverrides(os.Environ(),
		"VERSION", version,
		"PRERELEASE", strconv.FormatBool(prerelease),
		"GITHUB_OUTPUT", outputFile,
	)
	cmd.Stdin = strings.NewReader(releases)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("should-tag-floating.mjs 运行失败: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	output, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("脚本没有写 GITHUB_OUTPUT: %v", err)
	}
	return stdout.String(), string(output)
}

// floatingResult reads the answer from stdout's last line and checks that
// $GITHUB_OUTPUT carries the same value.
func floatingResult(t *testing.T, stdout, output string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last != "floating=true" && last != "floating=false" {
		t.Fatalf("stdout 最后一行是 %q，应为 floating=true|false；全部输出：%s", last, stdout)
	}
	want := strings.TrimPrefix(last, "floating=")
	if strings.TrimSpace(output) != "floating="+want {
		t.Fatalf("GITHUB_OUTPUT 是 %q，与 stdout 的 floating=%s 不一致", output, want)
	}
	return want
}

// 场景一：0.2.4 已公开，之后才把 0.2.3 的草稿转公开。GitHub 的 releases/latest
// 这时指向 0.2.3，但 0.2.3 低于已公开的最高稳定版本 0.2.4——绝不能拿到浮动标签。
func TestShouldTagFloatingRejectsBackfilledOlderRelease(t *testing.T) {
	releases := `[{"tag_name":"v0.2.4","draft":false,"prerelease":false},{"tag_name":"v0.2.3","draft":false,"prerelease":false}]`
	stdout, output := runShouldTagFloating(t, "0.2.3", false, releases)
	if got := floatingResult(t, stdout, output); got != "false" {
		t.Fatalf("0.2.4 之后补发 0.2.3 得到 floating=%s，应为 false（%s）", got, stdout)
	}
	if !strings.Contains(stdout, "v0.2.4") {
		t.Fatalf("输出应说明最高稳定版本是 v0.2.4：%s", stdout)
	}
}

// 场景二：预发布不打浮动标签——无论是 GitHub Release 标了 prerelease，还是
// 版本号本身带 -rc.1 后缀（哪怕它比最高稳定版本新）。
func TestShouldTagFloatingRefusesPrereleases(t *testing.T) {
	releases := `[{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`

	t.Run("语义版本预发布", func(t *testing.T) {
		stdout, output := runShouldTagFloating(t, "0.3.0-rc.1", false, releases)
		if got := floatingResult(t, stdout, output); got != "false" {
			t.Fatalf("0.3.0-rc.1 得到 floating=%s，应为 false（%s）", got, stdout)
		}
	})
	t.Run("GitHub Release 标了 prerelease", func(t *testing.T) {
		stdout, output := runShouldTagFloating(t, "0.3.0", true, releases)
		if got := floatingResult(t, stdout, output); got != "false" {
			t.Fatalf("prerelease=true 的 0.3.0 得到 floating=%s，应为 false（%s）", got, stdout)
		}
	})
	t.Run("没有已公开稳定版本时的预发布", func(t *testing.T) {
		stdout, output := runShouldTagFloating(t, "0.1.0-rc.1", false, `[]`)
		if got := floatingResult(t, stdout, output); got != "false" {
			t.Fatalf("0.1.0-rc.1 得到 floating=%s，应为 false（%s）", got, stdout)
		}
	})
}

// 场景三：正常发布一个比现有最高稳定版本更新的版本（0.2.5 > 0.2.4）——允许打。
func TestShouldTagFloatingAllowsNewerStableRelease(t *testing.T) {
	releases := `[{"tag_name":"v0.2.4","draft":false,"prerelease":false},{"tag_name":"v0.2.3","draft":false,"prerelease":false}]`
	stdout, output := runShouldTagFloating(t, "0.2.5", false, releases)
	if got := floatingResult(t, stdout, output); got != "true" {
		t.Fatalf("0.2.5 得到 floating=%s，应为 true（%s）", got, stdout)
	}
}

// 边界：草稿、预发布标签、带后缀的标签、不是 semver 的标签都不参与比较；
// 比较按数值（0.10.0 > 0.9.0）；与最高版本相等允许（本次 Release 自己已在列表里）；
// gh api --paginate 的多种 JSON 形状都要能读。
func TestShouldTagFloatingEdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		version  string
		releases string
		want     string
	}{
		{"没有已公开的稳定 Release", "0.1.0", `[]`, "true"},
		{"与最高稳定版本相等（本次 Release 在列表里）", "0.2.4", `[{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
		{"草稿不算", "0.2.5", `[{"tag_name":"v9.9.9","draft":true,"prerelease":false},{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
		{"预发布 Release 不算", "0.2.5", `[{"tag_name":"v8.0.0","draft":false,"prerelease":true},{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
		{"带预发布后缀的标签不算", "0.2.5", `[{"tag_name":"v0.9.0-rc.1","draft":false,"prerelease":false},{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
		{"不是 semver 的标签不算", "0.2.5", `[{"tag_name":"release-2026","draft":false,"prerelease":false},{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
		{"按数值而不是字符串比较（0.9.0 < 0.10.0）", "0.9.0", `[{"tag_name":"v0.10.0","draft":false,"prerelease":false}]`, "false"},
		{"按数值而不是字符串比较（0.10.1 > 0.10.0）", "0.10.1", `[{"tag_name":"v0.10.0","draft":false,"prerelease":false}]`, "true"},
		{"分页首尾相接的数组（gh api --paginate）", "0.2.3", `[{"tag_name":"v0.2.4","draft":false,"prerelease":false}][{"tag_name":"v0.2.3","draft":false,"prerelease":false}]`, "false"},
		{"分页首尾相接的数组（较新版本）", "0.2.5", `[{"tag_name":"v0.2.4","draft":false,"prerelease":false}][{"tag_name":"v0.2.3","draft":false,"prerelease":false}]`, "true"},
		{"--slurp 的数组套数组", "0.2.3", `[[{"tag_name":"v0.2.4","draft":false,"prerelease":false}],[{"tag_name":"v0.2.3","draft":false,"prerelease":false}]]`, "false"},
		{"条目缺 tag_name 不崩", "0.2.5", `[{"name":"no tag"},{"tag_name":null},{"tag_name":"v0.2.4","draft":false,"prerelease":false}]`, "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, output := runShouldTagFloating(t, tc.version, false, tc.releases)
			if got := floatingResult(t, stdout, output); got != tc.want {
				t.Fatalf("floating=%s，应为 %s（%s）", got, tc.want, stdout)
			}
		})
	}
}
