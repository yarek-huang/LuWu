// #41 的容器交付物的静态校验：`deploy/docker/Dockerfile`、`deploy/docker/entrypoint.sh`、
// `deploy/docker/compose.yaml` 与 `docs/installation/docker.md`。
//
// 本轮**没有**构建镜像、没有起容器、没有连 SSH：下面每一条都只读文件，断言的是那些
// 「错了会在别人的机器上以别的方式出错」的性质——构建上下文是不是摊平的那四件、基镜像
// 是不是钉住的受支持 Alpine、身份是不是固定的非 root 10001、带凭据的标准输出有没有被
// 挡在 docker logs 之外、信号能不能到服务手上、只监听回环的服务是不是走了宿主网络。
//
// 与 #42 的约定写在断言里：构建上下文只有 `luwu`（已内嵌 Web 的 linux 可执行文件）、
// `LICENSE`、`entrypoint.sh`、`Dockerfile`，四个文件平铺，没有目录；#42 用原生运行器
// 各自构建一个架构，产物是 `docker-luwu-<版本>`，里面是双架构归档、`compose.yaml`、
// `DOCKER-SHA256SUMS` 与 `docker.md`。
package ci

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	// 固定的非 root 身份。宿主目录要用同一个 UID 预创建，所以这个数字散在镜像、
	// compose 与文档三处，必须一致。
	dockerUID = "10001"
	// 私密运行时目录与凭据文件：tmpfs 上，只有本用户可读。
	bootstrapDir  = "/run/luwu"
	bootstrapFile = "/run/luwu/bootstrap"
	// 健康检查打的路径（internal/httpapi/routes.go）。
	healthRoute = "/api/v1/health"
	// compose 的默认镜像；离线安装用 LUWU_IMAGE 覆盖。
	defaultImage = "ghcr.io/yarek-huang/luwu:0.1.0"
	// #41 与 #42 约定的构建上下文，只有这四个文件，全部平铺。
	contextFileLuwu       = "luwu"
	contextFileLicense    = "LICENSE"
	contextFileEntrypoint = "entrypoint.sh"
	contextFileDockerfile = "Dockerfile"
)

// dockerContextFiles 是构建上下文里允许出现的全部文件名（与 #42 的约定）。
var dockerContextFiles = []string{
	contextFileDockerfile, contextFileEntrypoint, contextFileLicense, contextFileLuwu,
}

// 镜像里允许出现的系统包，一个不多一个不少：根证书、SSH 客户端、Git、健康检查用的
// GNU wget。没有编译器、没有 Go、没有 Node.js——二进制是预编译的。
var dockerPackages = []string{"ca-certificates", "git", "openssh-client", "wget"}

// dockerFile 读一份容器交付物。CRLF 归一成 LF：断言是在读「构建器与 shell 会看到
// 什么」，而 .gitattributes 已经把这些文件钉成 LF 了。
func dockerFile(t *testing.T, name string) string {
	t.Helper()
	return strings.ReplaceAll(readFile(t, "deploy", "docker", name), "\r\n", "\n")
}

// dockerInstructions 返回 Dockerfile 的指令表：续行合并成一条、注释与空行去掉。
// 断言因此看的是构建器实际看到的东西，而不是源码的排版。
func dockerInstructions(content string) []string {
	var out []string
	var pending string
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if pending == "" && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
			continue
		}
		if strings.HasSuffix(trimmed, "\\") {
			pending += strings.TrimSuffix(trimmed, "\\") + " "
			continue
		}
		out = append(out, strings.TrimSpace(pending+trimmed))
		pending = ""
	}
	if pending != "" {
		out = append(out, strings.TrimSpace(pending))
	}
	return out
}

func instructionKeyword(instruction string) string {
	keyword, _, _ := strings.Cut(instruction, " ")
	return strings.ToUpper(keyword)
}

// instructionsOf 取某一类指令（FROM / RUN / COPY / ENV / USER ...）。
func instructionsOf(instructions []string, keyword string) []string {
	var out []string
	for _, instruction := range instructions {
		if instructionKeyword(instruction) == keyword {
			out = append(out, instruction)
		}
	}
	return out
}

// copySources 返回一条 COPY 指令的来源部分：去掉关键字、去掉 `--chown` 之类的开关、
// 去掉最后一项目的地。
func copySources(instruction string) []string {
	fields := strings.Fields(instruction)
	if len(fields) < 3 {
		return nil
	}
	rest := fields[1:]
	for len(rest) > 0 && strings.HasPrefix(rest[0], "--") {
		rest = rest[1:]
	}
	if len(rest) < 2 {
		return nil
	}
	return rest[:len(rest)-1]
}

// shellCode 返回脚本里除注释以外的行：注释里的字（比如提到 docker logs 的说明）
// 不该被当成脚本的行为。
func shellCode(script string) string {
	var out []string
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// composeServices 列出 compose 文件里 `services:` 之下的 service 名（缩进 2 的键）。
func composeServices(content string) []string {
	var names []string
	inServices := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if leadingSpaces(line) == 0 {
			inServices = trimmed == "services:"
			continue
		}
		if inServices && leadingSpaces(line) == 2 && strings.HasSuffix(trimmed, ":") {
			names = append(names, strings.TrimSuffix(trimmed, ":"))
		}
	}
	return names
}

// stripApkAdd 去掉 RUN 里 `apk add` 的包名列表：那一段的 wget / git 是包名，
// 不是「在构建时下载东西」。留在外面的是这条 RUN 真正执行的其他命令。
func stripApkAdd(instruction string) string {
	before, after, found := strings.Cut(instruction, "apk add")
	if !found {
		return instruction
	}
	_, rest, _ := strings.Cut(after, "&&")
	return before + " " + rest
}

// composeServiceBlock 取出一个 service 的整块：从 `  <名字>:` 到下一个缩进不超过 2 的行。
// 注释与空行跳过——注释里的字不该被当成配置。
func composeServiceBlock(content, name string) string {
	var out []string
	inside := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if leadingSpaces(line) == 2 && trimmed == name+":" {
			inside = true
			out = append(out, line)
			continue
		}
		if inside && leadingSpaces(line) <= 2 {
			break
		}
		if inside {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// yamlScalar 取块里某个键的值（只认第一个）。注释行不算。
func yamlScalar(block, key string) string {
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, key+":"); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// yamlListHas 判断块里的某个列表键是否含指定条目。
func yamlListHas(block, key, item string) bool {
	lines := strings.Split(block, "\n")
	for index, line := range lines {
		if strings.TrimSpace(line) != key+":" {
			continue
		}
		indent := leadingSpaces(line)
		for _, next := range lines[index+1:] {
			trimmed := strings.TrimSpace(next)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if leadingSpaces(next) <= indent {
				break
			}
			if trimmed == "- "+item {
				return true
			}
		}
	}
	return false
}

// 基镜像必须是钉住的 Alpine：精确版本 + 多架构索引摘要。`-latest`、浮动大版本、
// 或者换成别的发行版都会让这个断言失败——那些都会让「今天构建的」和「明天构建的」
// 不是同一个东西。
func TestDockerfilePinsOneSupportedAlpineBase(t *testing.T) {
	content := dockerFile(t, contextFileDockerfile)
	instructions := dockerInstructions(content)

	froms := instructionsOf(instructions, "FROM")
	if len(froms) != 1 {
		t.Fatalf("Dockerfile 应当只有一个 FROM（单阶段、多架构基镜像），实际 %d 个：%v", len(froms), froms)
	}
	pinned := regexp.MustCompile(`^FROM alpine:\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$`)
	if !pinned.MatchString(froms[0]) {
		t.Errorf("基镜像必须是钉住版本与摘要的官方 Alpine（形如 FROM alpine:3.25.1@sha256:…），实际 %q", froms[0])
	}

	// `# syntax=` 指令会让 BuildKit 先去 Docker Hub 拉一个前端镜像：外部下载，不要。
	// 只看指令行：说明里提到这件事的那句注释不算。
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "# syntax=") {
			t.Errorf("Dockerfile 不应有 syntax 指令（会让 BuildKit 去拉前端镜像）：%s", strings.TrimSpace(line))
		}
	}
	// 浮动标签不钉版本，等于让上游决定你跑的是什么。
	mustNotContain(t, "Dockerfile", content, ":latest", "alpine:latest")
}

// 构建上下文只有约定的四件，而且平铺。上下文里多一件、少一件、或者变成目录，
// 这个断言就会失败——#42 那边摊平错了，在这里就能看见。
func TestDockerfileBuildContextIsTheFourFlatFiles(t *testing.T) {
	instructions := dockerInstructions(dockerFile(t, contextFileDockerfile))

	// ADD 会自己下载 URL、自己解压归档：一律不用，只用 COPY。
	if adds := instructionsOf(instructions, "ADD"); len(adds) > 0 {
		t.Errorf("Dockerfile 不应使用 ADD（会下载 URL / 自动解包）：%v", adds)
	}

	copies := instructionsOf(instructions, "COPY")
	if len(copies) == 0 {
		t.Fatal("Dockerfile 里没有任何 COPY：二进制、入口脚本与许可证都要进镜像")
	}
	seen := map[string]string{}
	for _, instruction := range copies {
		sources := copySources(instruction)
		if len(sources) == 0 {
			t.Errorf("看不懂这条 COPY：%q", instruction)
			continue
		}
		for _, source := range sources {
			if !slices.Contains(dockerContextFiles, source) {
				t.Errorf("COPY 的来源 %q 不在约定的四件里（%s）：构建上下文只有摊平的那四个文件",
					source, strings.Join(dockerContextFiles, "、"))
				continue
			}
			seen[source] = instruction
		}
	}
	for _, want := range []string{contextFileLuwu, contextFileEntrypoint, contextFileLicense} {
		instruction, ok := seen[want]
		if !ok {
			t.Errorf("缺少 COPY %s：这一件必须进镜像", want)
			continue
		}
		// 三件的落点也得对上：入口脚本与二进制在 /usr/local/bin，许可证在 doc 下。
		switch want {
		case contextFileLuwu:
			mustContain(t, instruction, instruction, "/usr/local/bin/luwu")
		case contextFileEntrypoint:
			mustContain(t, instruction, instruction, "/usr/local/bin/entrypoint.sh")
		case contextFileLicense:
			mustContain(t, instruction, instruction, "LICENSE")
		}
	}
	// 相对路径、目录拷贝、通配符都不行：那就是「上下文里有别的文件」。
	mustNotContain(t, "Dockerfile", strings.Join(copies, "\n"), "COPY .", "COPY ./", "COPY *")
}

// 系统包精确到四个：多装一个编译器或 shell 工具，都是白送的攻击面。
func TestDockerfileInstallsExactlyTheAgreedPackages(t *testing.T) {
	instructions := dockerInstructions(dockerFile(t, contextFileDockerfile))

	var apkAdds []string
	for _, instruction := range instructionsOf(instructions, "RUN") {
		if strings.Contains(instruction, "apk add") {
			apkAdds = append(apkAdds, instruction)
		}
	}
	if len(apkAdds) != 1 {
		t.Fatalf("应当只有一条 apk add，实际 %d 条：%v", len(apkAdds), apkAdds)
	}
	run := apkAdds[0]
	mustContain(t, "apk add", run, "--no-cache")

	// 取 `apk add` 之后、`&&` 之前的那些词，开关去掉。
	_, after, _ := strings.Cut(run, "apk add")
	list, _, _ := strings.Cut(after, "&&")
	list, _, _ = strings.Cut(list, ";")
	var installed []string
	for _, field := range strings.Fields(list) {
		if strings.HasPrefix(field, "-") {
			continue
		}
		installed = append(installed, field)
	}
	slices.Sort(installed)
	want := slices.Clone(dockerPackages)
	slices.Sort(want)
	if !slices.Equal(installed, want) {
		t.Errorf("镜像里的系统包是 %v，应为 %v（约定只装这四个）", installed, want)
	}
}

// 构建阶段不下载任何外部内容：不取源码、不装编译器、不跑构建工具。除了 apk 的系统包，
// 镜像里的东西全部来自构建上下文那四件。
func TestDockerfileFetchesNothingAtBuildTime(t *testing.T) {
	instructions := dockerInstructions(dockerFile(t, contextFileDockerfile))

	for _, instruction := range instructionsOf(instructions, "RUN") {
		lower := strings.ToLower(stripApkAdd(instruction))
		for _, forbidden := range []string{
			"curl", "wget", "git clone", "git fetch", "apk add http", "apk add --no-cache http",
			"npm ", "node ", "go build", "go install", "pip ", "tar -x", "unzip",
		} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("RUN 里出现了外部下载/构建（%q）：%s", forbidden, instruction)
			}
		}
	}
	// 唯一允许的联网动作是 apk 取系统包，且必须来自默认仓库。
	mustNotContain(t, "Dockerfile", dockerFile(t, contextFileDockerfile), "apk add http", "--repository http")
}

// 固定非 root：UID/GID 10001，数据目录 /var/lib/luwu 属于它、0700。宿主目录要用
// 同一个数字预创建，所以镜像里这个数字必须是写死的，不能是 next-free-uid 之类的。
func TestDockerfileRunsAsTheFixedNonRootIdentity(t *testing.T) {
	instructions := dockerInstructions(dockerFile(t, contextFileDockerfile))

	users := instructionsOf(instructions, "USER")
	if len(users) != 1 {
		t.Fatalf("应当只有一条 USER（结尾那条固定非 root），实际 %v", users)
	}
	if users[0] != "USER "+dockerUID+":"+dockerUID {
		t.Errorf("USER 应为 %q，实际 %q", "USER "+dockerUID+":"+dockerUID, users[0])
	}

	joined := strings.Join(instructionsOf(instructions, "RUN"), "\n")
	mustContain(t, "创建账户的 RUN", joined,
		"addgroup -S -g "+dockerUID,
		"adduser -S -D -H -u "+dockerUID,
		"-G luwu",
		"/sbin/nologin", // 不给交互登录的 shell
		"chown "+dockerUID+":"+dockerUID+" /var/lib/luwu",
		"chmod 0700 /var/lib/luwu",
	)
	// 数据目录里不能有「先给宽权限再收窄」的中间状态。
	mustNotContain(t, "创建账户的 RUN", joined, "chmod 0777", "chmod 777")

	workdirs := instructionsOf(instructions, "WORKDIR")
	if len(workdirs) != 1 || workdirs[0] != "WORKDIR /var/lib/luwu" {
		t.Errorf("WORKDIR 应为 /var/lib/luwu，实际 %v", workdirs)
	}
	// 二进制与入口脚本必须可执行：上下文里的可执行位不保证跟着归档走。
	mustContain(t, "chmod 的 RUN", joined, "chmod 0755 /usr/local/bin/luwu /usr/local/bin/entrypoint.sh")
}

// 二进制架构与目标架构对不上就直接失败：不让「amd64 镜像里装着 arm64 二进制」
// 等到运行期才以 Exec format error 的形式出现。
func TestDockerfileChecksTheBinaryMatchesTheTargetArchitecture(t *testing.T) {
	content := dockerFile(t, contextFileDockerfile)
	instructions := dockerInstructions(content)

	mustContain(t, "Dockerfile", strings.Join(instructionsOf(instructions, "ARG"), "\n"), "TARGETARCH")

	var guard string
	for _, instruction := range instructionsOf(instructions, "RUN") {
		if strings.Contains(instruction, "TARGETARCH") {
			guard = instruction
		}
	}
	if guard == "" {
		t.Fatal("Dockerfile 里没有按 TARGETARCH 核对二进制架构的 RUN")
	}
	// ELF e_machine：3e00 = x86-64，b700 = AArch64；读不出来就失败，不猜。
	mustContain(t, "架构核对的 RUN", guard, "od ", "-j18", "-N2", "3e00", "b700", "exit 1")
	// 不匹配必须让构建失败，而不是只打印一句。
	if !strings.Contains(guard, "!=") {
		t.Errorf("架构核对的 RUN 没有比较：%s", guard)
	}
}

// 健康检查打 /api/v1/health，而且是真的 GET：那一路由只声明了 GET。
// 停信号与入口也得在位——SIGTERM 要能到服务手上。
func TestDockerfileHealthcheckAndSignalWiring(t *testing.T) {
	instructions := dockerInstructions(dockerFile(t, contextFileDockerfile))

	healthchecks := instructionsOf(instructions, "HEALTHCHECK")
	if len(healthchecks) != 1 {
		t.Fatalf("应当只有一条 HEALTHCHECK，实际 %v", healthchecks)
	}
	healthcheck := healthchecks[0]
	mustContain(t, "HEALTHCHECK", healthcheck, healthRoute, "wget", "LUWU_LISTEN", "--interval=", "--timeout=", "--retries=")
	mustNotContain(t, "HEALTHCHECK", healthcheck, "NONE", "--spider")
	// 健康检查跟着监听地址走：改了端口，检查一起跟过去，不会盯着一个没人听的端口。
	envs := strings.Join(instructionsOf(instructions, "ENV"), "\n")
	mustContain(t, "Dockerfile", envs, "LUWU_LISTEN=127.0.0.1:7777", "LUWU_DATA_DIR=/var/lib/luwu")
	// 凭据文件的位置不是环境变量：它写死在入口脚本里，镜像不提供把它挪走的开关。
	mustNotContain(t, "Dockerfile 的 ENV", envs, "LUWU_BOOTSTRAP_FILE")

	stopsignals := instructionsOf(instructions, "STOPSIGNAL")
	if len(stopsignals) != 1 || stopsignals[0] != "STOPSIGNAL SIGTERM" {
		t.Errorf("STOPSIGNAL 应为 SIGTERM，实际 %v", stopsignals)
	}
	entrypoints := instructionsOf(instructions, "ENTRYPOINT")
	if len(entrypoints) != 1 || !strings.Contains(entrypoints[0], "/usr/local/bin/entrypoint.sh") {
		t.Errorf("ENTRYPOINT 应为镜像里的入口脚本，实际 %v", entrypoints)
	}
	cmds := instructionsOf(instructions, "CMD")
	if len(cmds) != 1 || cmds[0] != `CMD ["serve"]` {
		t.Errorf("CMD 应为 [\"serve\"]，实际 %v", cmds)
	}
}

// 镜像里不留后门：没有 docker socket、没有特权、没有把密钥烤进层里。
func TestDockerfileCarriesNoSocketOrSecret(t *testing.T) {
	content := dockerFile(t, contextFileDockerfile)
	mustNotContain(t, "Dockerfile", content,
		"docker.sock",
		"--privileged",
		"SECRET", "PASSWORD", "TOKEN", "PRIVATE KEY", "credentials.json",
		"chmod 0666", "chmod 777",
	)
}

// 凭据不进 docker logs：`luwu serve` 与 `luwu restore` 都把一次性引导凭据打到标准
// 输出，入口脚本必须把这两条的标准输出重定向到 tmpfs 上的凭据文件，而且自己说的话
// 一律走标准错误。
func TestEntrypointKeepsTheCredentialOutOfDockerLogs(t *testing.T) {
	script := dockerFile(t, contextFileEntrypoint)
	lines := strings.Split(script, "\n")

	mustContain(t, "entrypoint.sh", script, "#!/bin/sh", "set -eu")
	// 凭据文件只能是 tmpfs 上那一个，不许是别的路径；目录由它推出来，两者不会各说各的。
	mustContain(t, "entrypoint.sh", script,
		"BOOTSTRAP_FILE="+bootstrapFile,
		`BOOTSTRAP_DIR=$(dirname "$BOOTSTRAP_FILE")`,
	)
	// 也不许有覆盖它的开关：环境变量一改，凭据就写到别处去了。
	mustNotContain(t, "entrypoint.sh 的代码", shellCode(script), "LUWU_BOOTSTRAP_FILE")
	// 变量后面紧跟中文标点时必须加花括号：`$VAR：` 会被当成变量名的一部分，
	// 在 `set -u` 下直接以「unbound variable」退出（本地用 sh 跑出来的）。
	braced := regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*[^\x00-\x7f]`)
	if hit := braced.FindString(shellCode(script)); hit != "" {
		t.Errorf("变量名后面紧跟非 ASCII 字符，要写成 ${VAR}：%q", hit)
	}
	// umask 077：exec 那一行的重定向因此创建出 0600 的文件，luwu 自己建的库也一样。
	mustContain(t, "entrypoint.sh", script, "umask 077")

	redirected := map[string]bool{}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		for _, command := range []string{"serve", "restore"} {
			marker := `exec "$LUWU_BIN" ` + command
			if !strings.Contains(trimmed, marker) {
				continue
			}
			redirected[command] = true
			if !strings.Contains(trimmed, `>"$BOOTSTRAP_FILE"`) {
				t.Errorf("%s 的标准输出没有重定向到凭据文件（凭据会进 docker logs）：%s", command, trimmed)
			}
		}
	}
	for _, command := range []string{"serve", "restore"} {
		if !redirected[command] {
			t.Errorf("entrypoint.sh 里找不到 %s 的执行路径", command)
		}
	}

	// 脚本自己说的话只能走标准错误。命令替换里的 printf 输出被变量接走，不算。
	speaks := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.Contains(trimmed, "$(") {
			continue
		}
		if !strings.Contains(trimmed, "printf ") && !strings.Contains(trimmed, "echo ") {
			continue
		}
		speaks++
		if !strings.Contains(trimmed, ">&2") {
			t.Errorf("入口脚本的输出必须走标准错误（标准输出是凭据通道）：%s", trimmed)
		}
	}
	if speaks == 0 {
		t.Error("entrypoint.sh 里没有输出语句：出错时要能说清该做什么")
	}
	// 凭据文件只被写，不被读回标准输出；脚本也不去翻 docker logs。
	mustNotContain(t, "entrypoint.sh 的代码", shellCode(script), `cat "$BOOTSTRAP_FILE"`, "docker logs")
}

// exec 传信号：入口脚本最后一步必须是 exec，容器里的 PID 1 就是 luwu 自己，
// `docker stop` 的 SIGTERM 直接到服务手上（而不是被一层 shell 吃掉）。
func TestEntrypointExecsTheServiceSoSignalsArrive(t *testing.T) {
	script := dockerFile(t, contextFileEntrypoint)
	lines := strings.Split(script, "\n")

	runs := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, `"$LUWU_BIN"`) {
			continue
		}
		runs++
		if !strings.HasPrefix(trimmed, "exec ") {
			t.Errorf("调用 luwu 的每一处都必须用 exec（否则信号到不了服务）：%s", trimmed)
		}
	}
	if runs < 4 {
		t.Errorf("入口脚本应当覆盖 serve / restore / backup / verify 等路径，实际只有 %d 处调用 luwu", runs)
	}
	// 入口脚本自己不碰 docker：容器里的进程不该有能力去操作宿主。
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "docker ") {
			t.Errorf("入口脚本不应调用 docker：%s", trimmed)
		}
	}
	// 入口脚本不打印任何看起来像凭据的东西。
	mustNotContain(t, "entrypoint.sh", script, "凭据=", "TOKEN=", "PASSWORD=", "SECRET=")
}

// 宿主目录由宿主预创建（根文件系统只读，容器不会替你 chown）：入口脚本要在动手
// 之前核对，并把该执行的命令直接印出来。
func TestEntrypointRequiresPreparedHostDirectories(t *testing.T) {
	script := dockerFile(t, contextFileEntrypoint)

	mustContain(t, "entrypoint.sh", script,
		"LUWU_DATA_DIR:-/var/lib/luwu",
		"stat -c %u", // 属主是不是本用户
		"id -u",      // 当前 UID
		"sudo install -d -m 0700 -o "+dockerUID+" -g "+dockerUID+" ./data", // 宿主该执行的那条命令
		bootstrapDir,
		"mode=0700",
		"uid=$(id -u),gid=$(id -g)",
	)
	// 数据目录与私密运行时目录都要先核对再启动。
	mustContain(t, "entrypoint.sh", script, "require_data_dir", "require_bootstrap_dir")
	// 缺目录、属主不对、权限不对都要明确失败，不要带着坏权限往下跑。
	if got := strings.Count(script, "fail "); got < 5 {
		t.Errorf("入口脚本里的失败路径太少（%d 处）：每一类配置问题都要说清楚该做什么", got)
	}
}

// compose：只读根文件系统、丢掉全部 capability、no-new-privileges、unless-stopped、
// service 名 luwu、宿主网络（只监听回环的服务只能这么被访问）。
func TestComposeServiceIsHardened(t *testing.T) {
	content := dockerFile(t, "compose.yaml")
	mustContain(t, "compose.yaml", content, "name: luwu")

	block := composeServiceBlock(content, "luwu")
	if block == "" {
		t.Fatal("compose.yaml 里找不到 service luwu")
	}
	// 只有一个 service：多一个就可能被 `docker compose up -d` 一起拉起来。
	if services := composeServices(content); !slices.Equal(services, []string{"luwu"}) {
		t.Errorf("compose.yaml 里应当只有 service luwu，实际 %v", services)
	}

	if got := yamlScalar(block, "image"); got != "${LUWU_IMAGE:-"+defaultImage+"}" {
		t.Errorf("默认镜像应为 ${LUWU_IMAGE:-%s}，实际 %q", defaultImage, got)
	}
	if got := yamlScalar(block, "container_name"); got != "luwu" {
		t.Errorf("container_name 应为 luwu，实际 %q", got)
	}
	if got := yamlScalar(block, "restart"); got != "unless-stopped" {
		t.Errorf("restart 应为 unless-stopped，实际 %q", got)
	}
	if got := yamlScalar(block, "network_mode"); got != "host" {
		t.Errorf("network_mode 应为 host（服务只监听回环，端口发布收不到），实际 %q", got)
	}
	if got := yamlScalar(block, "user"); got != `"`+dockerUID+":"+dockerUID+`"` {
		t.Errorf("user 应为 %q，实际 %q", dockerUID+":"+dockerUID, got)
	}
	if got := yamlScalar(block, "read_only"); got != "true" {
		t.Errorf("read_only 应为 true，实际 %q", got)
	}
	if !yamlListHas(block, "cap_drop", "ALL") {
		t.Error("cap_drop 必须丢掉全部 capability（- ALL）")
	}
	if !yamlListHas(block, "security_opt", "no-new-privileges:true") {
		t.Error("security_opt 必须含 no-new-privileges:true")
	}
	if got := yamlScalar(block, "stop_signal"); got != "SIGTERM" {
		t.Errorf("stop_signal 应为 SIGTERM，实际 %q", got)
	}
	if got := yamlScalar(block, "stop_grace_period"); got == "" {
		t.Error("缺少 stop_grace_period：服务的关闭预算是 15 秒，要留出余量")
	}
	// 不做端口发布：宿主网络下发布没有意义，而且会让人以为要开放防火墙。
	mustNotContain(t, "compose.yaml 的 luwu", block, "ports:", "privileged:", "docker.sock",
		"0.0.0.0", "--allow-origin", "network_mode: bridge", "restart: always")
}

// 数据持久化、私密运行时目录与健康检查：三件东西都在 compose 里，而且选项对得上。
func TestComposeMountsAndHealthcheck(t *testing.T) {
	block := composeServiceBlock(dockerFile(t, "compose.yaml"), "luwu")

	if !yamlListHas(block, "volumes", "./data:/var/lib/luwu") {
		t.Error("数据目录必须挂 ./data 到 /var/lib/luwu")
	}
	if !yamlListHas(block, "volumes", "./backups:/var/backups/luwu") {
		t.Error("备份目录必须挂 ./backups 到 /var/backups/luwu（备份与恢复演练的输出）")
	}
	// tmpfs 的属主与权限：凭据只给容器用户读，别的进程进不来。
	tmpfs := "/run/luwu:rw,nosuid,nodev,noexec,size=1m,mode=0700,uid=" + dockerUID + ",gid=" + dockerUID
	if !yamlListHas(block, "tmpfs", tmpfs) {
		t.Errorf("tmpfs 必须含 %q（私密运行时目录）", tmpfs)
	}
	// 只读根文件系统下 SQLite 仍需要临时空间。
	if !strings.Contains(block, "- /tmp:") {
		t.Error("tmpfs 必须给 /tmp 一块：只读根文件系统下 SQLite 排序与 VACUUM 要临时文件")
	}

	healthcheck := yamlScalar(block, "test")
	if healthcheck == "" {
		t.Fatal("compose 里没有健康检查")
	}
	// exec 形式：没有 shell，退出码就是 wget 的退出码。
	if !strings.HasPrefix(healthcheck, `["CMD",`) {
		t.Errorf("健康检查应为 exec 形式（[\"CMD\", …]），实际 %q", healthcheck)
	}
	mustContain(t, "compose 的健康检查", healthcheck, healthRoute, "wget", "LUWU_LISTEN", "127.0.0.1:7777")
	mustNotContain(t, "compose 的健康检查", healthcheck, "--spider")

	// 环境变量与镜像里的默认值对得上。凭据文件的位置不在其中：那是入口脚本里写死的
	// 常量，compose 不该提供一个能把它挪走的开关。
	mustContain(t, "compose 的 environment", block,
		"LUWU_DATA_DIR: ${LUWU_DATA_DIR:-/var/lib/luwu}",
		"LUWU_LISTEN: ${LUWU_LISTEN:-127.0.0.1:7777}",
	)
	mustNotContain(t, "compose 的 environment", block, "LUWU_BOOTSTRAP_FILE")
	if got := yamlScalar(block, "command"); got != `["serve"]` {
		t.Errorf("command 应为 [\"serve\"]，实际 %q", got)
	}
}

// 三份文件说的必须是同一件事：镜像默认标签、凭据路径、UID。任何一处漂了，
// 这里就会失败——它们分开放，最容易各自改各自的。
func TestDockerFilesAgreeWithEachOther(t *testing.T) {
	dockerfile := dockerFile(t, contextFileDockerfile)
	entrypoint := dockerFile(t, contextFileEntrypoint)
	compose := dockerFile(t, "compose.yaml")
	doc := readFile(t, "docs", "installation", "docker.md")

	for where, content := range map[string]string{
		"Dockerfile":    dockerfile,
		"entrypoint.sh": entrypoint,
		"compose.yaml":  compose,
		"docker.md":     doc,
	} {
		mustContain(t, where, content, dockerUID)
	}
	for where, content := range map[string]string{
		"entrypoint.sh": entrypoint,
		"compose.yaml":  compose,
		"docker.md":     doc,
	} {
		mustContain(t, where, content, bootstrapFile)
	}
	// 默认镜像与文档里写的默认镜像一致。
	mustContain(t, "docker.md", doc, defaultImage)
	// 离线镜像标签与版本号一致：0.1.0 的归档装出来就是这两个标签。
	version := "0.1.0"
	mustContain(t, "docker.md", doc, "luwu:"+version+"-amd64", "luwu:"+version+"-arm64")
	mustContain(t, "Dockerfile", dockerfile, "ARG LUWU_VERSION="+version)
	// 健康检查的路径在镜像、compose 与文档里是同一个。
	for where, content := range map[string]string{
		"Dockerfile":   dockerfile,
		"compose.yaml": compose,
		"docker.md":    doc,
	} {
		mustContain(t, where, content, healthRoute)
	}
}

// 文档要能离线照着做：Ubuntu 离线优先、版本切换、持久化、安全重启、SSH 转发、
// 常见错误，以及 GHCR 推送已经接线、只在人工发布 Release 之后才推、v0.1.0 已正式发布。
func TestDockerGuideCoversTheOfflinePath(t *testing.T) {
	doc := readFile(t, "docs", "installation", "docker.md")

	mustContain(t, "docs/installation/docker.md", doc,
		// 取包与核对：产物名、双架构归档、compose、校验和、本页。
		"docker-luwu-0.1.0",
		"luwu-0.1.0-docker-amd64.tar.gz",
		"luwu-0.1.0-docker-arm64.tar.gz",
		"compose.yaml",
		"DOCKER-SHA256SUMS",
		"docker.md",
		"sha256sum --check --strict",
		// 离线导入与默认镜像的覆盖方式。
		"docker load -i luwu-0.1.0-docker-amd64.tar.gz",
		"LUWU_IMAGE=luwu:0.1.0-amd64 docker compose up -d",
		defaultImage,
		"LUWU_IMAGE",
		// 宿主目录预创建：属主与权限。
		"sudo install -d -m 0700 -o 10001 -g 10001 ./data ./backups",
		// 凭据：首选免重启实时签发，启动凭据留在 tmpfs；都不从 docker logs 找。
		"docker compose exec luwu luwu bootstrap",
		"docker compose exec luwu cat /run/luwu/bootstrap",
		"首次登录前有效",
		"docker logs",
		// 可选的管理员登录口令与会话应急吊销：标准输入读口令，在线管理通道免重启。
		"docker compose exec -i luwu luwu password set",
		"docker compose exec -i luwu luwu password clear",
		"docker compose exec luwu luwu session revoke-all",
		// 健康检查与页面。
		healthRoute,
		"healthy",
		// SSH 转发（宿主网络，端口不发布）。
		"ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:7777:127.0.0.1:7777",
		"network_mode: host",
		// 版本切换与持久化。
		"docker compose up -d",
		"docker compose down",
		"./data",
		"数据库迁移",
		// 备份、校验与只读恢复。
		"docker compose run --rm luwu backup",
		"docker compose run --rm luwu verify",
		"docker compose run --rm luwu restore",
		"docker compose stop luwu",
		"read_only` 为 `true",
		// 安全重启：信号与作废的凭据。
		"docker compose restart luwu",
		"SIGTERM",
		"stop_grace_period",
		// 常见错误。
		"常见错误",
		"Exec format error",
		"数据目录已被另一个控制服务实例占用",
		"unhealthy",
		// GHCR 的实话：推送已经接线，只在人工发布 Release 之后才推；v0.1.0 已正式发布可匿名拉取。
		"人工发布",
		"已经接线",
		"release: published",
		"已正式发布",
		"可匿名拉取",
		"ghcr.io/yarek-huang/luwu:0.1.0",
		// 只支持 Linux：Docker Desktop 的 host 网络不是宿主回环。
		"只在 Linux 上用",
		// 本轮没有实机验证。
		"没有在真机上跑过",
	)
}

// 两个入口都要能走到 Docker 这一页：根 README 是仓库入口，docs/installation/README.md
// 是离线手册的入口（说明包也按它当入口校验）。
func TestDockerGuideIsReachableFromBothEntryPoints(t *testing.T) {
	mustContain(t, "README.md", readFile(t, "README.md"), "docs/installation/docker.md")
	guide := readFile(t, "docs", "installation", "README.md")
	mustContain(t, "docs/installation/README.md", guide,
		"docker.md",
		"docker-luwu-0.1.0",
		"luwu-0.1.0-docker-amd64.tar.gz",
		"luwu-0.1.0-docker-arm64.tar.gz",
	)
}

// 验收记录在位，并且写清本轮只做静态校验（没有起容器）。
func TestDockerAcceptanceRecordIsWritten(t *testing.T) {
	record := readFile(t, "docs", "acceptance", "41.md")
	mustContain(t, "docs/acceptance/41.md", record,
		"#41",
		"L1",
		"deploy/docker/Dockerfile",
		"deploy/docker/entrypoint.sh",
		"deploy/docker/compose.yaml",
		"docs/installation/docker.md",
		"internal/ci/docker_runtime_test.go",
		"没有启动容器",
	)
}

// entrypointCaseBranches 把入口脚本里 case "$command_name" in … esac 的分派拆成
// 「模式 → 分支正文」的表：模式是 `|` 分隔的那些词，正文是分支里除模式行
// 与 `;;` 以外的行。断言因此能逐条看「哪个模式会做什么」，而不是在整份
// 脚本里找字符串。
func entrypointCaseBranches(t *testing.T, script string) map[string]string {
	t.Helper()
	lines := strings.Split(script, "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == `case "$command_name" in` {
			start = index + 1
			break
		}
	}
	if start < 0 {
		t.Fatal(`entrypoint.sh 里找不到 case "$command_name" 的分派`)
	}
	branches := map[string]string{}
	pattern := ""
	var body []string
	flush := func() {
		if pattern != "" {
			branches[pattern] = strings.Join(body, "\n")
		}
		pattern, body = "", nil
	}
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		// 只有顶格的 esac 才结束分派：backup 分支里还有一个嵌套的 case/esac。
		if leadingSpaces(line) == 0 && trimmed == "esac" {
			flush()
			return branches
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if leadingSpaces(line) > 0 {
			if trimmed == ";;" {
				flush()
				continue
			}
			if pattern != "" {
				body = append(body, line)
			}
			continue
		}
		if strings.HasSuffix(trimmed, ")") {
			pattern = strings.TrimSuffix(trimmed, ")")
			body = nil
		}
	}
	flush()
	return branches
}

// 子命令是一张白名单。理由不是整齐：cmd/luwu 的 run() 在第一个参数以 - 开头时把子命令
// 当成 serve，`docker compose run --rm luwu --data-dir …` 于是变成一次服务启动，
// 一次性引导凭据直接打到标准输出——在 docker compose up / logs 下就是 docker logs。
func TestEntrypointRefusesUnknownCommandsInsteadOfDefaultingToServe(t *testing.T) {
	script := dockerFile(t, contextFileEntrypoint)
	branches := entrypointCaseBranches(t, script)

	// serve / restore / backup / verify 四条路径必须在位，而且都是 exec 到底。
	for _, command := range []string{"serve", "restore", "backup", "verify"} {
		body, ok := branches[command]
		if !ok {
			t.Errorf("entrypoint.sh 里找不到 %s 分支", command)
			continue
		}
		mustContain(t, "entrypoint.sh 的 "+command+" 分支", body, `exec "$LUWU_BIN" `+command)
	}

	// 免重启的本地管理入口：bootstrap / session / password 也是白名单里的子命令，
	// 未显式给 --data-dir 时用 $LUWU_DATA_DIR 补上。
	for _, command := range []string{"bootstrap", "session", "password"} {
		body, ok := branches[command]
		if !ok {
			t.Errorf("entrypoint.sh 里找不到 %s 分支", command)
			continue
		}
		mustContain(t, "entrypoint.sh 的 "+command+" 分支", body,
			`exec "$LUWU_BIN" `+command, "--data-dir", `"$DATA_DIR"`)
		// 这三条路径的标准输出是给人看的（凭据 / 提示），不重定向到凭据文件：
		// `docker compose exec luwu luwu bootstrap` 的输出要直接回到管理员终端。
		mustNotContain(t, "entrypoint.sh 的 "+command+" 分支", body, `>"$BOOTSTRAP_FILE"`)
	}

	// 会执行 luwu 的模式只能是认识的子命令；* 与 -* 都不在此列。
	allowed := map[string]bool{
		"serve": true, "restore": true, "backup": true, "verify": true,
		"bootstrap": true, "session": true, "password": true,
		"version": true, "help": true, "-h": true, "--help": true,
	}
	for pattern, body := range branches {
		if !strings.Contains(body, `"$LUWU_BIN"`) {
			continue
		}
		for _, word := range strings.Split(pattern, "|") {
			if word = strings.TrimSpace(word); !allowed[word] {
				t.Errorf("模式 %q 会执行 luwu，但 %q 不在允许的子命令里：未知命令必须拒绝", pattern, word)
			}
		}
	}

	// version 与 help 照旧原样交给 luwu（它们的输出不是凭据）。
	for _, want := range []string{"version", "help"} {
		found := false
		for pattern, body := range branches {
			if !strings.Contains(body, `"$LUWU_BIN"`) {
				continue
			}
			for _, word := range strings.Split(pattern, "|") {
				if strings.TrimSpace(word) == want {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("entrypoint.sh 应当允许 %s 子命令原样交给 luwu", want)
		}
	}

	// 默认分支与「第一个参数是选项」的分支都必须明确失败，一个字节都不往下传。
	for _, pattern := range []string{"*", "-*"} {
		body, ok := branches[pattern]
		if !ok {
			t.Errorf("entrypoint.sh 缺少 %q 分支：未知命令与选项要在这里停下", pattern)
			continue
		}
		if strings.Contains(body, `"$LUWU_BIN"`) {
			t.Errorf("entrypoint.sh 的 %q 分支不应调用 luwu（会把命令原样传下去）：%s", pattern, body)
		}
		mustContain(t, "entrypoint.sh 的 "+pattern+" 分支", body, "fail ")
	}

	// 顺序也是行为的一部分：-* 必须排在 * 前面，否则选项先被兜底分支吃掉。
	dash, star := strings.Index(script, "\n-*)"), strings.Index(script, "\n*)")
	if dash < 0 || star < 0 || dash > star {
		t.Error("entrypoint.sh 里 -* 分支要排在 * 分支前面（首参数是选项时先认出它）")
	}
}

// 权限：umask 077 必须在分派之前就生效，而不是藏在 serve/restore 的函数里——backup 与
// verify 不碰凭据，但同样会写文件（备份里可能有私有代码），凭据文件更是只有本用户能读。
func TestEntrypointAppliesTheUmaskBeforeAnyCommandRuns(t *testing.T) {
	lines := strings.Split(dockerFile(t, contextFileEntrypoint), "\n")

	umaskAt, caseAt, firstExec := -1, -1, -1
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "umask ") && trimmed != "umask 077" {
			t.Errorf("入口脚本只应有 umask 077，实际还有 %q", trimmed)
		}
		if trimmed == "umask 077" && leadingSpaces(line) == 0 {
			umaskAt = index
		}
		if trimmed == `case "$command_name" in` && caseAt < 0 {
			caseAt = index
		}
		if strings.HasPrefix(trimmed, "exec ") && firstExec < 0 {
			firstExec = index
		}
	}
	if umaskAt < 0 {
		t.Fatal("entrypoint.sh 里没有顶格的 umask 077（只写在某个函数里是不够的）")
	}
	if caseAt >= 0 && umaskAt > caseAt {
		t.Error("umask 077 要写在子命令分派之前：backup / verify 同样会写文件")
	}
	if firstExec >= 0 && umaskAt > firstExec {
		t.Error("umask 077 要写在第一次 exec 之前：凭据文件的 0600 就靠它")
	}
}

// 凭据的实话：文件里那串是这次启动签发的，再 cat 一次还是同一串。已经用过的凭据不能
// 靠「重新 cat」刷新——要么从已登录的一端签配对凭据，要么安排重启。文档也不能教人把
// 凭据复制到宿主上的文件里。
func TestDockerGuideDoesNotPromiseACredentialRefreshOrACopy(t *testing.T) {
	doc := readFile(t, "docs", "installation", "docker.md")

	mustContain(t, "docs/installation/docker.md", doc,
		"再 `cat` 一次还是同一串",
		"生成配对凭据",
		"安排重启",
	)
	mustNotContain(t, "docs/installation/docker.md", doc,
		"luwu-bootstrap.txt", // 复制到宿主文件
		"~/luwu-bootstrap",   // 同上
		"重新执行第 5 节的命令取新的",    // 「再 cat 一次就有新凭据」
	)
}

// .env：首选把 LUWU_IMAGE 持久化在那里，不能覆盖已有的 .env（会把别的设置一起抹掉），
// 而且后面的 docker compose run 用的必须是同一个镜像。
func TestDockerGuidePersistsTheImageInDotEnvWithoutClobberingIt(t *testing.T) {
	doc := readFile(t, "docs", "installation", "docker.md")

	mustContain(t, "docs/installation/docker.md", doc,
		"不要用 `>` 覆盖已有的 `.env`",
		"grep -q '^LUWU_IMAGE=' .env",
		"docker compose run",
		"同一个镜像",
	)
	mustNotContain(t, "docs/installation/docker.md", doc, "echo 'LUWU_IMAGE=luwu:0.1.0-amd64' > .env")
}
