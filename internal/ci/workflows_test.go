// Static checks for this repository's GitHub Actions workflows.
//
// The workflows cannot be executed locally, so the properties that actually
// decide whether a release is safe are asserted here against the files
// themselves: which events trigger which workflow (no double builds), who is
// allowed to write (only the job that creates the draft release), that nothing
// signs, notarises, publishes or pushes, that no event input is interpolated
// into a shell, and that the build matrix matches the artifact manifest.
package ci

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The only runners the release is allowed to use: public GitHub-hosted images
// pinned by version. No larger runners, no -latest aliases, no preview images.
//
// ubuntu-24.04-arm 是 GitHub 公开的标准 arm64 运行器：镜像的 linux/arm64 那一份在它上面
// **原生**构建，不做跨架构模拟。
var allowedRunners = map[string]bool{
	"ubuntu-24.04":     true,
	"ubuntu-24.04-arm": true,
	"windows-2025":     true,
	"macos-26-intel":   true,
	"matrix.runner":    true, // expanded from the matrix below
}

// 全部工作流。每一条「不签名、不发布、不推、不插值、只用官方 action、只用标准运行器」的
// 断言都覆盖这个清单——新增工作流必须一起进这些检查，不能因为「是新文件」就漏掉。
var allWorkflows = []string{"ci", "build", "release", "publish-image"}

// The release matrix, written out in full. If the workflow or the artifact
// manifest drifts away from this list, one of the assertions below fails.
var expectedMatrix = []struct{ runner, os, arch, goos, goarch string }{
	{"macos-26-intel", "mac", "arm64", "darwin", "arm64"},
	{"macos-26-intel", "mac", "x64", "darwin", "amd64"},
	{"windows-2025", "win", "x64", "windows", "amd64"},
	{"ubuntu-24.04", "linux", "x64", "linux", "amd64"},
	{"ubuntu-24.04", "linux", "arm64", "linux", "arm64"},
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return root
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{repoRoot(t)}, parts...)...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func workflow(t *testing.T, name string) string {
	t.Helper()
	return readFile(t, ".github", "workflows", name+".yml")
}

// topLevelSection returns a top-level block of a workflow file, e.g. everything
// under `on:` or `permissions:`. Column-zero comments end the block, so prose
// can never be mistaken for configuration.
func topLevelSection(content, key string) string {
	var out []string
	inside := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, key+":") {
			inside = true
			out = append(out, line)
			continue
		}
		if inside && line != "" && !strings.HasPrefix(line, " ") {
			break
		}
		if inside {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// jobSection returns one job's block: from `  <id>:` until the next job starts.
func jobSection(content, id string) string {
	var out []string
	inside := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "  "+id+":") {
			inside = true
			out = append(out, line)
			continue
		}
		if !inside {
			continue
		}
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			break
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func leadingSpaces(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// runSteps returns the shell bodies a workflow actually asks for, so the
// "never interpolate an event input into a shell" rule can be checked where it
// matters rather than over the whole file.
func runSteps(content string) []string {
	lines := strings.Split(content, "\n")
	var steps []string
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "run:") {
			continue
		}
		inline := strings.TrimSpace(strings.TrimPrefix(trimmed, "run:"))
		if inline != "" && !strings.HasPrefix(inline, "|") && !strings.HasPrefix(inline, ">") {
			steps = append(steps, inline)
			continue
		}
		indent := leadingSpaces(line)
		var body []string
		for _, next := range lines[index+1:] {
			if strings.TrimSpace(next) == "" {
				body = append(body, "")
				continue
			}
			if leadingSpaces(next) <= indent {
				break
			}
			body = append(body, next)
		}
		steps = append(steps, strings.Join(body, "\n"))
	}
	return steps
}

// matrixTargets reads the `include:` list of a job's matrix as runner/os/arch
// triples, in the order they are written.
func matrixTargets(job string) []string {
	var triples []string
	var runner, osName, arch string
	flush := func() {
		if runner != "" || osName != "" || arch != "" {
			triples = append(triples, runner+"/"+osName+"/"+arch)
		}
		runner, osName, arch = "", "", ""
	}
	inInclude := false
	for _, line := range strings.Split(job, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "include:":
			inInclude = true
		case !inInclude:
		case strings.HasPrefix(trimmed, "- runner:"):
			flush()
			runner = value(trimmed, "runner")
		case strings.HasPrefix(trimmed, "os:"):
			osName = value(trimmed, "os")
		case strings.HasPrefix(trimmed, "arch:"):
			arch = value(trimmed, "arch")
		}
	}
	flush()
	return triples
}

func value(line, key string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(line), "- ")
	return strings.TrimSpace(strings.TrimPrefix(trimmed, key+":"))
}

func mustContain(t *testing.T, where, content string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(content, needle) {
			t.Errorf("%s 缺少 %q", where, needle)
		}
	}
}

func mustNotContain(t *testing.T, where, content string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if strings.Contains(content, needle) {
			t.Errorf("%s 不应出现 %q", where, needle)
		}
	}
}

// assertNoWriteAccess fails when a block grants any write scope. Narrower than a
// plain "write" substring, which also matches words like rewrite.
func assertNoWriteAccess(t *testing.T, where, section string) {
	t.Helper()
	mustNotContain(t, where, section, ": write", "write-all", "write:")
}

// CI runs on development branches and pull requests, and can be called by the
// build and release workflows. It deliberately does not listen to build/**
// branches or v* tags: those entry points call it themselves, and listening
// twice would run the same commit twice.
func TestCIWorkflowTriggersAndGrantsNothing(t *testing.T) {
	content := workflow(t, "ci")
	on := topLevelSection(content, "on")
	mustContain(t, "ci.yml 的 on", on, "push:", "pull_request:", "workflow_call:", "main", "'dev/**'", "'integration/**'")
	mustNotContain(t, "ci.yml 的 on", on, "tags:", "build/**")

	permissions := topLevelSection(content, "permissions")
	mustContain(t, "ci.yml 的 permissions", permissions, "contents: read")
	assertNoWriteAccess(t, "ci.yml 的 permissions", permissions)

	// 测试：前端测试与构建、桌面端 mock 测试、go vet 与竞态测试，缺一不可。
	mustContain(t, "ci.yml", content,
		"npm --prefix web test",
		"npm --prefix web run build",
		"npm --prefix desktop test",
		"go vet ./...",
		"go test -race ./...",
		"NODE_VERSION: '22'",
		"GO_VERSION: 1.26.x",
	)
	// 依赖安装一律不跑后置脚本：CI 不需要 Electron 二进制，也不该在这里执行依赖的脚本。
	for _, step := range runSteps(content) {
		if strings.Contains(step, "npm") && strings.Contains(step, " ci ") {
			if !strings.Contains(step, "--ignore-scripts") {
				t.Errorf("npm ci 必须带 --ignore-scripts：%q", step)
			}
		}
	}
	// 锁文件的镜像源必须在安装之前换成 npmjs，否则美区运行器取不到依赖。
	rewrite := strings.Index(content, "rewrite-lockfile-registry.mjs")
	install := strings.Index(content, " ci ")
	if rewrite < 0 || install < 0 || rewrite > install {
		t.Errorf("替换镜像源的步骤必须排在 npm ci 之前")
	}
}

// Build: callable, manually runnable, and directly runnable from a build/**
// branch so packaging can be verified before the default branch has it.
func TestBuildWorkflowTriggersAndPermissions(t *testing.T) {
	content := workflow(t, "build")
	on := topLevelSection(content, "on")
	mustContain(t, "build.yml 的 on", on, "workflow_call:", "workflow_dispatch:", "push:", "'build/**'")
	mustNotContain(t, "build.yml 的 on", on, "tags:", "main", "'dev/**'")

	permissions := topLevelSection(content, "permissions")
	mustContain(t, "build.yml 的 permissions", permissions, "contents: read")
	assertNoWriteAccess(t, "build.yml 的 permissions", permissions)
	for _, job := range []string{"prepare", "ci", "build", "aggregate"} {
		assertNoWriteAccess(t, "build.yml 的 "+job+" 作业", jobSection(content, job))
	}

	// 先 CI 再打包：build 与 aggregate 都排在 ci 之后。
	mustContain(t, "build.yml 的 ci 作业", jobSection(content, "ci"), "uses: ./.github/workflows/ci.yml")
	mustContain(t, "build.yml 的 build 作业", jobSection(content, "build"), "needs:", "ci", "prepare")
	mustContain(t, "build.yml 的 aggregate 作业", jobSection(content, "aggregate"), "needs:", "build", "prepare")

	// 汇总必须在构建之后，且校验脚本按精确清单比对。
	aggregate := jobSection(content, "aggregate")
	mustContain(t, "build.yml 的 aggregate 作业", aggregate,
		"verify-release-files.mjs",
		"pattern: luwu-*",
		"collect-release-files.mjs",
		"path: build/platforms",
	)
	// 平台 artifact 必须分开下载再并入：merge-multiple 会让五份同名说明包互相覆盖，
	// 谁最后解出来就留谁，内容对不对没人核对。
	mustNotContain(t, "build.yml 的 aggregate 作业", aggregate, "merge-multiple: true")

	// 每个上传都要求存在预期文件，并短期保存。
	// 4 处：每个平台一份、汇总一份、每个架构的镜像归档一份、合并后的镜像产物包一份。
	if got := strings.Count(content, "retention-days: 7"); got != 4 {
		t.Errorf("build.yml 里有 %d 处 retention-days: 7，应为 4 处（平台 / 汇总 / 镜像归档 / 镜像产物包）", got)
	}
	if got := strings.Count(content, "if-no-files-found: error"); got != 4 {
		t.Errorf("build.yml 里有 %d 处 if-no-files-found: error，应为 4 处", got)
	}

	// 每个平台都自己构建内嵌前端的服务与桌面包：-tags webui 与 electron-builder 的调用都在。
	build := jobSection(content, "build")
	mustContain(t, "build.yml 的 build 作业", build,
		"node .github/scripts/pack-server.mjs",
		"node desktop/scripts/pack-release.mjs",
		"npm --prefix web run build",
		"TARGET_OS: ${{ matrix.os }}",
		"TARGET_ARCH: ${{ matrix.arch }}",
	)
	mustContain(t, "pack-server.mjs", readFile(t, ".github", "scripts", "pack-server.mjs"), "'-tags', 'webui'")
}

// 每个平台的 artifact 都带一份同版本的离线说明；说明与平台无关，汇总里只留一份。
func TestEveryPlatformArtifactCarriesTheSameVersionGuide(t *testing.T) {
	content := workflow(t, "build")
	build := jobSection(content, "build")

	// 打包步骤在 build 作业里，且排在桌面包之后、上传之前——本平台 artifact 因此自带说明。
	mustContain(t, "build.yml 的 build 作业", build, "node .github/scripts/pack-guide.mjs")
	packGuide := strings.Index(build, "pack-guide.mjs")
	packDesktop := strings.Index(build, "pack-release.mjs")
	upload := strings.Index(build, "upload-artifact")
	if packGuide < 0 || packDesktop < 0 || upload < 0 || packGuide < packDesktop || packGuide > upload {
		t.Errorf("pack-guide.mjs 必须排在 pack-release.mjs 之后、upload-artifact 之前")
	}
	// 上传的 artifact 名字与清单里的 platformArtifactName 是同一个叫法。
	mustContain(t, "build.yml 的 build 作业", build, "name: luwu-${{ matrix.os }}-${{ matrix.arch }}")

	// 汇总先按平台下载并去重，再跑精确齐套校验：顺序反过来就查不到同名包的去重。
	aggregate := jobSection(content, "aggregate")
	collectStep := strings.Index(aggregate, "collect-release-files.mjs")
	verifyStep := strings.Index(aggregate, "verify-release-files.mjs")
	if collectStep < 0 || verifyStep < 0 || collectStep > verifyStep {
		t.Errorf("汇总必须先并入（collect-release-files.mjs）再校验（verify-release-files.mjs）")
	}

	// 说明包的名字在清单里一处定义：只有版本号，不带平台与架构。
	manifest := readFile(t, ".github", "scripts", "release-manifest.mjs")
	mustContain(t, "release-manifest.mjs", manifest,
		"GUIDE_PREFIX = 'luwu-guide-'",
		"export function guideArchiveName",
		"export function isGuideArchive",
		"export function platformArtifactName",
	)

	// 收哪三个目录、入口是谁写死在脚本里；只用 Node 内置 zlib，不调任何外部打包命令，
	// 五种平台（含 Windows 运行器）因此走同一份代码。
	pack := readFile(t, ".github", "scripts", "pack-guide.mjs")
	mustContain(t, "pack-guide.mjs", pack,
		"'docs/installation', 'docs/usage', 'docs/operations'",
		"GUIDE_ENTRY = 'docs/installation/README.md'",
		"zlib.deflateRawSync",
		"ustar",
	)
	mustNotContain(t, "pack-guide.mjs", pack, "child_process", "powershell", "spawnSync")
	// 汇总去重按内容比对，同名包内容不一致必须失败，不悄悄留一份。
	mustContain(t, "collect-release-files.mjs", readFile(t, ".github", "scripts", "collect-release-files.mjs"),
		"sameGuideContent",
		"isGuideArchive",
		"拒绝去重",
		"产物名撞车",
	)
}

// The matrix in the workflow and the artifact manifest in the scripts are two
// views of the same decision. Both are checked against the list above.
func TestReleaseMatrixMatchesTheArtifactManifest(t *testing.T) {
	content := workflow(t, "build")
	got := matrixTargets(jobSection(content, "build"))
	if len(got) != len(expectedMatrix) {
		t.Fatalf("build.yml 的矩阵有 %d 个组合，应为 %d 个：%v", len(got), len(expectedMatrix), got)
	}
	manifest := readFile(t, ".github", "scripts", "release-manifest.mjs")
	for index, want := range expectedMatrix {
		triple := want.runner + "/" + want.os + "/" + want.arch
		if got[index] != triple {
			t.Errorf("矩阵第 %d 个组合是 %s，应为 %s", index+1, got[index], triple)
		}
		row := "{ runner: '" + want.runner + "', os: '" + want.os + "', arch: '" + want.arch +
			"', goos: '" + want.goos + "', goarch: '" + want.goarch + "'"
		if !strings.Contains(manifest, row) {
			t.Errorf("release-manifest.mjs 里缺少组合 %s", triple)
		}
	}
}

// Release: only version tags, only a draft, only one job with write access, and
// only after a successful build.
func TestReleaseWorkflowOnlyCreatesADraft(t *testing.T) {
	content := workflow(t, "release")
	on := topLevelSection(content, "on")
	mustContain(t, "release.yml 的 on", on, "tags:", "'v*'")
	mustNotContain(t, "release.yml 的 on", on, "branches:", "pull_request")

	permissions := topLevelSection(content, "permissions")
	mustContain(t, "release.yml 的权限", permissions, "contents: read")
	assertNoWriteAccess(t, "release.yml 的权限", permissions)

	// 全流程只有 release 作业能写，且它只创建草稿。
	for _, job := range []string{"verify", "build"} {
		assertNoWriteAccess(t, "release.yml 的 "+job+" 作业", jobSection(content, job))
	}
	release := jobSection(content, "release")
	mustContain(t, "release.yml 的 release 作业", release,
		"contents: write",
		"--draft",
		"--verify-tag",
		"needs:",
		"sha256sum -c --strict SHA256SUMS",
	)
	mustContain(t, "release.yml 的 release 作业", release, "verify", "build")

	// 构建由可复用工作流完成，且 release 作业排在它后面。
	mustContain(t, "release.yml 的 build 作业", jobSection(content, "build"), "uses: ./.github/workflows/build.yml", "needs: verify")

	// 已有同名 Release 时直接失败：不覆盖、不删除重来、不改公开状态。
	mustContain(t, "release.yml 的 release 作业", release, "gh release view", "exit 1")
	mustNotContain(t, "release.yml", content,
		"--clobber",
		"gh release delete",
		"gh release edit",
		"--latest",
		"git push",
		"npm publish",
	)
}

// Nothing in this repository signs, notarises or publishes. The packaging
// script only ever runs electron-builder with --publish never, and it clears
// every signing-related variable before doing so.
func TestNothingSignsOrPublishes(t *testing.T) {
	pack := readFile(t, "desktop", "scripts", "pack-release.mjs")
	mustContain(t, "pack-release.mjs", pack,
		"'--publish'",
		"'never'",
		"CSC_IDENTITY_AUTO_DISCOVERY: 'false'",
		"CSC_LINK: ''",
		"APPLE_ID: ''",
		"GH_TOKEN: ''",
	)
	mustNotContain(t, "pack-release.mjs", pack, "--publish never 以外的取值", "'always'", "'onTag'", "'onTagOrDraft'")
	mustNotContain(t, "pack-release.mjs", pack, "electron .")

	for _, name := range allWorkflows {
		content := workflow(t, name)
		mustNotContain(t, name+".yml", content,
			"secrets.",
			"pull_request_target",
			"npm publish",
			"git push",
			"electron-builder --publish always",
		)
	}
}

// Event inputs (a tag name, a branch name, a dispatch input) are attacker
// influenced by definition. They reach the shell as environment variables only,
// never as interpolated code.
func TestNoEventInputIsInterpolatedIntoAShell(t *testing.T) {
	for _, name := range allWorkflows {
		for index, step := range runSteps(workflow(t, name)) {
			if strings.Contains(step, "${{") {
				t.Errorf("%s.yml 第 %d 个 run 步骤里出现了表达式插值：%q", name, index+1, step)
			}
		}
	}
	// 反过来也要证明：标签确实是经环境变量传进脚本的，而不是直接写进命令行。
	release := workflow(t, "release")
	mustContain(t, "release.yml", release, "TAG: ${{ github.ref_name }}", "TAG: ${{ github.ref_name }}")
	if got := strings.Count(release, "TAG: ${{ github.ref_name }}"); got < 2 {
		t.Errorf("release.yml 里有 %d 处把 github.ref_name 交给环境变量，应为 2 处", got)
	}
	build := workflow(t, "build")
	if got := strings.Count(build, "VERSION: ${{ needs.prepare.outputs.version }}"); got < 3 {
		t.Errorf("build.yml 里有 %d 处把版本号交给环境变量，应至少 3 处", got)
	}
}

// Only first-party actions, pinned to an exact version; plus this repository's
// own reusable workflows. No third-party action may enter the pipeline.
//
// The pin is exact (vX.Y.Z), not a floating major: the old major line of
// actions/checkout handed `github.sha` to `git fetch` verbatim, which a
// SHA-256 object-format repository rejects with "couldn't find remote ref" —
// every job failed on its first step. A major tag is not a stable contract, so
// each action names the exact version that is known to work.
func TestOnlyFirstPartyActionsPinnedToAnExactVersion(t *testing.T) {
	exactVersion := regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	for _, name := range allWorkflows {
		for _, line := range strings.Split(workflow(t, name), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "uses:") {
				continue
			}
			ref := strings.TrimSpace(strings.TrimPrefix(trimmed, "uses:"))
			if strings.HasPrefix(ref, "./.github/workflows/") {
				if !strings.HasSuffix(ref, ".yml") {
					t.Errorf("%s.yml 的本地工作流引用写法可疑：%s", name, ref)
				}
				continue
			}
			action, version, found := strings.Cut(ref, "@")
			if !found || !strings.HasPrefix(action, "actions/") {
				t.Errorf("%s.yml 使用了非官方 action：%s", name, ref)
				continue
			}
			if !exactVersion.MatchString(version) {
				t.Errorf("%s.yml 的 %s 没有钉到精确版本（应为 vMAJOR.MINOR.PATCH）：%s", name, action, ref)
			}
		}
	}
}

// Only the public standard runners appear anywhere in the pipeline.
func TestOnlyStandardPublicRunners(t *testing.T) {
	for _, name := range allWorkflows {
		for _, line := range strings.Split(workflow(t, name), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "runs-on:") {
				continue
			}
			value := strings.TrimSpace(strings.TrimPrefix(trimmed, "runs-on:"))
			value = strings.TrimPrefix(value, "${{ ")
			value = strings.TrimSuffix(value, " }}")
			if !allowedRunners[value] {
				t.Errorf("%s.yml 使用了非约定运行器：%s", name, value)
			}
		}
	}
}

// The Chinese documentation for the pipeline exists and says the things a
// reader needs: triggers, runners, artifact names, unsigned status, retention.
func TestDocumentationIsWrittenAndCurrent(t *testing.T) {
	doc := readFile(t, "docs", "ci.md")
	mustContain(t, "docs/ci.md", doc,
		"ci.yml", "build.yml", "release.yml",
		"ubuntu-24.04", "windows-2025", "macos-26-intel",
		"-tags webui", "--publish never",
		"SHA256SUMS", "草稿", "npmjs", "actionlint",
		// 同版本离线说明包：名字、三个目录、入口、去重都得写清楚。
		"luwu-guide-", "docs/installation", "docs/usage", "docs/operations",
		"docs/installation/README.md", "pack-guide.mjs", "collect-release-files.mjs", "安全去重",
	)
	record := readFile(t, "docs", "acceptance", "31.md")
	mustContain(t, "docs/acceptance/31.md", record, "#31", "L1")
	guideRecord := readFile(t, "docs", "acceptance", "33.md")
	mustContain(t, "docs/acceptance/33.md", guideRecord,
		"#33", "L1", "luwu-guide-", "docs/installation/README.md",
	)
}
