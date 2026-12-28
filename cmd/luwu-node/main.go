// Command luwu-node 是节点侧的一次性执行代理：读一个请求，给出一个响应，退出。
//
// 它不驻留、不监听端口、不反过来连中央，也不在两次调用之间记住任何东西。中央
// 通过 SSH 用固定 argv 起它一次，把一行 JSON 请求写在 stdin 上（需要负载的动作
// 再在那一行之后把原始字节写到 EOF），读回 stdout 上的一个 JSON 响应。协议的
// 全部内容在 internal/nodeagent 里：这个文件只接管道与退出码。
//
//	luwu-node                     读 stdin 上的一个请求，写一个响应到 stdout
//	luwu-node --version           只报告版本
//
// 交叉编译到节点上（静态、单文件、无 cgo）：
//
//	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o luwu-node ./cmd/luwu-node
//	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o luwu-node ./cmd/luwu-node
//
// 退出码只有两种，含义固定：
//
//	0  这一趟交换完成了：stdout 上有一个完整的 JSON 响应。业务上的失败（拒绝、
//	   摘要不符、路径越界……）就写在这个响应里，退出码仍然是 0——退出码不承载
//	   业务结论。SSH 层把非零退出当成"命令没跑成"，那会把一份已经写好的响应
//	   连同里面的原因码一起丢掉；所以只有连响应都没写成的失败才让它非零。
//	1  这一趟交换没完成：连请求都没读成（stdin 上没有请求行或那一行不是 JSON），
//	   或者响应写不出去。前一种情形仍然尽量在 stdout 上写一个同样的 JSON 文档，
//	   好让中央按同一份协议解析，但退出码说清"这不是一个被处理过的请求"。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// 一次调用的自我时限。中央那边有它自己的 SSH 时限；这里再兜一层，是为了让一个
// 卡在某个子进程上的代理自己结束，而不是留在节点上占着进程。
const callTimeout = 10 * time.Minute

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run 是 main 的全部：参数、标准输入、标准输出、标准错误都给进来，于是它是可以
// 在测试里直接跑的（测试不起进程，也不碰网络）。
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	for _, arg := range args {
		switch arg {
		case "--version", "-version", "version":
			fmt.Fprintln(stdout, nodeagent.AgentVersion)
			return 0
		default:
			// 不认识参数就什么都不做：一个请求在 stdin 上等着的可能性，比一个
			// 记错的开关更值得认真对待——但也不猜它的意思。
			fmt.Fprintf(stderr, "luwu-node: 不认识的参数 %q；用法：luwu-node 或 luwu-node --version\n", arg)
			return 1
		}
	}

	req, payload, err := nodeagent.ReadRequest(stdin)
	if err != nil {
		// 连请求都没读成：仍然写一个 JSON 文档，让中央按同一份协议解它。退出码
		// 仍然非零——这一趟没有回答任何请求，和"回答了一个拒绝"不是一回事。
		writeErr(stdout, nodeReadCode(err), err.Error())
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	node := nodeagent.Node{}
	resp := node.Handle(ctx, req, payload)
	if err := nodeagent.WriteResponse(stdout, resp); err != nil {
		fmt.Fprintf(stderr, "luwu-node: 写不了响应: %v\n", err)
		return 1
	}
	// 业务失败已经在响应里了（Response.Error/Code）：退出码为 0，于是这份响应
	// 会被完整地送到中央。判定由响应给出，不由退出码给出。
	return 0
}

// nodeReadCode 把"请求没读成"分成两种：没有请求行，与那一行不是 JSON。
func nodeReadCode(err error) string {
	if errors.Is(err, nodeagent.ErrNoRequest) {
		return "no-request"
	}
	return nodeagent.CodeBadRequest
}

// writeErr 在协议之外的最后一种失败里也写一个响应形状的 JSON 文档：中央拿到它，
// 就能和正常响应走同一条解析路径。
func writeErr(stdout io.Writer, code, message string) {
	resp := nodeagent.Response{
		Error:        strings.TrimSpace(code + ": " + message),
		Code:         code,
		AgentVersion: nodeagent.AgentVersion,
	}
	_ = nodeagent.WriteResponse(stdout, resp)
}
