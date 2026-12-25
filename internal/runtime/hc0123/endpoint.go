package hc0123

import (
	"context"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 本文件是固定发行版 v0.1.23 的端点解析：一个 core 在哪里监听，按
// crates/herdr-core/src/paths.rs 与 platform/*.rs 的规则，由**注入的输入**决定。
//
// 本包不读环境变量、不读 config.toml、不枚举 \\.\pipe\、不探测本机文件系统：
// 所有输入都由调用方给出（环境快照、已解析的 config 字段、是否有 /run/user/<uid>），
// 因此同一次选择在任何机器上都能复现，测试也只用假数据。
//
// 规则（与固定发行版一致）：
//
//	HC_SOCKET  >  config.toml 的 socket  >  运行目录（XDG_RUNTIME_DIR、/run/user/<uid>、状态目录）
//
// 前三者是**唯一地址**：一旦给出，就不存在候选表，也不回退到后面的任何来源。
// Windows 上地址是按账户与会话命名的管道，名称里带账户段，因此解析出来的地址
// 只会是当前账户当前会话的那一条；别的账户、别的会话以及 holder 端点都不是连接目标。

// Platform 是按哪一套平台规则解析端点。它由调用方注入，本包从不探测平台。
type Platform string

const (
	// Darwin 是 macOS：Unix 套接字，sun_path 上限 103 字节。
	Darwin Platform = "darwin"
	// Linux 是 Linux：Unix 套接字，sun_path 上限 107 字节。
	Linux Platform = "linux"
	// Windows 是 Windows：命名管道，名称上限 256 个字符。
	Windows Platform = "windows"
)

// 平台上限取自固定发行版：platform/unix.rs 的 MAX_SOCKET_PATH（sun_path.len() - 1）
// 与 platform/windows.rs 的 MAX_SOCKET_PATH。
const (
	maxSocketPathDarwin  = 103
	maxSocketPathLinux   = 107
	maxSocketPathWindows = 256
)

// pipeRoot 是本机命名管道的命名空间。管道不是文件，只在 Windows 上出现。
const pipeRoot = `\\.\pipe\`

// holderIDHexLen 是 holder 端点名的十六进制后缀长度（paths.rs 的 HOLDER_ID）。
// holder 的每个监听点是 `<holder 端点去掉 .sock>.<8 位十六进制>.sock`，
// 因此 holder 一侧的最长路径是 holder 端点长度 + 1 + 8。
const holderIDHexLen = 8

// defaultSession 是没有 HC_SESSION 时的会话名（固定发行版的取值）。
const defaultSession = "default"

// endpointNamePrefix 是 Windows 管道名的固定前缀段。
const endpointNamePrefix = "herdr-core-"

func (p Platform) valid() bool {
	return p == Darwin || p == Linux || p == Windows
}

func (p Platform) maxSocketPath() int {
	switch p {
	case Darwin:
		return maxSocketPathDarwin
	case Linux:
		return maxSocketPathLinux
	case Windows:
		return maxSocketPathWindows
	default:
		return 0
	}
}

// EndpointKind 是地址的种类：Unix 上是文件系统里的套接字，Windows 上是命名管道。
type EndpointKind string

const (
	// EndpointUnixSocket 是一个 Unix 域套接字路径。
	EndpointUnixSocket EndpointKind = "unix_socket"
	// EndpointNamedPipe 是一个 Windows 命名管道名。
	EndpointNamedPipe EndpointKind = "named_pipe"
)

// EndpointSource 说明这个地址是凭什么选出来的。它不是猜测：每一种来源对应
// 固定发行版里的一条明确规则。
type EndpointSource string

const (
	// SourceExplicit 表示 HC_SOCKET 显式指定。
	SourceExplicit EndpointSource = "hc_socket"
	// SourceConfig 表示可信 config.toml 的 socket 字段（由调用方解析后传入）。
	SourceConfig EndpointSource = "config_socket"
	// SourceRuntimeDir 表示运行目录（XDG_RUNTIME_DIR 或 /run/user/<uid>）。
	SourceRuntimeDir EndpointSource = "runtime_dir"
	// SourceStateDir 表示状态目录（XDG_STATE_HOME 或 ~/.local/state）。
	SourceStateDir EndpointSource = "state_dir"
	// SourceNamedPipe 表示按账户与会话算出的 Windows 命名管道。
	SourceNamedPipe EndpointSource = "named_pipe"
)

// EndpointInput 是解析一个节点端点所需的全部输入。字段全部由调用方注入，
// 本包不读环境、不读配置文件、不枚举管道，也不检查文件是否存在。
type EndpointInput struct {
	// Node 是这个端点所属的节点。端点与节点绑定，不得跨节点使用。
	Node runtime.NodeID
	// Platform 决定按哪一套规则解析。
	Platform Platform
	// HC_SOCKET 是显式指定的地址。给出时它就是唯一地址。
	HC_SOCKET string
	// HC_SESSION 是会话名；空表示 default。名字进目录名与管道名，因此受限。
	HC_SESSION string
	// ConfigSocket 是已经从可信 config.toml 的 socket 字段解析出的值（可为空）。
	// 信任边界在调用方：本包不读该文件，也不复核它的可信度。
	ConfigSocket string
	// Home 是用户主目录，只在 XDG_STATE_HOME 为空时用于算状态目录。
	Home string
	// XDG_RUNTIME_DIR 是运行目录；空表示看 RunUserDir，再不行落到状态目录。
	XDG_RUNTIME_DIR string
	// XDG_STATE_HOME 是状态目录的根；空表示 <Home>/.local/state。
	XDG_STATE_HOME string
	// Username 是 Windows 账户名。管道名按账户隔离，因此它决定管道名的账户段。
	Username string
	// UID 用于 /run/user/<uid> 这一处回落。
	UID int
	// RunUserDir 表示 /run/user/<uid> 存在（注入的判定结果，不在这里 stat）。
	RunUserDir bool
}

// Endpoint 是一个**已选定**的端点：只有一个地址，没有候选表，也不含扫描结果。
type Endpoint struct {
	// Node 是这个端点所属的节点。
	Node runtime.NodeID
	// Platform 是解析它所用的平台规则。
	Platform Platform
	// Kind 是地址种类。
	Kind EndpointKind
	// Address 是唯一地址：Unix 上是绝对路径，Windows 上是 \\.\pipe\… 管道名。
	Address string
	// Source 说明它是凭什么选出来的。
	Source EndpointSource
	// Session 是会话名（解析后的取值，缺省为 default）。
	Session string
	// HolderAddress 是同一节点上 holder 的端点。它只是记录：
	// holder 属于节点进程内部，本包从不连接它，也不会退而求其次去连它。
	HolderAddress string
}

// CheckNode 报告这个端点是不是为给定节点解析的。端点不跨节点：拿着一个节点的
// 地址去连另一个节点，地址就不再代表被观察的那个节点。
func (ep Endpoint) CheckNode(node runtime.NodeID) error {
	if node == "" {
		return endpointErr("endpoint %s: node is required", ep.Address)
	}
	if ep.Node != node {
		return endpointErr("endpoint %s belongs to node %q, not %q", ep.Address, ep.Node, node)
	}
	return nil
}

// endpointErr 构造端点解析失败的标准化错误。
//
// 端点定不下来就没有可用的连接，因此归为不可达；解不出端点不是协议解码问题，
// 也不说明远端进程已经结束。Cause 保留具体原因。
func endpointErr(format string, args ...any) *runtime.Error {
	return &runtime.Error{
		Kind:    runtime.ErrUnreachable,
		Message: fmt.Sprintf(format, args...),
	}
}

// SelectEndpoint 按固定发行版 v0.1.23 的规则选定唯一端点。
//
// 优先级是固定发行版定下的：HC_SOCKET，其次可信 config.toml 的 socket，
// 其次运行目录（XDG_RUNTIME_DIR，其次 /run/user/<uid>），最后状态目录；
// Windows 上这三者之后是 `\\.\pipe\herdr-core-<账户>-<会话>.sock`。
//
// 前面任何一步给出地址，后面就不再参与：**不存在回退**。指定了 HC_SOCKET 却连不上时，
// 本包不会悄悄换去 config 或运行目录——那等于连到另一个 core 上。
func SelectEndpoint(in EndpointInput) (Endpoint, error) {
	if !in.Platform.valid() {
		return Endpoint{}, endpointErr("unknown platform %q", in.Platform)
	}
	session, err := sessionName(in.HC_SESSION)
	if err != nil {
		return Endpoint{}, err
	}
	ep := Endpoint{
		Node:     in.Node,
		Platform: in.Platform,
		Session:  session,
	}
	if in.Platform == Windows {
		ep.Kind = EndpointNamedPipe
	} else {
		ep.Kind = EndpointUnixSocket
	}

	switch {
	case in.HC_SOCKET != "":
		ep.Address = in.HC_SOCKET
		ep.Source = SourceExplicit
	case in.ConfigSocket != "":
		ep.Address = in.ConfigSocket
		ep.Source = SourceConfig
	case in.Platform == Windows:
		user := pipeUser(in.Username)
		if user == "" {
			// 没有账户名就写不出带账户段的管道名。固定发行版会算成
			// `herdr-core--<session>.sock`：那是一个不指向任何账户的名字，
			// 本实现拒绝猜测，而不是试一个可能属于别人的名字。
			return Endpoint{}, endpointErr("windows endpoint needs an account name; USERNAME resolved to no ascii letters or digits")
		}
		ep.Address = pipeRoot + endpointNamePrefix + user + "-" + session + ".sock"
		ep.Source = SourceNamedPipe
	default:
		ep.Address, ep.Source, err = unixDefaultEndpoint(in, session)
		if err != nil {
			return Endpoint{}, err
		}
	}

	ep.HolderAddress = holderAddress(ep.Address)
	if err := checkEndpoint(ep, in); err != nil {
		return Endpoint{}, err
	}
	return ep, nil
}

// unixDefaultEndpoint 算 Unix 上的默认端点：运行目录，否则状态目录。
func unixDefaultEndpoint(in EndpointInput, session string) (string, EndpointSource, error) {
	if run := in.runtimeDir(); run != "" {
		// hc 用 XDG_RUNTIME_DIR（没有它时用 /run/user/<uid>）下的 herdr-core 目录。
		return path.Join(run, "herdr-core", session+".sock"), SourceRuntimeDir, nil
	}
	state, err := in.stateDir(session)
	if err != nil {
		return "", "", err
	}
	// 没有运行目录时套接字就在状态目录里：<state>/herdr-core/<session>/<session>.sock。
	return path.Join(state, session+".sock"), SourceStateDir, nil
}

// runtimeDir 返回 hc 放套接字的运行目录（不含 herdr-core）；空表示没有运行目录。
// 固定发行版的顺序是 XDG_RUNTIME_DIR，其次 /run/user/<uid>（存在时）。
func (in EndpointInput) runtimeDir() string {
	if in.XDG_RUNTIME_DIR != "" {
		return in.XDG_RUNTIME_DIR
	}
	if in.RunUserDir {
		return "/run/user/" + strconv.Itoa(in.UID)
	}
	return ""
}

// stateDir 返回状态目录：<XDG_STATE_HOME 或 Home/.local/state>/herdr-core/<session>。
//
// 两处都不给时不猜：固定发行版会回落到 "/"，那会让地址变成 /.local/state/…，
// 一个不属于当前用户的状态目录；这里拒绝。
func (in EndpointInput) stateDir(session string) (string, error) {
	base := in.XDG_STATE_HOME
	if base == "" {
		if in.Home == "" {
			return "", endpointErr("state directory needs XDG_STATE_HOME or a home directory")
		}
		base = path.Join(in.Home, ".local", "state")
	}
	return path.Join(base, "herdr-core", session), nil
}

// sessionName 规范化 HC_SESSION：去掉两端空白，空取 default；"."、".."、
// 控制字符与路径分隔符等不能进目录名与管道名的字符一律拒绝（固定发行版同样拒绝）。
func sessionName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return defaultSession, nil
	}
	if name == "." || name == ".." {
		return "", endpointErr("HC_SESSION %q can't be a folder name", name)
	}
	for _, r := range name {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return "", endpointErr("HC_SESSION %q can't be a folder name", name)
		}
	}
	return name, nil
}

// pipeUser 取账户名在管道名里的那一段：固定发行版只保留 ASCII 字母与数字，
// 因此 "first.last" 在管道名里是 "firstlast"。
func pipeUser(username string) string {
	var b strings.Builder
	for _, r := range username {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// holderAddress 是同一节点 holder 端点的名字：把 .sock 换成 .holder.sock，
// 与固定发行版 `socket.with_extension("holder.sock")` 对 `<session>.sock` 的结果一致。
func holderAddress(address string) string {
	if strings.HasSuffix(address, ".sock") {
		return strings.TrimSuffix(address, ".sock") + ".holder.sock"
	}
	return address + ".holder.sock"
}

// checkEndpoint 复核选定的地址，把“不是连接目标”的地址挡在开连接之前：
//
//   - 地址必须是确定的绝对地址（Unix 绝对路径 / Windows 命名管道），
//     不按调用进程的工作目录解析；
//   - holder 端点永远不是连接目标：它属于节点进程内部，不是 JSON-RPC 入口；
//   - Windows 上，形如 herdr-core-<账户>-<会话>.sock 的管道必须属于本账户——
//     别人的账户段意味着别人的 core；
//   - 地址（含 holder 一侧的最长形式）不得超过该平台的路径上限。
func checkEndpoint(ep Endpoint, in EndpointInput) error {
	switch ep.Platform {
	case Windows:
		if err := checkPipe(ep.Address, in, "socket", false); err != nil {
			return err
		}
		// holder 端点是记下来的，不是连接目标：它本来就是 holder 的管道名。
		if err := checkPipe(ep.HolderAddress, in, "holder socket", true); err != nil {
			return err
		}
	default:
		if !strings.HasPrefix(ep.Address, "/") {
			return endpointErr("endpoint %q is not an absolute socket path", ep.Address)
		}
		if !strings.HasPrefix(ep.HolderAddress, "/") {
			return endpointErr("holder endpoint %q is not an absolute socket path", ep.HolderAddress)
		}
		if isHolderEndpoint(ep.Address) {
			return endpointErr("endpoint %q is a holder endpoint, not a core socket", ep.Address)
		}
	}
	return checkEndpointLength(ep)
}

// isHolderEndpoint 报告一个地址是不是 holder 一侧的名字。
func isHolderEndpoint(address string) bool {
	return strings.Contains(endpointBase(address), ".holder.")
}

// endpointBase 返回地址的最后一段（Unix 是文件名，Windows 是管道名）。
func endpointBase(address string) string {
	if i := strings.LastIndexAny(address, `/\`); i >= 0 {
		return address[i+1:]
	}
	return address
}

// checkPipe 复核 Windows 管道名：必须是本机管道命名空间里的单个名字，
// 并且（当它按 herdr-core 的命名规则带账户段时）账户段就是本账户。
//
// allowHolder 为真表示这个名字是记下来的 holder 端点本身；为假时 holder 管道
// 一律拒绝——holder 不是 JSON-RPC 入口，连接它什么也得不到。
func checkPipe(address string, in EndpointInput, what string, allowHolder bool) error {
	if !strings.HasPrefix(address, pipeRoot) {
		return endpointErr("%s %q is not a named pipe (want %s…)", what, address, pipeRoot)
	}
	name := strings.TrimPrefix(address, pipeRoot)
	if name == "" || strings.ContainsAny(name, `/\`) {
		return endpointErr("%s %q is not a single named pipe name", what, address)
	}
	if !allowHolder && strings.Contains(name, ".holder.") {
		return endpointErr("%s %q is a holder pipe, not a core pipe", what, address)
	}
	if user, ok := pipeAccountSegment(name); ok {
		// 管道名里的账户段只有 ASCII 字母数字（见 pipeUser）。这一段不等于本账户，
		// 就是另一个账户的 core：连接它会跨账户。
		if want := pipeUser(in.Username); user != want {
			return endpointErr("%s %q belongs to another account, not %q", what, address, in.Username)
		}
	}
	return nil
}

// pipeAccountSegment 取出 `herdr-core-<账户>-<会话>.sock` 里的账户段。
// 不符合这个命名规则的名字（例如调用方自己指定的管道）返回 ok=false。
func pipeAccountSegment(name string) (string, bool) {
	if !strings.HasPrefix(name, endpointNamePrefix) || !strings.HasSuffix(name, ".sock") {
		return "", false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(name, endpointNamePrefix), ".sock")
	i := strings.IndexByte(rest, '-')
	if i <= 0 {
		return "", false
	}
	return rest[:i], true
}

// checkEndpointLength 复核路径上限：地址本身，以及 holder 一侧最长的监听点
// （holder 端点 + 一个点 + 8 位十六进制后缀）都不得超过该平台的上限。
func checkEndpointLength(ep Endpoint) error {
	longest := len(ep.HolderAddress) + 1 + holderIDHexLen
	if len(ep.Address) > longest {
		longest = len(ep.Address)
	}
	max := ep.Platform.maxSocketPath()
	if longest > max {
		return endpointErr(
			"the socket path for session %q is too long here (%d bytes; this platform allows %d)",
			ep.Session, longest, max)
	}
	return nil
}

// Connector 在已解析的端点上打开传输。它是**注入**的：本包不实现任何真实连接，
// 也不读本机配置、不枚举管道、不建立网络连接。测试给内存实现，生产由调用方接上真实传输。
type Connector interface {
	// Connect 在 ctx 内打开 ep 上的传输。返回的传输交给 Dial，由连接负责关闭。
	Connect(ctx context.Context, ep Endpoint) (io.ReadWriteCloser, error)
}

// ConnectorFunc 让一个函数满足 Connector。
type ConnectorFunc func(ctx context.Context, ep Endpoint) (io.ReadWriteCloser, error)

// Connect 调用函数本身。
func (f ConnectorFunc) Connect(ctx context.Context, ep Endpoint) (io.ReadWriteCloser, error) {
	return f(ctx, ep)
}

// DialEndpoint 在节点端点上拨号：解析端点、用注入的连接器打开传输，然后走既有的
// Dial 握手。
//
// 它同样**只试一次**：地址选定之后不会因为连不上就换下一个来源——HC_SOCKET 指定了
// 地址，那个地址就是它；连不上就是不可达，不是“换一个 core 试试”。握手仍然只发一次
// hello，不重试、不重发（与 Dial 的契约一致）。
//
// 跨节点会被拒绝：输入里的 Node 与要连的节点不一致时立即返回，不会连接。
func DialEndpoint(ctx context.Context, node runtime.NodeID, in EndpointInput, conn Connector) (*Client, runtime.CapabilitySnapshot, Endpoint, error) {
	ep := Endpoint{}
	if node == "" {
		return nil, runtime.CapabilitySnapshot{}, ep, endpointErr("dial %s: node is required", in.HC_SOCKET)
	}
	if in.Node != "" && in.Node != node {
		// 一个节点的地址不替另一个节点说话：端点与节点一一绑定。
		return nil, runtime.CapabilitySnapshot{Node: node}, ep,
			endpointErr("endpoint for node %q can't be used for node %q", in.Node, node)
	}
	in.Node = node
	ep, err := SelectEndpoint(in)
	if err != nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, ep, err
	}
	if err := ep.CheckNode(node); err != nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, ep, err
	}
	if conn == nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, ep,
			endpointErr("dial %s: no connector was injected", ep.Address)
	}
	tr, err := conn.Connect(ctx, ep)
	if err != nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, ep,
			&runtime.Error{Kind: runtime.ErrUnreachable, Message: "connect " + ep.Address, Cause: err}
	}
	if tr == nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, ep,
			endpointErr("connect %s: connector returned no transport", ep.Address)
	}
	client, snap, err := Dial(ctx, node, tr)
	return client, snap, ep, err
}
