package nodeagent

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// Node 是节点侧代理本身：它只回答请求，不在两次请求之间记住任何东西。
//
// 三个字段都是"从哪读"的开关，不是状态：家目录、兜底 git、时钟。生产上全部留空，
// 于是它读这台机器的家目录、PATH 上的 git 和真实时钟；测试用它们把整棵树放进临时
// 目录，不去碰真实的 $HOME。
type Node struct {
	// Home 是这个用户的家目录；空表示用进程自己的（$HOME）。
	Home string
	// GitBin 是本机 git 的路径，作为兜底；空表示用 PATH 上的 "git"。
	// 装过 git 包之后，bin/git 优先于它。
	GitBin string
	// Now 是时钟；空表示 time.Now。
	Now func() time.Time
}

// 各类 git 调用的时限。读状态是快的；建立工作树与解 bundle 要搬文件，
// 给它们的时限长得多，但仍然是有限的：一个卡住的 git 不能把代理永远挂着。
const (
	readTimeout     = 60 * time.Second
	worktreeTimeout = 5 * time.Minute
)

// Handle 回答一个请求。它总是给出一个 Response：失败写在 Error/Code 里，
// 不是靠 panic 或进程退出码表达。
//
// 需要负载的动作（install / distribute）会把 payload 读到结束；其余动作不读它，
// 于是中央不给这些动作准备负载也不会把管道写满。
func (n *Node) Handle(ctx context.Context, req Request, payload io.Reader) Response {
	resp := Response{Action: req.Action, AgentVersion: AgentVersion}
	switch req.Action {
	case ActionInventory:
		n.inventory(ctx, &resp)
	case ActionInstall:
		n.install(ctx, req, payload, &resp)
	case ActionDistribute:
		n.distribute(ctx, req, payload, &resp)
	case ActionPrepare:
		n.prepare(ctx, req, &resp)
	case ActionResidual:
		n.residual(ctx, req, &resp)
	case ActionCleanup:
		n.cleanup(ctx, req, &resp)
	default:
		fail(&resp, CodeUnknownAction,
			"不认识的 action %q；只有 inventory / install / distribute / prepare / residual / cleanup", req.Action)
	}
	return resp
}

// fail 记下一条拒绝。码与说明都写：码给机器分支，说明给人读。
func fail(resp *Response, code, format string, args ...any) {
	resp.Code = code
	resp.Error = code + ": " + fmt.Sprintf(format, args...)
}

// note 追加一条判定依据。
func note(add func(string), format string, args ...any) {
	add(fmt.Sprintf(format, args...))
}

func (n *Node) now() time.Time {
	if n.Now != nil {
		return n.Now().UTC()
	}
	return time.Now().UTC()
}

// home 返回这次请求要用的家目录。
func (n *Node) home() (string, error) {
	if h := strings.TrimSpace(n.Home); h != "" {
		if !filepath.IsAbs(h) {
			return "", fmt.Errorf("家目录 %q 不是绝对路径", h)
		}
		return filepath.Clean(h), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("读不到家目录: %w", err)
	}
	if !filepath.IsAbs(h) {
		return "", fmt.Errorf("家目录 %q 不是绝对路径", h)
	}
	return filepath.Clean(h), nil
}

// gitBin 是这次调用要用的 git：先看这台机器上装过的（bin/git），
// 没有再退回 PATH。装过一个可用的 Git 工具链之后，它就是这个节点的 git。
func (n *Node) gitBin() string {
	if home, err := n.home(); err == nil {
		if p := filepath.Join(BinDir(home), "git"); isExecutable(p) {
			return p
		}
	}
	return n.GitBin
}

// runner 是这次调用要用的 git 执行器：固定 argv、净环境、有上限。
func (n *Node) runner(timeout time.Duration) gitops.Executor {
	return gitops.Executor{Bin: n.gitBin(), Timeout: timeout, Now: n.Now}
}

// checkAbsPath 校验一个由中央给出的路径写法，返回它的规范拼写（不做解析）。
//
// 这里要挡的是"写法上就不该出现"的东西，而不是路径指向哪里。特别是点段：
// filepath.Abs 会把 ".." 清掉，于是 /root/a/../b 到了 git 那里就成了 /root/b，
// 而授权检查看到的已经是清过的那一条——一个写着往外爬的请求会被当成合法请求。
// 所以在任何 Abs/Clean 之前，先按原样逐段看一遍：相对路径、空段、"." 与 ".."
// 一律拒绝，不由这里替调用方修好。
func checkAbsPath(what, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("缺少 %s 路径", what)
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%s 路径里有 NUL 字节", what)
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s 路径 %q 不是绝对路径", what, p)
	}
	parts := strings.Split(p, string(filepath.Separator))
	for i, part := range parts {
		if i == 0 {
			// 绝对路径的第一个空段就是根。
			continue
		}
		switch part {
		case "":
			return "", fmt.Errorf("%s 路径 %q 有空段", what, p)
		case ".", "..":
			return "", fmt.Errorf("%s 路径 %q 带 %q 段", what, p, part)
		}
	}
	return p, nil
}

// checkDir 校验一个必须已经存在的目录：写法合法、真的在、是个目录。
// 它返回解析链接之后的规范路径，并报告它本身是不是一个符号链接。
func checkDir(what, p string) (canonical string, symlink bool, err error) {
	if _, err := checkAbsPath(what, p); err != nil {
		return "", false, err
	}
	link, lerr := isSymlink(p)
	if lerr != nil {
		return "", false, fmt.Errorf("%s 路径 %q 读不了: %w", what, p, lerr)
	}
	info, serr := os.Stat(p)
	if serr != nil {
		return "", false, fmt.Errorf("%s 路径 %q 不可用: %w", what, p, serr)
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("%s 路径 %q 不是目录", what, p)
	}
	resolved, rerr := filepath.EvalSymlinks(p)
	if rerr != nil {
		return "", false, fmt.Errorf("%s 路径 %q 解析不了: %w", what, p, rerr)
	}
	return resolved, link, nil
}

// nodeOS 是这台机器自己的 OS 名，用于路径大小写规则。节点代理只信自己报的这个
// 值：中央登记的那个 OS 是它的记录，不是这台机器的答案。
func nodeOS() string { return runtime.GOOS }

// isExecutable 报告路径上是不是一个可执行文件。
func isExecutable(p string) bool {
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}

// isSymlink 报告路径本身是不是一个符号链接（不跟随）。
func isSymlink(p string) (bool, error) {
	info, err := os.Lstat(p)
	switch {
	case os.IsNotExist(err):
		return false, nil
	case err != nil:
		return false, err
	case info.Mode()&os.ModeSymlink != 0:
		return true, nil
	}
	return false, nil
}

// exists 报告路径上有没有东西（不跟随符号链接）。
func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	switch {
	case os.IsNotExist(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// ensureDirChain 从根往下逐段建出一条目录，并要求链上每一段都是真实目录。
//
// 它比 os.MkdirAll 多做一件事：见到符号链接就拒绝，见到不是目录的东西就拒绝。
// 调用方给的必须是已经解析过链接的规范路径（目标目录的父目录就是），于是这里不必
// 猜"/var 是不是指向 /private/var"这类问题——那一段早在规范路径里就解开了。它建立
// 缺失的段，不覆盖任何已有的东西。
func ensureDirChain(path string) error {
	if _, err := checkAbsPath("目录", path); err != nil {
		return err
	}
	cur := string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(path, string(filepath.Separator)), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		switch {
		case os.IsNotExist(err):
			if merr := os.Mkdir(cur, 0o755); merr != nil && !os.IsExist(merr) {
				return fmt.Errorf("建不了目录 %q: %w", cur, merr)
			}
		case err != nil:
			return fmt.Errorf("读不了 %q: %w", cur, err)
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("目录 %q 是符号链接", cur)
		case !info.IsDir():
			return fmt.Errorf("%q 不是目录", cur)
		}
	}
	return nil
}

// ensureDirUnder 在 base 之下逐段建出 rel 这条目录，并返回它的绝对路径。
//
// 这条规则比 MkdirAll 多一件事：base 之下的每一段都必须是真实目录，不许是符号
// 链接。家目录本身可以是链接（那是使用者的选择，测试的临时目录也常常是），但
// .local/share/luwu 这棵树是代理自己写东西的地方：树下任何一段被别人换成指向
// 别处的链接，写入就会落到没人授权的目录里。所以这里逐段 Lstat，见到链接、
// 见到非目录，都拒绝，且什么都不写。
func ensureDirUnder(base, rel string) (string, error) {
	cur := base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("目录相对路径 %q 不合法", rel)
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		switch {
		case os.IsNotExist(err):
			if merr := os.Mkdir(cur, 0o755); merr != nil && !os.IsExist(merr) {
				return "", fmt.Errorf("建不了目录 %q: %w", cur, merr)
			}
		case err != nil:
			return "", fmt.Errorf("读不了目录 %q: %w", cur, err)
		case info.Mode()&os.ModeSymlink != 0:
			return "", fmt.Errorf("目录 %q 是符号链接", cur)
		case !info.IsDir():
			return "", fmt.Errorf("%q 不是目录", cur)
		}
	}
	return cur, nil
}
