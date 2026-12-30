// Static checks for the Docker image pipeline (#42).
//
// The image archive and the GHCR push cannot be executed locally, so the
// properties that decide whether a release stays safe are asserted against the
// files themselves: the image is built from the *verified* bundle on native
// runners, the build context is exactly four flat files, the image is only ever
// inspected and saved (never run), the draft release cannot push anything, and
// the only job in the whole repository that may write packages is the one that
// pushes a published, non-prerelease version.
package ci

import (
	"regexp"
	"strings"
	"testing"
)

// dockerScripts 是镜像这条链路上的全部脚本：准备上下文、构建并导出、合并产物包、
// 正式发布后核对资产、合成多架构清单并推送。
var dockerScripts = []string{
	"docker-manifest.mjs",
	"docker-image.mjs",
	"prepare-docker-context.mjs",
	"build-docker-image.mjs",
	"pack-docker-bundle.mjs",
	"verify-docker-assets.mjs",
	"push-ghcr.mjs",
}

// 任何地方都不许真的把镜像跑起来：不 docker run、不 exec、不 compose up、
// 也不许拿 --entrypoint 把入口换掉再执行。
func assertNothingRunsTheImage(t *testing.T, where, content string) {
	t.Helper()
	mustNotContain(t, where, content,
		"docker run",
		"docker exec",
		"docker start",
		"docker compose up",
		"compose up -d",
		"--entrypoint",
		"'run'",
		"\"run\"",
	)
}

// 镜像的两个架构各用**原生**的公开标准运行器，上下文就是同一次构建里那个已校验的
// bundle：镜像里的 luwu 不另编一次。
func TestDockerImageComesFromTheVerifiedBundleOnNativeRunners(t *testing.T) {
	content := workflow(t, "build")
	docker := jobSection(content, "docker")

	// 汇总校验通过之后才动手，且用的就是那个 bundle 的名字。
	mustContain(t, "build.yml 的 docker 作业", docker,
		"needs:",
		"aggregate",
		"prepare",
		"name: ${{ needs.aggregate.outputs.bundle }}",
		"path: build/release",
	)
	// 两个架构各跑在自己的原生运行器上：amd64 在 ubuntu-24.04、arm64 在 ubuntu-24.04-arm。
	// 两个都必须是公开的标准运行器：白名单里没有的（-latest、大包、预览镜像）直接失败。
	if got := matrixTargets(docker); len(got) != 2 || got[0] != "ubuntu-24.04//amd64" || got[1] != "ubuntu-24.04-arm//arm64" {
		t.Errorf("build.yml 的 docker 矩阵是 %v，应为 [ubuntu-24.04//amd64 ubuntu-24.04-arm//arm64]（原生运行器，不交叉模拟）", got)
	} else {
		for _, triple := range got {
			runner, _, _ := strings.Cut(triple, "/")
			if !allowedRunners[runner] {
				t.Errorf("docker 矩阵里的运行器 %s 不在标准公开运行器白名单里", runner)
			}
		}
	}
	mustContain(t, "build.yml 的 docker 作业", docker,
		"runs-on: ${{ matrix.runner }}",
		"node .github/scripts/prepare-docker-context.mjs",
		"node .github/scripts/build-docker-image.mjs",
		// OCI revision 就是这次构建的提交（本仓库是 SHA-256 对象格式，提交号是 64 位）。
		"REVISION: ${{ github.sha }}",
		// 只上传那一份归档，构建上下文（含二进制）不进 artifact。
		"name: docker-luwu-${{ needs.prepare.outputs.version }}-${{ matrix.arch }}",
		"path: build/docker/luwu-${{ needs.prepare.outputs.version }}-docker-${{ matrix.arch }}.tar.gz",
	)
	assertNothingRunsTheImage(t, "build.yml", content)

	// 归档名与标签的规则写在清单里：luwu:<版本>-amd64 / -arm64 与
	// luwu-<版本>-docker-<架构>.tar.gz。
	manifest := readFile(t, ".github", "scripts", "docker-manifest.mjs")
	mustContain(t, "docker-manifest.mjs", manifest,
		"export const LOCAL_IMAGE_REPOSITORY = 'luwu'",
		"`${LOCAL_IMAGE_REPOSITORY}:${version}-${arch}`",
		"`luwu-${version}-docker-${arch}.tar.gz`",
		"runner: 'ubuntu-24.04', target: 'x64'",
		"runner: 'ubuntu-24.04-arm', target: 'arm64'",
		// 镜像里的 luwu 来自这一次构建的 Linux 服务包，不另编一次二进制。
		"serverArchiveName(findTarget('linux', target.target), version)",
	)
}

// 最小构建上下文：四件平铺，luwu 与 LICENSE 从已校验的服务包里解出来，#41 的
// Dockerfile 与 entrypoint.sh 复制进来；没有仓库里的其他任何东西。
func TestDockerContextIsFourFlatFilesFromTheServerArchive(t *testing.T) {
	manifest := readFile(t, ".github", "scripts", "docker-manifest.mjs")
	mustContain(t, "docker-manifest.mjs", manifest,
		"export const DOCKERFILE_SOURCE = 'deploy/docker/Dockerfile'",
		"export const ENTRYPOINT_SOURCE = 'deploy/docker/entrypoint.sh'",
		"export const CONTEXT_FILES = ['Dockerfile', 'LICENSE', 'entrypoint.sh', 'luwu']",
	)

	prepare := readFile(t, ".github", "scripts", "prepare-docker-context.mjs")
	mustContain(t, "prepare-docker-context.mjs", prepare,
		"sourceServerArchiveName(version, arch)",
		"const SERVER_MEMBERS = ['LICENSE', 'luwu']",
		// 只解这两件，不 tar -x 整个包：包里藏 ../ 路径也带不进来。
		"['-xzf', archive, '-C', dir, ...SERVER_MEMBERS]",
		"chmodSync(path.join(dir, 'luwu'), 0o755)",
		// #41 的约定：Dockerfile 里必须有 RUN apk，上下文就是四件平铺。
		"RUN\\s+apk",
		"deploy/docker/Dockerfile",
		"deploy/docker/entrypoint.sh",
		// 四件之外多一件少一件、或者混进子目录，都直接失败。
		"构建上下文必须正好是四件平铺",
	)
	// 上下文里没有仓库里的其他任何东西：不整仓复制、不拷 node_modules。
	mustNotContain(t, "prepare-docker-context.mjs", prepare, "cpSync", "cp -r", "node_modules/")
}

// 镜像只做 build / inspect / save：非 root 10001、健康检查、架构、OCI 标注全部从
// docker image inspect 上核对，绝不运行镜像。
func TestDockerImageIsOnlyEverInspectedAndSaved(t *testing.T) {
	image := readFile(t, ".github", "scripts", "docker-image.mjs")
	mustContain(t, "docker-image.mjs", image,
		"docker(['image', 'inspect', ref])",
		"docker(['load', '--input', file])",
		"docker(['save', '--output', target, ref])",
		"assertImageMetadata",
		"Healthcheck?.Test",
		"应为非 root 的",
	)
	mustContain(t, "docker-image.mjs", image,
		"OCI_LABEL_SOURCE",
		"OCI_LABEL_REVISION",
		"OCI_LABEL_VERSION",
		"OCI_SOURCE_URL",
		"entrypoint.sh",
	)
	assertNothingRunsTheImage(t, "docker-image.mjs", image)

	build := readFile(t, ".github", "scripts", "build-docker-image.mjs")
	mustContain(t, "build-docker-image.mjs", build,
		// OCI 标注写在命令行上，不依赖 #41 Dockerfile 的 ARG。
		"'--label'",
		"`${OCI_LABEL_SOURCE}=${OCI_SOURCE_URL}`",
		"`${OCI_LABEL_REVISION}=${revision}`",
		"`${OCI_LABEL_VERSION}=${version}`",
		// 真实版本同时按 #41 的约定用 --build-arg 传进 Dockerfile，不靠里面的默认值。
		"'--build-arg'",
		"`${DOCKERFILE_VERSION_ARG}=${version}`",
		// 非 root 10001 与健康检查由 inspect 核对。
		"assertImageMetadata(config, { version, revision, arch",
		"zlib.gzipSync",
		"assertSavedImageArchive",
		// 提交号认完整的对象 ID：本仓库是 SHA-256 对象格式（64 位），也兼容 SHA-1（40 位）。
		"/^([0-9a-f]{40}|[0-9a-f]{64})$/",
	)
	assertNothingRunsTheImage(t, "build-docker-image.mjs", build)

	manifest := readFile(t, ".github", "scripts", "docker-manifest.mjs")
	mustContain(t, "docker-manifest.mjs", manifest,
		"export const IMAGE_UID = '10001'",
		"export const OCI_SOURCE_URL = 'https://github.com/yarek-huang/LuWu'",
		"org.opencontainers.image.source",
		"org.opencontainers.image.revision",
		"org.opencontainers.image.version",
		// Dockerfile 里那个 ARG 的名字写在清单里一处。
		"export const DOCKERFILE_VERSION_ARG = 'LUWU_VERSION'",
	)
}

// 镜像产物包是**单独一个** artifact：原生那 17 件一个字节都不动。
func TestDockerBundleIsSeparateAndLeavesTheNativeSeventeenAlone(t *testing.T) {
	content := workflow(t, "build")
	bundle := jobSection(content, "docker_bundle")

	mustContain(t, "build.yml 的 docker_bundle 作业", bundle,
		"needs:",
		"docker",
		"prepare",
		// 按架构分目录下载，不 merge-multiple：每个架构都得带着自己那一份归档。
		"pattern: docker-luwu-*",
		"node .github/scripts/pack-docker-bundle.mjs",
		"bundle=docker-luwu-${VERSION}",
		"if-no-files-found: error",
		"retention-days: 7",
	)
	mustNotContain(t, "build.yml 的 docker_bundle 作业", bundle, "merge-multiple: true")

	// 工作流把镜像产物包的名字作为输出交给 release.yml。
	mustContain(t, "build.yml 的 outputs", topLevelSection(content, "on"),
		"docker_bundle:",
		"value: ${{ jobs.docker_bundle.outputs.bundle }}",
	)

	pack := readFile(t, ".github", "scripts", "pack-docker-bundle.mjs")
	mustContain(t, "pack-docker-bundle.mjs", pack,
		"copyFromRepo(COMPOSE_SOURCE, COMPOSE_FILE, dir)",
		"copyFromRepo(DOCKER_DOC_SOURCE, DOCKER_DOC_FILE, dir)",
		"DOCKER_CHECKSUM_FILE",
		"dockerBundleFileNames(version)",
		"dockerBundleAllNames(version)",
		// 摘要写完立刻按它自己再核一遍。
		"writeChecksums",
		"与 ${DOCKER_CHECKSUM_FILE} 里写的不一致",
		// 一个架构一个架构地核对：artifact 里只许有它自己那一份归档。
		"dockerPlatformArtifactName(version, target.arch)",
	)

	manifest := readFile(t, ".github", "scripts", "docker-manifest.mjs")
	mustContain(t, "docker-manifest.mjs", manifest,
		"export const COMPOSE_SOURCE = 'deploy/docker/compose.yaml'",
		"export const DOCKER_DOC_SOURCE = 'docs/installation/docker.md'",
		"export function dockerArchiveName",
		"export function dockerBundleArtifactName",
		"`docker-luwu-${version}`",
		"export const DOCKER_CHECKSUM_FILE = 'DOCKER-SHA256SUMS'",
		"export const COMPOSE_FILE = 'compose.yaml'",
		"export const DOCKER_DOC_FILE = 'docker.md'",
	)

	// 原生清单一个字节都没动：还是 15 件平台产物 + 1 件同版本离线说明包，
	// 校验脚本也还是按 releaseFileNames 精确比对。
	nativeManifest := readFile(t, ".github", "scripts", "release-manifest.mjs")
	mustContain(t, "release-manifest.mjs", nativeManifest, "names.push(guideArchiveName(version));")
	mustNotContain(t, "release-manifest.mjs", nativeManifest, "docker")
	verify := readFile(t, ".github", "scripts", "verify-release-files.mjs")
	mustContain(t, "verify-release-files.mjs", verify, "releaseFileNames(version)")
	mustNotContain(t, "verify-release-files.mjs", verify, "docker", "DOCKER")
}

// 合并完就核：compose.yaml 必须真的是 docker compose 认得的配置，两架构归档要真的
// load 回来再 inspect（架构、版本、提交、非 root、健康检查）。两处都只解析 / 只
// load + inspect：CI 里不运行镜像、不启动产品。
func TestDockerBundleVerifiesComposeConfigAndBothArchives(t *testing.T) {
	content := workflow(t, "build")
	bundle := jobSection(content, "docker_bundle")

	mustContain(t, "build.yml 的 docker_bundle 作业", bundle,
		// compose.yaml 只解析：config 会把文件展开校验一遍，不创建、不启动任何容器。
		"docker compose -f build/docker/bundle/compose.yaml config --quiet",
		// 同一份核对脚本，dir 就是刚合并出来的那一包。
		"node .github/scripts/verify-docker-assets.mjs --dir build/docker/bundle",
		// 真实配置：版本来自 prepare，提交就是这次构建的提交。
		"VERSION: ${{ needs.prepare.outputs.version }}",
		"REVISION: ${{ github.sha }}",
	)
	mustNotContain(t, "build.yml 的 docker_bundle 作业", bundle, "compose up", "config --services")

	// 顺序：先合并，再核 compose 配置与两架构归档，最后才上传。
	pack := strings.Index(bundle, "pack-docker-bundle.mjs")
	composeConfig := strings.Index(bundle, "docker compose -f build/docker/bundle/compose.yaml config --quiet")
	verify := strings.Index(bundle, "verify-docker-assets.mjs --dir build/docker/bundle")
	upload := strings.Index(bundle, "upload-artifact")
	if pack < 0 || composeConfig < 0 || verify < 0 || upload < 0 {
		t.Fatalf("docker_bundle 作业缺少合并 / compose 解析 / 归档核对 / 上传中的一步")
	}
	if !(pack < composeConfig && composeConfig < verify && verify < upload) {
		t.Errorf("docker_bundle 作业的顺序应为 合并 → compose config → 归档核对 → 上传")
	}

	// 核对脚本只 load 与 inspect，绝不运行镜像；工作流这一节也不许出现启动容器的东西。
	assertNothingRunsTheImage(t, "build.yml 的 docker_bundle 作业", bundle)
	assertNothingRunsTheImage(t, "build.yml", content)

	assets := readFile(t, ".github", "scripts", "verify-docker-assets.mjs")
	mustContain(t, "verify-docker-assets.mjs", assets,
		// 文件集合精确：多一件少一件都失败。
		"const expected = dockerBundleAllNames(version);",
		"const present = listFiles(dir);",
		"镜像资产应当是 ${expected.join('、')}，实际是",
		// 每份归档 load 回来再 inspect，架构与文件名一致。
		"loadArchive(file);",
		"assertImageMetadata(inspectImage(tag), {",
		"assertSavedImageArchive",
		"assertRevision(revision)",
	)
}

// 草稿 Release 先按各自的摘要复核，再把原生产物与镜像产物包一起作为附件挂上去。
func TestDraftReleaseVerifiesAndAttachesTheDockerBundle(t *testing.T) {
	content := workflow(t, "release")
	release := jobSection(content, "release")

	mustContain(t, "release.yml 的 release 作业", release,
		"name: ${{ needs.build.outputs.bundle }}",
		"path: release",
		"name: ${{ needs.build.outputs.docker_bundle }}",
		"path: docker",
		"sha256sum -c --strict SHA256SUMS",
		"sha256sum -c --strict DOCKER-SHA256SUMS",
		"release/* docker/*",
	)
	// 两个摘要都要在 gh release create 之前核完。
	checksum := strings.Index(release, "sha256sum -c --strict DOCKER-SHA256SUMS")
	create := strings.Index(release, "gh release create")
	if checksum < 0 || create < 0 || checksum > create {
		t.Errorf("DOCKER-SHA256SUMS 的复核必须排在 gh release create 之前")
	}
}

// 草稿、构建与 CI 一律不许拿 packages 权限：镜像只有人工正式发布之后才推。
func TestOnlyThePublishJobMayWritePackages(t *testing.T) {
	for _, name := range []string{"ci", "build", "release"} {
		mustNotContain(t, name+".yml", workflow(t, name), "packages:", "packages :", "packages: write")
	}
	// release.yml 唯一的写权限还是 contents: write（创建草稿那个作业）。
	release := workflow(t, "release")
	if got := strings.Count(release, "\n      contents: write"); got != 1 {
		t.Errorf("release.yml 里有 %d 处作业级 contents: write，应只有 1 处（创建草稿那一步）", got)
	}

	publishWorkflow := workflow(t, "publish-image")
	// 顶层只读，只有 publish 作业能写 packages。
	assertNoWriteAccess(t, "publish-image.yml 的 permissions", topLevelSection(publishWorkflow, "permissions"))
	assertNoWriteAccess(t, "publish-image.yml 的 verify 作业", jobSection(publishWorkflow, "verify"))
	publish := jobSection(publishWorkflow, "publish")
	mustContain(t, "publish-image.yml 的 publish 作业", publish, "packages: write", "contents: read")
	if got := strings.Count(publishWorkflow, "packages:"); got != 1 {
		t.Errorf("publish-image.yml 里有 %d 处 packages:，应只有 1 处（publish 作业）", got)
	}
}

// 新工作流只听 release published：草稿、标签推送、分支推送、PR 都触发不了它。
func TestPublishWorkflowOnlyListensToAPublishedRelease(t *testing.T) {
	content := workflow(t, "publish-image")
	on := topLevelSection(content, "on")
	mustContain(t, "publish-image.yml 的 on", on, "release:", "types:", "published")
	mustNotContain(t, "publish-image.yml 的 on", on,
		"push:", "pull_request", "workflow_call", "workflow_dispatch", "schedule:", "tags:", "branches:",
	)

	verify := jobSection(content, "verify")
	mustContain(t, "publish-image.yml 的 verify 作业", verify,
		// 标签只经环境变量进脚本。
		"TAG: ${{ github.event.release.tag_name }}",
		"node .github/scripts/resolve-version.mjs",
		// 只下载同一个版本的那五件。
		"gh release download \"$TAG\"",
		"--pattern \"luwu-${VERSION}-docker-amd64.tar.gz\"",
		"--pattern \"luwu-${VERSION}-docker-arm64.tar.gz\"",
		"--pattern \"compose.yaml\"",
		"--pattern \"docker.md\"",
		"--pattern \"DOCKER-SHA256SUMS\"",
		"sha256sum -c --strict DOCKER-SHA256SUMS",
		// 提交号问标签指向哪个提交，不靠猜。
		"commits/v${VERSION}",
		"node .github/scripts/verify-docker-assets.mjs --dir dist",
	)

	publish := jobSection(content, "publish")
	mustContain(t, "publish-image.yml 的 publish 作业", publish,
		"needs: verify",
		"gh release download \"$TAG\"",
		"sha256sum -c --strict DOCKER-SHA256SUMS",
		"node .github/scripts/push-ghcr.mjs --dir dist",
		"FLOATING: ${{ needs.verify.outputs.floating }}",
		"REVISION: ${{ needs.verify.outputs.revision }}",
	)
	// 认证只在推送作业里出现，而且只出现一次。
	if got := strings.Count(content, "docker login"); got != 1 {
		t.Errorf("publish-image.yml 里有 %d 处 docker login，应只有 1 处（推送作业）", got)
	}
	if strings.Contains(verify, "docker login") {
		t.Errorf("校验作业里不许出现 docker login：那个作业没有 packages 权限，也不该拿注册表凭据")
	}
	// 认证用 GITHUB_TOKEN，不引用任何 secrets.。
	mustContain(t, "publish-image.yml 的 publish 作业", publish, "REGISTRY_TOKEN: ${{ github.token }}")
	mustNotContain(t, "publish-image.yml", content, "secrets.", "GITHUB_TOKEN_PAT")
}

// 两个作业各下载一次附件。校验作业记下 DOCKER-SHA256SUMS **文件本身**的 SHA256；
// 推送作业第二次下载后，登录之前先比对这个摘要、再严格核对预期文件集合——两次下载
// 之间附件被换过（哪怕换成另一份自洽的清单）就停下，不会从改过的附件继续推。
func TestPublishReDownloadIsBoundToTheVerifiedChecksumDigest(t *testing.T) {
	content := workflow(t, "publish-image")
	verify := jobSection(content, "verify")
	publish := jobSection(content, "publish")

	// 校验作业把清单文件自己的摘要作为作业输出交出去。
	mustContain(t, "publish-image.yml 的 verify 作业的输出", verify,
		"outputs:",
		"sums: ${{ steps.sums.outputs.sha256 }}",
		// 摘要是对清单文件本身算的，不是对里面的行。
		"sha256sum DOCKER-SHA256SUMS | cut -d' ' -f1",
		"grep -Eq '^[0-9a-f]{64}$'",
		"echo \"sha256=$digest\" >> \"$GITHUB_OUTPUT\"",
	)
	// 摘要在校验作业里算，而且排在自己那份 DOCKER-SHA256SUMS 复核之后。
	checksum := strings.Index(verify, "sha256sum -c --strict DOCKER-SHA256SUMS")
	sums := strings.Index(verify, "sha256sum DOCKER-SHA256SUMS | cut -d' ' -f1")
	if checksum < 0 || sums < 0 || sums < checksum {
		t.Errorf("DOCKER-SHA256SUMS 本身的 SHA256 必须在清单复核之后才算")
	}

	// 推送作业第二次下载后先比对摘要，不一致就 exit 1。
	mustContain(t, "publish-image.yml 的 publish 作业", publish,
		"EXPECTED: ${{ needs.verify.outputs.sums }}",
		"sha256sum DOCKER-SHA256SUMS | cut -d' ' -f1",
		"if [ \"$actual\" != \"$EXPECTED\" ]; then",
		"exit 1",
		// 严格核对预期文件：同一份核对脚本，目录里正好是那五件，两架构归档 load 回来再 inspect。
		"node .github/scripts/verify-docker-assets.mjs --dir dist",
		"REVISION: ${{ needs.verify.outputs.revision }}",
	)
	// 三次核对（摘要比对、清单复核、文件集合与归档核对）全都排在登录之前。
	login := strings.Index(publish, "docker login")
	if login < 0 {
		t.Fatalf("publish 作业里没有 docker login")
	}
	for _, needle := range []string{
		"if [ \"$actual\" != \"$EXPECTED\" ]; then",
		"sha256sum -c --strict DOCKER-SHA256SUMS",
		"verify-docker-assets.mjs --dir dist",
	} {
		at := strings.Index(publish, needle)
		if at < 0 {
			t.Errorf("publish 作业缺少 %q", needle)
			continue
		}
		if at > login {
			t.Errorf("%q 必须排在 docker login 之前：附件对不上就不该登录、不该推", needle)
		}
	}
	// 推送排在最后：核对都过了才推。
	if push := strings.Index(publish, "push-ghcr.mjs --dir dist"); push < login {
		t.Errorf("push-ghcr.mjs 必须排在 docker login 之后")
	}
}

// 浮动标签（latest / <major>.<minor> / <major>）是全局唯一的：不同 Release 的推送
// 必须排成一队，否则两个 Release 同时读 releases/latest 再各自覆盖，stable 会被写回旧版本。
func TestPublishSerializesDifferentReleases(t *testing.T) {
	content := workflow(t, "publish-image")
	concurrency := topLevelSection(content, "concurrency")
	mustContain(t, "publish-image.yml 的 concurrency", concurrency,
		"group: luwu-ghcr-publish",
		"cancel-in-progress: false",
	)
	// 组名不能跟着 github.ref 走：那样每个标签各跑各的，正是并发抢 latest 的写法。
	mustNotContain(t, "publish-image.yml 的 concurrency", concurrency, "github.ref", "github.event", "github.head_ref")
	if got := strings.Count(content, "\nconcurrency:"); got != 1 {
		t.Errorf("publish-image.yml 里有 %d 处 concurrency:，应只有 1 处（顶层的固定组）", got)
	}
}

// 正式发布之后只做核对与合成：清单、架构、版本、提交逐条对上；不运行镜像里的任何东西，
// 也不许把标签拼进脚本。
func TestPublishVerifiesArchitectureVersionAndCommit(t *testing.T) {
	assets := readFile(t, ".github", "scripts", "verify-docker-assets.mjs")
	mustContain(t, "verify-docker-assets.mjs", assets,
		"assertChecksums(dir, version)",
		"assertSavedImageArchive",
		"loadArchive(file)",
		"assertImageMetadata(inspectImage(tag), {",
		"assertRevision(revision)",
		"dockerBundleAllNames(version)",
	)
	assertNothingRunsTheImage(t, "verify-docker-assets.mjs", assets)

	push := readFile(t, ".github", "scripts", "push-ghcr.mjs")
	mustContain(t, "push-ghcr.mjs", push,
		// 推送前再核一遍：架构、版本、提交、非 root、健康检查。
		"assertImageMetadata(inspectImage(local), {",
		"assertRevision(process.env.REVISION ?? '')",
		"docker(['push', remote])",
		// 多架构清单用 digest 合成，不是把两个标签凑一起。
		"['buildx', 'imagetools', 'create']",
		"ghcr.io/yarek-huang/luwu",
	)
	assertNothingRunsTheImage(t, "push-ghcr.mjs", push)
	// 任何脚本都不许 eval、不许把远程脚本拉下来就执行。
	for _, name := range dockerScripts {
		script := readFile(t, ".github", "scripts", name)
		mustNotContain(t, name, script, "eval(", "eval ", "curl ", "wget ", "execSync", "exec(")
		assertNothingRunsTheImage(t, name, script)
	}
}

// 预发布绝不能抢占 stable：浮动标签只在当前正式最新发布上打，精确版本照旧。
//
// 判定不看 releases/latest——它只认时间上最近公开的 Release，补发旧版本（例如 0.2.4
// 公开之后才公开 0.2.3）会让它指向旧版本，浮动标签就倒挂回去了。工作流把仓库里
// 所有已公开的 Release 列出来交给 should-tag-floating.mjs，按 SemVer 数值比较：
// 只有本次版本 >= 其中最高稳定版本才允许打浮动标签。
func TestFloatingTagsOnlyForTheLatestOfficialRelease(t *testing.T) {
	content := workflow(t, "publish-image")
	verify := jobSection(content, "verify")
	mustContain(t, "publish-image.yml 的 verify 作业", verify,
		// 是不是预发布，由 Release 自己说。
		"PRERELEASE: ${{ github.event.release.prerelease }}",
		// 是不是语义版本预发布，由版本号自己说（VERSION 来自 resolve-version.mjs）。
		"VERSION: ${{ steps.version.outputs.version }}",
		// 已公开的全部 Release（分页取全）交给脚本判定。
		"gh api --paginate \"repos/$GITHUB_REPOSITORY/releases\"",
		"node .github/scripts/should-tag-floating.mjs",
	)
	// releases/latest 只认时间上最近公开的 Release：拿它判定，补发旧版本就会倒挂。
	// 整个工作流里都不该再有这个接口。
	mustNotContain(t, "publish-image.yml", content, "releases/latest", "--jq .tag_name")

	script := readFile(t, ".github", "scripts", "should-tag-floating.mjs")
	mustContain(t, "should-tag-floating.mjs", script,
		"export function parseStableTag",
		"export function parseVersion",
		"export function compareParsed",
		"export function parseReleaseList",
		"export function highestPublishedStable",
		"export function shouldTagFloating",
		// 只认稳定的 vMAJOR.MINOR.PATCH 标签：带预发布后缀的、不是 semver 的都不算。
		"const STABLE_TAG = /^v(0|[1-9]\\d*)\\.(0|[1-9]\\d*)\\.(0|[1-9]\\d*)$/;",
		// 草稿与预发布不算「已公开稳定版本」。
		"release.draft === true || release.prerelease === true",
		// 按 SemVer 数值比较（不是字符串比较），>= 最高稳定版本才允许。
		"compareParsed(parsed, highest.version) > 0",
		"const order = compareParsed(parsed, highest.version);",
		"if (order < 0)",
		// 两道预发布门槛。
		"if (prerelease === true)",
		"if (parsed.prerelease)",
		// 结果经 stdout 与 GITHUB_OUTPUT 交给工作流。
		"floating=${result.floating}",
		"fs.appendFileSync(output, `floating=${result.floating}\\n`)",
	)

	manifest := readFile(t, ".github", "scripts", "docker-manifest.mjs")
	mustContain(t, "docker-manifest.mjs", manifest,
		"export function floatingTags(version)",
		"不许打浮动标签",
		"String(version).includes('-')",
		"return ['latest', `${major}.${minor}`, major];",
	)

	push := readFile(t, ".github", "scripts", "push-ghcr.mjs")
	mustContain(t, "push-ghcr.mjs", push,
		// 调用方传错 FLOATING=true 也拦得住。
		"if (floating) {",
		"floatingTags(version);",
		"环境变量 FLOATING 只能是 true 或 false",
		// 精确版本的多架构清单永远都推。
		"const tags = [ghcrVersionTag(version)];",
	)
}

// 文档写清楚了这条链路：镜像产物包是什么、在哪儿校验、什么时候才推 GHCR。
func TestDockerDocumentationIsWritten(t *testing.T) {
	doc := readFile(t, "docs", "ci.md")
	mustContain(t, "docs/ci.md", doc,
		"publish-image.yml",
		"docker-luwu-",
		"DOCKER-SHA256SUMS",
		"compose.yaml",
		"docker.md",
		"deploy/docker/Dockerfile",
		"deploy/docker/entrypoint.sh",
		"ubuntu-24.04-arm",
		"10001",
		"ghcr.io/yarek-huang/luwu",
		"docker image inspect",
		"docker save",
		"release: published",
	)
	record := readFile(t, "docs", "acceptance", "42.md")
	mustContain(t, "docs/acceptance/42.md", record, "#42", "L1", "ghcr.io/yarek-huang/luwu")
}

// 工作流里的 docker 命令都带固定参数，没有把标签、版本之类的输入拼进命令行的写法。
func TestDockerCommandsAreNotBuiltFromEventInput(t *testing.T) {
	pattern := regexp.MustCompile(`docker [a-z]+ \$`)
	for _, name := range allWorkflows {
		for index, step := range runSteps(workflow(t, name)) {
			if pattern.MatchString(step) {
				t.Errorf("%s.yml 第 %d 个 run 步骤把变量直接拼进了 docker 命令：%q", name, index+1, step)
			}
		}
	}
}
