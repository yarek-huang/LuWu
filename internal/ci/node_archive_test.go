// Static checks for the standalone node-agent archive in the release pipeline.
//
// #60 made luwu-node (cmd/luwu-node) the thing a managed node runs. Until now the
// operator had to have Go on the control machine to build it. The release now ships
// it: the two Linux targets (amd64 / arm64) each produce one extra archive,
// luwu-node-<version>-linux-<arch>.tar.gz, holding exactly the executable luwu-node
// and LICENSE, laid out flat.
//
// The workflows cannot be executed here, so what decides whether that promise holds
// is asserted against the files: the manifest names the archive, pack-server really
// compiles ./cmd/luwu-node with CGO_ENABLED=0, the collector expects it per platform,
// verify-release-files refuses anything but those two flat members, and the release
// notes and the installation docs tell the operator where the archive goes.
package ci

import (
	"strings"
	"testing"
)

// The archive name is one decision in one place, in the same goos/goarch shape as
// the service archive, and only the two Linux targets have one.
func TestManifestNamesTheNodeArchiveForLinuxOnly(t *testing.T) {
	manifest := readFile(t, ".github", "scripts", "release-manifest.mjs")
	mustContain(t, "release-manifest.mjs", manifest,
		"NODE_ARCHIVE_PREFIX = 'luwu-node-'",
		"NODE_BINARY_NAME = 'luwu-node'",
		"export function hasNodeArchive",
		"export function nodeArchiveName",
		"export function isNodeArchive",
		// 只有 Linux 有：goos 不是 linux 的直接拒绝，平台清单里也只在 Linux 上追加。
		"return target.goos === 'linux';",
		"if (hasNodeArchive(target)) {",
		"names.push(nodeArchiveName(target, version));",
	)
	// 名字的形状：前缀 + 版本 + goos + goarch + .tar.gz，与服务包同一个三元组叫法。
	mustContain(t, "release-manifest.mjs", manifest,
		"`${NODE_ARCHIVE_PREFIX}${version}-${target.goos}-${target.goarch}.tar.gz`",
	)
	// 节点工具只发 tar.gz，不会冒出一件 zip 来混淆 isNodeArchive 的判断。
	mustNotContain(t, "release-manifest.mjs", manifest, "luwu-node-${version}-${target.os}")

	// 平台产物清单里出现 luwu-node- 的只有两个 Linux 平台（x64 对应 amd64、arm64 对应 arm64）。
	expectedMatrixLinux := 0
	for _, want := range expectedMatrix {
		if want.goos == "linux" {
			expectedMatrixLinux++
		}
	}
	if expectedMatrixLinux != 2 {
		t.Fatalf("矩阵里应有 2 个 Linux 目标，实际 %d 个", expectedMatrixLinux)
	}
}

// pack-server.mjs builds the node agent for real: the same cross compile as the
// service, minus -tags webui (the agent has no page), plus -trimpath.
func TestPackServerBuildsTheRealNodeAgentForLinux(t *testing.T) {
	pack := readFile(t, ".github", "scripts", "pack-server.mjs")
	mustContain(t, "pack-server.mjs", pack,
		"export function nodeGoBuildArgs",
		"'./cmd/luwu-node'",
		"'-trimpath'",
		"NODE_BINARY_NAME",
		"hasNodeArchive",
		"packNodeArchive",
		"nodeArchiveName",
	)
	// 服务包那边照旧带 -tags webui；节点工具不带。
	mustContain(t, "pack-server.mjs", pack, "'-tags', 'webui'")
	if strings.Contains(nodeGoBuildArgsOf(t, pack), "'webui'") {
		t.Errorf("节点工具不该带 -tags webui：它没有任何页面资源")
	}
	// 交叉编译的环境仍是 CGO_ENABLED=0 + GOOS/GOARCH：纯 Go 静态二进制，节点上不用装 libc 依赖。
	mustContain(t, "pack-server.mjs", pack,
		"CGO_ENABLED: '0'",
		"GOOS: target.goos",
		"GOARCH: target.goarch",
	)
	// 节点工具只在 Linux 上打：这一句是那道门，删掉就等于给 macOS / Windows 也发一件。
	mustContain(t, "pack-server.mjs", pack, "if (hasNodeArchive(target)) {")

	// 工作流里每个平台跑的仍是同一个脚本：节点工具不是单独一步另起一套。
	build := jobSection(workflow(t, "build"), "build")
	mustContain(t, "build.yml 的 build 作业", build, "node .github/scripts/pack-server.mjs")
}

// nodeGoBuildArgsOf returns the body of nodeGoBuildArgs so the "no webui tag" claim
// can be checked on the node build alone, not on the whole script.
func nodeGoBuildArgsOf(t *testing.T, pack string) string {
	t.Helper()
	start := strings.Index(pack, "export function nodeGoBuildArgs")
	if start < 0 {
		t.Fatalf("pack-server.mjs 里没有 nodeGoBuildArgs")
	}
	rest := pack[start:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		t.Fatalf("nodeGoBuildArgs 没有结束")
	}
	return rest[:end]
}

// The node archive is one more file per Linux platform artifact: the collector's
// expectations come from the same manifest list, so a missing or misplaced one fails.
func TestCollectorExpectsTheNodeArchivePerLinuxPlatform(t *testing.T) {
	collect := readFile(t, ".github", "scripts", "collect-release-files.mjs")
	mustContain(t, "collect-release-files.mjs", collect,
		"platformFileNames",
		"RELEASE_TARGETS",
		// 平台产物撞名仍是硬失败（节点工具归档不是说明包，不能被去重掉）。
		"产物名撞车",
		"拒绝去重",
	)
	build := jobSection(workflow(t, "build"), "aggregate")
	mustContain(t, "build.yml 的 aggregate 作业", build,
		"node .github/scripts/collect-release-files.mjs",
		"node .github/scripts/verify-release-files.mjs",
	)
}

// verify-release-files.mjs is the gate: exactly the two flat members, the binary
// executable, and no member that could write outside the extraction directory.
func TestVerifierPinsTheNodeArchiveMembersAndPaths(t *testing.T) {
	verify := readFile(t, ".github", "scripts", "verify-release-files.mjs")
	mustContain(t, "verify-release-files.mjs", verify,
		"isNodeArchive",
		"export function assertNodeArchiveMembers",
		"export function assertFlatMemberNames",
		"NODE_BINARY_NAME",
		// 平铺两件：多一件、少一件、子目录都失败。
		"的成员不对：应有",
		// 可执行位与空文件。
		"没有可执行位",
		"是空文件",
		// 成员名本身要核：绝对路径、.. 往上跳、子目录、重名。
		"绝对路径",
		"路径穿越",
		"子目录成员",
		"同名成员",
	)
	// 服务包那条老规则一条都没被放宽：luwu 在、LICENSE 在、luwu 带可执行位。
	mustContain(t, "verify-release-files.mjs", verify,
		"里没有 luwu：",
		"里没有 LICENSE：",
		"里的 luwu 没有可执行位",
		// 精确齐套仍然按清单逐件比：少一件、多一件、名字不符都失败。
		"产物不齐套：缺少",
	)
	// 汇总的 SHA256SUMS 覆盖清单里的每一件（节点工具归档也在内），写完再自核一遍。
	mustContain(t, "verify-release-files.mjs", verify,
		"checksumLines(dir, expected)",
		"摘要与 ${CHECKSUM_FILE} 里写的不一致",
	)
	release := jobSection(workflow(t, "release"), "release")
	mustContain(t, "release.yml 的 release 作业", release, "sha256sum -c --strict SHA256SUMS")
	// 发布作业把汇总目录与镜像包一起挂上：新增的节点工具归档就在汇总目录里，不需要额外一步。
	mustContain(t, "release.yml 的 release 作业", release, "release/* docker/*")
}

// The draft release notes and the installation docs have to say what the new file
// is and where it goes; the managed-nodes doc is the one an operator follows.
func TestNodeArchiveIsDocumented(t *testing.T) {
	release := workflow(t, "release")
	mustContain(t, "release.yml 的发布说明", release,
		"luwu-node-<版本>-linux-amd64.tar.gz",
		"luwu-node-<版本>-linux-arm64.tar.gz",
		"cmd/luwu-node",
		"CGO_ENABLED=0",
		"packages/linux-<架构>/",
		".sha256",
	)

	nodes := readFile(t, "docs", "installation", "managed-nodes.md")
	mustContain(t, "docs/installation/managed-nodes.md", nodes,
		"luwu-node-<版本>-linux-amd64.tar.gz",
		"luwu-node-<版本>-linux-arm64.tar.gz",
		"tar -tzf",
		"SHA256SUMS",
		// 自己装 Go 编译仍然写着，作为没有版本归档时的备选。
		"go build -trimpath -o \"$pkg/luwu-node\" ./cmd/luwu-node",
		// 解包前先看成员，出现子目录 / 绝对路径 / .. 就不要解。
		"成员只有这两件",
		"绝对路径或",
	)

	install := readFile(t, "docs", "installation", "README.md")
	mustContain(t, "docs/installation/README.md", install,
		"luwu-node-0.2.2-linux-amd64.tar.gz",
		"luwu-node-0.2.2-linux-arm64.tar.gz",
		"managed-nodes.md",
	)

	ci := readFile(t, "docs", "ci.md")
	mustContain(t, "docs/ci.md", ci,
		"luwu-node-<版本>-linux-<amd64|arm64>.tar.gz",
		"17 件平台产物",
		"18 件产物",
		"19 件",
		"节点工具归档的成员必须",
		"路径穿越",
		"pack-server.mjs",
	)
}
