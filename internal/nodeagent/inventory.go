package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// 受管工具清单。除这四个以外，代理不认别的包名。
const (
	PackageHC       = "hc"
	PackageGit      = "git"
	PackageCodex    = "codex"
	PackageLuwuNode = "luwu-node"
)

// 节点上另行探测的编码工具：只观测在不在、能不能 --version 起来，不归代理安装，
// 也不进 managedPackages（那会改变 install 可接受的包集合）。
const (
	ToolClaude = "claude"
	ToolPi     = "pi"
)

// PinnedHCVersion 是固定的 hc 版本。首站运行时与本仓库的文档都钉在它上面，
// 所以别的版本一律拒绝：一个"差不多"的 hc 不是这一个。
const PinnedHCVersion = "0.1.23"

// managedPackages 是受管包名与它们的固定版本（空表示版本由中央指名）。
var managedPackages = map[string]string{
	PackageHC:       PinnedHCVersion,
	PackageGit:      "",
	PackageCodex:    "",
	PackageLuwuNode: "",
}

// 探工具的时限。问版本与问登录状态都要有上限：一个卡住的工具不能把一次观测
// 拖成一次挂起。
const (
	probeTimeout     = 20 * time.Second
	codexLoginTimout = 20 * time.Second
)

// supportedArch 是这台节点的架构与 Go 同名：linux/amd64 与 linux/arm64 是首站
// 支持的两种。别的架构照实报告，但不假装它受支持。
func supportedArch(arch string) bool {
	switch arch {
	case "amd64", "arm64":
		return true
	}
	return false
}

// inventory 报告 OS/架构、受管工具与本地认证检查。
//
// 它只读：不写任何文件、不改任何配置。认证检查靠工具自己的状态子命令回答，
// 而那一句输出一个字节都不进响应——只留"成不成功"。凭据文件只按存在性与权限位
// 看，不读内容，也不去看与这个工具无关的密钥（git 的私钥不在这里检查：它属于
// git 的远端认证，不是本节点能否调度这件事的一部分）。
func (n *Node) inventory(ctx context.Context, resp *Response) {
	evidence := make([]string, 0, 8)
	defer func() { resp.Evidence = evidence }()

	resp.OS = runtime.GOOS
	resp.Arch = runtime.GOARCH
	evidence = append(evidence, "os="+resp.OS, "arch="+resp.Arch,
		"arch_supported="+boolText(supportedArch(resp.Arch)))

	home, err := n.home()
	if err != nil {
		fail(resp, CodeAgentFailed, "%v", err)
		return
	}
	evidence = append(evidence, "home="+home, "install_root="+InstallRoot(home))

	n.probeInto(ctx, home, resp, &evidence)
}

// probeInto 把工具与本地认证检查的观测填进响应，并把结论作为证据行记下。
// inventory 与 install 共用它：装完之后再观测一次，中央才看得到"现在可用了"。
func (n *Node) probeInto(ctx context.Context, home string, resp *Response, evidence *[]string) {
	tools, checks := n.probe(ctx, home)
	for _, tool := range tools {
		*evidence = append(*evidence, "tool_"+tool.Name+"="+boolText(tool.Available))
	}
	for _, check := range checks {
		*evidence = append(*evidence, "auth_"+check.Name+"="+boolText(check.Present))
	}
	resp.Tools = tools
	resp.Auth = checks
}

// probe 观测全部受管工具、节点上另行探测的编码工具与本地认证检查。顺序固定，
// 可以按名字或按下标读：
//
//	hc、git、codex、claude、pi、luwu-node
//
// 认证检查总是给出四条，缺哪一条都会让"这台机器上没有那个凭据"和"没检查过那个
// 凭据"变成同一个样子：
//
//	codex-login  codex 自己报的登录状态（只报成败，输出丢掉）
//	codex-auth   ~/.codex/auth.json 在不在、权限位对不对（不读内容）
//	claude-auth  ~/.claude/.credentials.json 在不在、权限位对不对（不读内容）
//	pi-auth      ~/.pi/agent/auth.json 在不在、权限位对不对（不读内容）
//
// 凭据文件的观测是非阻断的：只记在不在，不参与工具是否可用的判定。
//
// 这个节点不看 ~/.ssh：远端认证的私钥属于 git 的凭据，不是"这台机器能不能被
// 调度"这件事的一部分，去翻它只会碰到与本节点无关的密钥。
func (n *Node) probe(ctx context.Context, home string) ([]Tool, []AuthCheck) {
	tools := make([]Tool, 0, len(managedPackages)+2)
	checks := make([]AuthCheck, 0, 4)
	for _, name := range []string{PackageHC, PackageGit, PackageCodex, ToolClaude, ToolPi, PackageLuwuNode} {
		tool, check := n.tool(ctx, home, name)
		tools = append(tools, tool)
		if check != nil {
			checks = append(checks, *check)
		}
	}
	checks = append(checks, credentialFileCheck("codex-auth", codexAuthPath(home)))
	checks = append(checks, credentialFileCheck("claude-auth", claudeAuthPath(home)))
	checks = append(checks, credentialFileCheck("pi-auth", piAuthPath(home)))
	return tools, checks
}

// codexAuthPath 是 codex 的凭据文件：~/.codex/auth.json。
func codexAuthPath(home string) string { return filepath.Join(home, ".codex", "auth.json") }

// claudeAuthPath 是 claude 的凭据文件：~/.claude/.credentials.json。
func claudeAuthPath(home string) string { return filepath.Join(home, ".claude", ".credentials.json") }

// piAuthPath 是 pi 的凭据文件：~/.pi/agent/auth.json。
func piAuthPath(home string) string { return filepath.Join(home, ".pi", "agent", "auth.json") }

// tool 观测一个受管工具：在不在、从哪来、哪个版本、能不能用。
//
// "能找到可执行文件"不等于"能用"。每一条 Available 都要有一个真的跑过的判断：
//
//	git      bin/git 或 PATH 上的 git 能 --version 起来
//	codex    bin/codex 或 PATH 上的 codex 能 --version 起来，并且 `codex login
//	         status` 说这个节点已经登录（两件事都成立才算可用：起不来的 codex
//	         与没登录的 codex 都不算）
//	claude   bin/claude 或 PATH 上的 claude 能 --version 起来（凭据文件只看在不在，
//	         不参与判定）
//	pi       bin/pi 或 PATH 上的 pi 能 --version 起来（同上）
//	hc       受管路径上有可执行的 hc，且安装记录里就是固定的 0.1.23
//	luwu-node 受管路径上有可执行的 luwu-node
//
// 每一项判断都只跑写死的 argv，有上限，不下 shell。版本的来源有先后：先信安装
// 记录（那是代理自己核对过摘要之后写下的），再问工具自己，都问不到就留空并说明，
// 绝不猜一个版本填上去。
func (n *Node) tool(ctx context.Context, home, name string) (Tool, *AuthCheck) {
	tool := Tool{Name: name}
	installed := filepath.Join(BinDir(home), name)
	path, source := "", ""
	switch {
	case isExecutable(installed):
		path, source = installed, "install"
	default:
		if found, err := exec.LookPath(name); err == nil {
			path, source = found, "path"
		}
	}
	if path == "" {
		tool.Detail = "path=none source=none"
		if name == PackageLuwuNode {
			// 这一条要单独说：代理正在运行这件事已经说明机器上有 luwu-node，
			// 只是不在受管路径上（典型情形是首次引导）。
			if self, err := os.Executable(); err == nil {
				tool.Detail += " runner=" + self
			}
			tool.Version = AgentVersion
		}
		if name == PackageCodex {
			check := AuthCheck{Name: "codex-login", Detail: "status=codex-not-found"}
			return tool, &check
		}
		return tool, nil
	}
	tool.Detail = "path=" + path + " source=" + source
	if rec, ok := readInstallRecord(home, name); ok {
		tool.Version = rec.Version
		tool.Detail += " record_sha256=" + rec.SHA256
	}

	switch name {
	case PackageCodex:
		check, loggedIn := probeCodexLogin(ctx, home, path)
		// 版本也要真问一次：`--version` 起不来（架构不对、装坏了）的 codex 不该
		// 因为"登录状态子命令说成功"就被报成可用。
		version, runsOK := askVersion(ctx, home, path, name)
		if tool.Version == "" && runsOK {
			tool.Version = version
		}
		if !loggedIn {
			tool.Detail += " login=required"
		}
		if !runsOK {
			tool.Detail += " version=unknown runnable=false"
		}
		tool.Available = loggedIn && runsOK
		return tool, &check
	case PackageGit:
		version, ok := askVersion(ctx, home, path, name)
		if !ok {
			tool.Detail += " version=unknown runnable=false"
			return tool, nil
		}
		tool.Available = true
		if tool.Version == "" {
			tool.Version = version
		}
		return tool, nil
	case ToolClaude, ToolPi:
		// 这两个工具不归代理安装，只报告"找到可执行文件且 --version 起得来"。
		version, ok := askVersion(ctx, home, path, name)
		if !ok {
			tool.Detail += " version=unknown runnable=false"
			return tool, nil
		}
		tool.Available = true
		if tool.Version == "" {
			tool.Version = version
		}
		return tool, nil
	case PackageHC:
		// 首站只知道 hc 自己的 connect 子命令，不去猜它还有哪些开关：能不能用，
		// 由"受管路径上有它"与"安装记录就是固定的 0.1.23"两件事回答。
		if source == "install" && tool.Version == PinnedHCVersion {
			tool.Available = true
		} else if tool.Version == "" {
			tool.Detail += " version=unknown"
		}
		return tool, nil
	default:
		tool.Available = true
		if tool.Version == "" {
			tool.Version = AgentVersion
		}
		return tool, nil
	}
}

// probeCodexLogin 问 codex 自己：这个节点登录了吗。
//
// 跑的是 `codex login status`，argv 写死，绝对路径，有上限，输出丢掉。输出里可能
// 带着账号、邮箱、额度之类的信息，而这里要回答的只有"成不成功"：所以一个字节都
// 不往响应里放，也不往证据里放。命令起不来（exec 失败）与命令说不算两种情形分开报。
func probeCodexLogin(ctx context.Context, home, path string) (AuthCheck, bool) {
	check := AuthCheck{Name: "codex-login", Detail: "path=" + path}
	cctx, cancel := context.WithTimeout(ctx, codexLoginTimout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, "login", "status")
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.Env = probeEnv(home)
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	switch {
	case err == nil:
		check.Present = true
		check.Detail += " status=logged-in"
		return check, true
	case errors.Is(err, exec.ErrNotFound), errors.Is(cctx.Err(), context.DeadlineExceeded):
		check.Detail += " status=command-failed"
		return check, false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		check.Detail += " status=not-logged-in exit=" + strconv.Itoa(exitErr.ExitCode())
		return check, false
	}
	check.Detail += " status=command-failed"
	return check, false
}

// askVersion 问一个工具自己的版本。argv 是这里写死的，只有 git、codex、claude 与
// pi 有公认的 --version；hc 没有（首站只用它自己的 connect 子命令），所以不在这里猜。
func askVersion(ctx context.Context, home, path, name string) (string, bool) {
	var args []string
	switch name {
	case PackageGit, PackageCodex, ToolClaude, ToolPi:
		args = []string{"--version"}
	default:
		return "", false
	}
	cctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, args...)
	cmd.Stdin = nil
	cmd.Env = probeEnv(home)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return firstVersionToken(string(out)), true
}

// probeEnv 是问版本/问登录状态时给工具的环境：只留下它自己需要的，不带任何
// git 的重定向变量——一条继承来的 GIT_DIR 会让 PATH 上的 git 去读别的仓库。
//
// HOME 用的是这次询问的这台节点的家目录，不是代理进程自己的：探针问的是一个
// 落在 <home> 下的工具，它读的凭据也该是那个 <home> 下的（把树放进临时目录的
// 测试里，这一条就是"探针不去碰真实的 $HOME"）。
func probeEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"LC_ALL=C",
	}
}

// firstVersionToken 从一行版本输出里取出形如 2.50.1 / 0.20.0 的那一段。
// 取不到就返回空——宁可没有版本，也不要截半行输出当版本。
func firstVersionToken(out string) string {
	for _, field := range strings.Fields(out) {
		field = strings.Trim(field, "(),;")
		if field == "" {
			continue
		}
		if field[0] < '0' || field[0] > '9' {
			continue
		}
		digits := 0
		for _, r := range field {
			switch {
			case r >= '0' && r <= '9':
				digits++
			case r == '.' || r == '-' || r == '_' || r >= 'a' && r <= 'z':
			default:
				return ""
			}
		}
		if digits > 0 {
			return field
		}
	}
	return ""
}

// credentialFileCheck 看一个凭据文件：在不在、是不是普通文件、权限位是否只给
// 所有者。它不读内容——凭据内容一个字节都不进内存，也就不会漏进日志或响应。
func credentialFileCheck(name, path string) AuthCheck {
	check := AuthCheck{Name: name, Detail: "path=" + path}
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		check.Detail += " present=false"
		return check
	case err != nil:
		check.Detail += " unreadable=true"
		return check
	case info.Mode()&os.ModeSymlink != 0:
		// 一个指向别处的凭据链接不当作"有凭据"：它可能是别人放过来的。
		check.Detail += " symlink=true"
		return check
	case info.IsDir():
		check.Detail += " directory=true"
		return check
	}
	check.Present = true
	mode := info.Mode().Perm()
	check.Detail += " mode=" + modeOctal(mode)
	if mode&0o077 != 0 {
		check.Detail += " group_or_world_accessible=true"
	}
	return check
}

// modeOctal 把权限位写成 0600 这样的三位八进制。
func modeOctal(m os.FileMode) string {
	const digits = "01234567"
	p := m.Perm()
	return string([]byte{
		'0',
		digits[(p>>6)&7],
		digits[(p>>3)&7],
		digits[p&7],
	})
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// installRecord 是一次安装留下的记录：装了什么、哪个版本、内容摘要、什么形态。
// 它是幂等与"版本被换掉了吗"这两件事的依据，也是 inventory 报告版本的来源。
type installRecord struct {
	Package     string `json:"package"`
	Version     string `json:"version"`
	SHA256      string `json:"sha256"`
	Format      string `json:"format"`
	Path        string `json:"path"`
	InstalledAt string `json:"installed_at"`
}

// recordPath 是一个包的安装记录路径：<install_root>/state/<package>.json。
func recordPath(stateDir, pkg string) string { return filepath.Join(stateDir, pkg+".json") }

// readInstallRecord 读一个包的安装记录。记录不在、读不了或解不开都当作"没有记录"：
// 没有记录不是一次错误，只是这台机器上没有可核对的安装。
func readInstallRecord(home, pkg string) (installRecord, bool) {
	raw, err := os.ReadFile(recordPath(filepath.Join(InstallRoot(home), "state"), pkg))
	if err != nil {
		return installRecord{}, false
	}
	var rec installRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return installRecord{}, false
	}
	return rec, true
}
