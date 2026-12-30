// Package nodeagent 是节点侧一次性代理（cmd/luwu-node）的协议与动作。
//
// 它回答一个请求就退出：不驻留、不监听、不反过来连中央。中央通过 SSH 用固定
// argv 起它，把一行 JSON 请求写在 stdin 上（需要负载的动作再在 JSON 行之后把原始
// 字节写到 EOF），读回 stdout 上的一个 JSON 响应。协议就是这两个结构体，没有别的
// 状态：进程退出即忘，每一次调用都从请求和这台机器本身重新得出结论。
//
// # 请求与响应
//
//	{"action":"inventory"}
//	→ {"os":"linux","arch":"amd64","tools":[...],"auth":[...]}
//
//	{"action":"install","package":"hc","version":"0.1.23","sha256":"<64 hex>"}
//	<包的原始字节>
//	→ {"install":{"package":"hc",...},"tools":[...]}
//
//	{"action":"distribute","root":"/srv/luwu","path":"/srv/luwu/repos/app","oid":"<commit>"}
//	<git bundle 的字节>
//	→ {"head":"<commit>","branch":"main","bundle":{...}}
//
//	{"action":"prepare","prepare":{...gitops.PrepareRequest}}
//	→ {"prepared":{...gitops.Prepared},"evidence":[...]}
//
//	{"action":"residual","root":"/srv/luwu","path":"<worktree>","at":"<rfc3339>"}
//	→ {"status":{...gitops.WorktreeStatus}}
//
//	{"action":"cleanup","cleanup":{...gitops.CleanupRequest}}
//	→ {"cleaned":{...gitops.CleanupResult},"evidence":[...]}
//
// 两条读法上的约定，中央必须按它们来：
//
//   - 响应永远是一个 JSON 文档写在 stdout 上（一行，行尾换行），无论成败。
//     失败时 Response.Error 是"原因码: 说明"，Response.Code 是那个原因码，两个都
//     有；进程退出码只是 0 或 1（1 表示响应里带了 Error），不承载别的含义。
//   - Prepared、Status 与 Cleaned 三个嵌套结构在 JSON 里总是出现（零值即"这一项与
//     本动作无关"）。它们没有 omitempty：一个总是出现的字段比"有时不在"更容易核对。
//
// 顶层字段名统一 snake_case，与 gitops 里同等意义的字段同名，不另起一套叫法。
//
// # 边界
//
// 这个包不做的事和它做的事一样重要：它不改写任何配置，不动 SSH，不读回任何凭据
// （认证检查只看文件在不在、权限位对不对），不删除现场（失败时目录保留，留给
// 使用者判断），不联网（仓库以 bundle 形式随请求送来，包随请求送来），也不执行
// 请求里给出的命令——每一条命令的 argv 都是这里写死的。
package nodeagent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// AgentVersion 是这个代理自身的版本，随 inventory 报告。
const AgentVersion = "0.2.4"

// 动作名。请求里的 Action 只能是这六个之一。
const (
	// ActionInventory 报告这台机器的 OS/架构、受管工具与本地认证检查。
	ActionInventory = "inventory"
	// ActionInstall 校验并安装一个受管工具包（hc / git / codex / luwu-node）。
	ActionInstall = "install"
	// ActionDistribute 把一个 git bundle 落成 allowed_root 下的一个仓库目录。
	ActionDistribute = "distribute"
	// ActionPrepare 用本机 git 建立一次尝试的工作树（gitops.PrepareWorktree）。
	ActionPrepare = "prepare"
	// ActionResidual 读一次尝试工作树的残留改动（gitops.CheckResidualWrites）。
	ActionResidual = "residual"
	// ActionCleanup 在一次尝试结束后清理它的工作树（gitops.CleanupWorktree）。
	ActionCleanup = "cleanup"
)

// 安装负载的两种形态。请求里不写 Format 时按包决定（见 defaultFormat）。
const (
	// FormatFile：负载就是一个可执行文件的字节，装到 bin/<package>。
	FormatFile = "file"
	// FormatTar：负载是一个 tar 工具链，解到 toolchains/<package>/<version>/，
	// bin/<package> 指向其中的 bin/<package>（git 就是这种形态）。
	FormatTar = "tar"
)

// 失败原因码。Response.Code 只会是这些之一（或者 gitops 的路径码，见下）。
//
// 码是给机器分支用的，Response.Error 里那段说明是给人读的：判定不许去解析说明。
const (
	// CodeUnknownAction 请求里的 action 不在本包承认的六个之内。
	CodeUnknownAction = "unknown-action"
	// CodeBadRequest 请求缺字段、字段不是绝对路径、带点段、或不是合法值。
	CodeBadRequest = "bad-request"
	// CodePayloadMissing 需要负载的动作没有收到任何字节。
	CodePayloadMissing = "payload-missing"
	// CodePayloadTooLarge 负载超过上限，读到上限即停。
	CodePayloadTooLarge = "payload-too-large"
	// CodeDigestMissing 安装请求没带 sha256：没有摘要就没有可验证的离线包。
	CodeDigestMissing = "digest-missing"
	// CodeDigestMismatch 负载字节的 sha256 与请求里的不一致，什么都不装。
	CodeDigestMismatch = "digest-mismatch"
	// CodeUnknownPackage 包名不在受管清单里。
	CodeUnknownPackage = "unknown-package"
	// CodeVersionRefused 版本号不合法，或与固定版本不符（hc 固定 0.1.23）。
	CodeVersionRefused = "version-refused"
	// CodeVersionConflict 同一版本已以另一个摘要装过，不覆盖。
	CodeVersionConflict = "version-conflict"
	// CodeFormatRefused 负载形态不认识。
	CodeFormatRefused = "format-refused"
	// CodePackageInvalid 包内容不可用：条目越界、不是普通文件、缺 bin/<package>。
	CodePackageInvalid = "package-invalid"
	// CodePathRefused 路径不在 allowed_root 内、是符号链接、或指向别处。
	CodePathRefused = "path-refused"
	// CodePathNotEmpty 目标目录已存在且非空，又不是本次动作该复用的那个仓库。
	CodePathNotEmpty = "path-not-empty"
	// CodeHeadMismatch 目录在，但 HEAD 不是请求固定的 OID。
	CodeHeadMismatch = "head-mismatch"
	// CodeDirDirty 目录在，但工作区有未提交或未跟踪的东西。
	CodeDirDirty = "dir-dirty"
	// CodeWorktreeDirty 待清理的工作树有未提交或未跟踪的东西：现场保留，不清理。
	CodeWorktreeDirty = "worktree-dirty"
	// CodeOwnership 目录在，但不是本次分发建立的那个仓库（或它是别人的工作树）。
	CodeOwnership = "ownership-mismatch"
	// CodeBundleInvalid 负载不是可用的 bundle，或其中没有指向该 OID 的分支头。
	CodeBundleInvalid = "bundle-invalid"
	// CodeAgentFailed 本机环境出错（写不进去、git 起不来等），现场保留。
	CodeAgentFailed = "agent-failed"
	// CodeGitUnavailable 本机没有可用的 git。
	CodeGitUnavailable = "git-unavailable"
)

// CodePathCode 把 gitops 的路径原因码接到本协议里：遇到 ErrPathRefused 一类错误
// 时，Response.Code 取 gitops 自己的码（如 outside-allowed-root、not-empty），
// 不在这里另编一套；拿不到码时退回 fallback。
func CodePathCode(err error, fallback string) string {
	if code := gitops.ProblemCode(err); code != "" {
		return code
	}
	return fallback
}

// Request 是一次节点侧请求。字段按用途分组，用不到的留空即可。
type Request struct {
	// Action 是 inventory / install / distribute / prepare / residual / cleanup 之一。
	Action string `json:"action"`
	// Root 是这台节点的 allowed_root。distribute 与 residual 用它判断目标路径
	// 是否在授权范围内；prepare 用它自己的 Prepare.AllowedRoot。
	Root string `json:"root,omitempty"`
	// Path 是动作的目标目录：distribute 是新仓库要落的目录，residual 是那棵
	// 工作树的目录。必须是绝对路径，且不许带点段。
	Path string `json:"path,omitempty"`
	// OID 是 distribute 要核实下来的那个提交：bundle 里必须有指向它的分支头，
	// 落成之后目录的 HEAD 必须正好是它。
	OID string `json:"oid,omitempty"`
	// Package 是 install 的包名：hc / git / codex / luwu-node。
	Package string `json:"package,omitempty"`
	// Version 是 install 的版本。hc 固定为 0.1.23，其余由中央写明确切的版本号。
	Version string `json:"version,omitempty"`
	// SHA256 是负载字节的 sha256（小写十六进制）。install 必须给；distribute
	// 给了就一并核对，没给就只靠 OID 与 git 自己的对象校验。
	SHA256 string `json:"sha256,omitempty"`
	// Prepare 是 prepare 动作交给 gitops 的那一份请求，逐字段原样使用。
	Prepare gitops.PrepareRequest `json:"prepare"`
	// Cleanup 是 cleanup 动作交给 gitops 的那一份请求，逐字段原样使用。
	Cleanup gitops.CleanupRequest `json:"cleanup,omitempty"`
	// At 是观测时刻：residual 用它标注 WorktreeStatus.ObservedAt，空则用本机当前
	// 时间。它只是一个时间戳，不参与任何判定。
	At time.Time `json:"at,omitempty"`
	// Format 是安装负载的形态（file / tar）。留空时按包决定：git 是 tar，
	// 其余是 file。
	Format string `json:"format,omitempty"`
}

// Response 是一次节点侧响应。
type Response struct {
	// Error 是给人读的失败说明，形如 "digest-mismatch: ..."；成功时为空。
	Error string `json:"error,omitempty"`
	// OS 与 Arch 是这台机器的实际值与 Go 的 GOOS/GOARCH 同名：受支持的节点是
	// OS=linux，Arch=amd64 或 arm64。
	OS   string `json:"os,omitempty"`
	Arch string `json:"arch,omitempty"`
	// Head 是动作之后观测到的 HEAD 提交；Dirty 是同一处是否有未提交内容。
	// inventory 上它们没有意义，留空/false。
	Head  string `json:"head,omitempty"`
	Dirty bool   `json:"dirty"`
	// Tools 是受管工具清单（inventory 填；install 之后也带上，便于中央刷新）。
	Tools []Tool `json:"tools,omitempty"`
	// Prepared、Status 与 Cleaned 是 gitops 的原样结论。它们在 JSON 里总是出现，
	// 零值表示与本动作无关。
	Prepared gitops.Prepared       `json:"prepared"`
	Status   gitops.WorktreeStatus `json:"status"`
	Cleaned  gitops.CleanupResult  `json:"cleaned"`
	// Evidence 是判定依据的行（key=value），失败时同样给出：拒绝也要说清看到了
	// 什么。
	Evidence []string `json:"evidence,omitempty"`

	// 以下字段是协议上允许的附加项，中央可以只读它们需要的那些。

	// Action 回显本次动作，免得响应被错配到另一个请求上。
	Action string `json:"action,omitempty"`
	// Code 是 Response.Error 对应的原因码；成功时为空。
	Code string `json:"code,omitempty"`
	// AgentVersion 是这个代理的版本（AgentVersion）。
	AgentVersion string `json:"agent_version,omitempty"`
	// Branch 是动作之后 HEAD 所在的分支（分离头时为空）。
	Branch string `json:"branch,omitempty"`
	// Install 是 install 的结论：装到哪、什么版本、这次是否真的动了磁盘。
	Install *Installation `json:"install,omitempty"`
	// Distributed 是 distribute 的结论：哪个目录、哪个分支、是不是新建的。
	Distributed *Distribution `json:"distributed,omitempty"`
	// Auth 是本地认证检查（inventory 填）：只报在不在、权限位对不对。
	Auth []AuthCheck `json:"auth,omitempty"`
}

// Tool 是一个受管工具的观测。
type Tool struct {
	// Name 是 hc / git / codex / claude / pi / luwu-node 之一。
	Name string `json:"name"`
	// Version 是能确证的版本；确证不了就留空，并让 Detail 说明原因。
	Version string `json:"version,omitempty"`
	// Detail 是路径与来源等可核对的事实（key=value，分号分隔）。
	Detail string `json:"detail,omitempty"`
	// Available 报告这台机器上现在能不能用这个工具。
	Available bool `json:"available"`
}

// AuthCheck 是一次本地认证检查。它只看凭据"在不在、权限对不对"，不读内容，
// 更不把任何凭据内容写进响应。
//
// 四种检查名，每次观测都出现（不存在也出现，Present 为假），顺序固定：
//
//	codex-login 工具自己报的登录状态（codex login status 的成败），只报成败
//	codex-auth  ~/.codex/auth.json 这个凭据文件在不在、权限位是否只给所有者
//	claude-auth ~/.claude/.credentials.json 这个凭据文件在不在、权限位是否只给所有者
//	pi-auth     ~/.pi/agent/auth.json 这个凭据文件在不在、权限位是否只给所有者
//
// 前两个分开报，因为它们回答的不是同一个问题：凭据文件在，不代表它还能用；
// 只问工具，又分不清"没有凭据"和"有凭据但没登录"。四者都不读内容。
type AuthCheck struct {
	// Name 是检查名：codex-login / codex-auth / claude-auth / pi-auth。
	Name string `json:"name"`
	// Present 报告这台机器上有没有这份凭据，或这个工具是否自报已登录。
	Present bool `json:"present"`
	// Detail 是路径、权限位与结论（key=value，分号分隔），绝不含凭据内容。
	Detail string `json:"detail,omitempty"`
}

// Installation 是一次安装的结论。
type Installation struct {
	Package string `json:"package"`
	Version string `json:"version"`
	// Path 是入口可执行文件的绝对路径（$HOME/.local/share/luwu/bin/<package>）。
	Path string `json:"path"`
	// SHA256 是已安装内容的摘要（与请求给出的摘要相同，已核对）。
	SHA256 string `json:"sha256"`
	// Format 是最终采用的负载形态（file / tar）。
	Format string `json:"format"`
	// Changed 报告这次是否真的写了磁盘：同一版本同一摘要重复安装为 false，
	// 这就是幂等的判据。
	Changed bool `json:"changed"`
	// Verified 报告安装之后内容与摘要是否一致。
	Verified bool `json:"verified"`
}

// Distribution 是一次 bundle 分发的结论。
type Distribution struct {
	// Path 是仓库目录的规范路径（解掉链接之后）。
	Path string `json:"path"`
	// Branch 是 HEAD 所在的分支，head 是这个分支上的提交（等于请求的 OID）。
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	// Changed 报告这次是否真的建了目录：同一 OID 已经是那里的 HEAD 且干净时
	// 为 false，这就是幂等的判据。
	Changed bool `json:"changed"`
	// Verified 报告落成之后三项核实都通过：固定 OID、工作区干净、归属本目录。
	Verified bool `json:"verified"`
}

// InstallRoot 是这台机器上的安装根：<home>/.local/share/luwu。
//
// 中央不必须自己拼这个路径，但要能核对节点报告的路径确实落在它下面。
func InstallRoot(home string) string {
	return filepath.Join(home, ".local", "share", "luwu")
}

// BinDir 是受管工具入口目录：<home>/.local/share/luwu/bin。
// hc、git、codex、luwu-node 都装在这里。
func BinDir(home string) string {
	return filepath.Join(InstallRoot(home), "bin")
}

// MaxRequestLine 是一行 JSON 请求的上限。超过这个长度的"请求"不是一个请求。
const MaxRequestLine = 1 << 20

// MaxResponseSize 是一次响应的读取上限。超过它的输出不是一个响应。
const MaxResponseSize = 8 << 20

// ErrNoRequest 表示标准输入在请求行结束之前就没了：对端什么都没发。
var ErrNoRequest = errors.New("nodeagent: stdin ended before a request line")

// ReadRequest 从 r 读一个请求：先是一行 JSON，之后直到 EOF 的字节都是负载。
//
// 返回的负载读取器就是剩下的那条流：调用方按动作决定要不要读完它。读请求行时
// 有一个上限（MaxRequestLine），没有上限的一行会让一个坏掉的对端把代理的内存吃光。
func ReadRequest(r io.Reader) (Request, io.Reader, error) {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 64*1024)
	}
	line, err := readLine(br, MaxRequestLine)
	if err != nil {
		return Request{}, br, err
	}
	req, derr := DecodeRequest(line)
	if derr != nil {
		return Request{}, br, derr
	}
	return req, br, nil
}

// DecodeRequest 把一行 JSON 解成请求。空行不是请求。
func DecodeRequest(line []byte) (Request, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Request{}, ErrNoRequest
	}
	var req Request
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&req); err != nil {
		return Request{}, fmt.Errorf("nodeagent: 请求行不是 JSON 对象: %w", err)
	}
	// 一行里只允许一个 JSON 文档：多余的字节说明对端和我们理解的协议不一样，
	// 与其猜测后面那半段是什么，不如拒绝。
	if dec.More() {
		return Request{}, errors.New("nodeagent: 请求行里有不止一个 JSON 文档")
	}
	return req, nil
}

// EncodeRequest 把一个请求编码成一行 JSON（行尾换行），中央写到节点 stdin 上。
func EncodeRequest(req Request) ([]byte, error) {
	line, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if len(line) > MaxRequestLine {
		return nil, fmt.Errorf("nodeagent: 请求行 %d 字节，超过上限 %d", len(line), MaxRequestLine)
	}
	return append(line, '\n'), nil
}

// WriteResponse 把一个响应写成一行 JSON（行尾换行）写到 w 上。
func WriteResponse(w io.Writer, resp Response) error {
	line, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		return err
	}
	return nil
}

// ReadResponse 从 r 读一个响应。读到的字节数有上限（MaxResponseSize），
// 一个停不下来的对端不会把调用方的内存吃光。
//
// 它不要求响应是"一行"：JSON 文档本身允许空白与换行，解析交给 JSON。
func ReadResponse(r io.Reader) (Response, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxResponseSize+1))
	if err != nil {
		return Response{}, err
	}
	if len(body) > MaxResponseSize {
		return Response{}, fmt.Errorf("nodeagent: 响应超过上限 %d 字节", MaxResponseSize)
	}
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(body), &resp); err != nil {
		return Response{}, fmt.Errorf("nodeagent: 响应不是 JSON: %w", err)
	}
	return resp, nil
}

// readLine 从 br 读一行（含行尾换行的那一字节已去掉），最多 limit 字节。
// 到 EOF 时若一个字节都没读到，返回 ErrNoRequest。
func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > limit {
			return nil, fmt.Errorf("nodeagent: 请求行超过上限 %d 字节", limit)
		}
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(buf) == 0 {
				return nil, ErrNoRequest
			}
			return bytes.TrimRight(buf, "\r\n"), nil
		default:
			return nil, err
		}
	}
}

// parseVersion 检查版本号：只允许字母数字与 . _ + -，且不能以符号开头。
// 版本会进路径（toolchains/<package>/<version>/）和日志，所以字符表要窄。
func parseVersion(v string) bool {
	if v == "" || len(v) > 32 {
		return false
	}
	for i, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '+' || r == '-'):
		default:
			return false
		}
	}
	return !strings.Contains(v, "..")
}

// parseDigest 检查一个 sha256 摘要：64 位小写十六进制。
func parseDigest(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}
