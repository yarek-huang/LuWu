package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// nodeRun 是一次 run() 的现场：退出码与两条管道上的输出。
type nodeRun struct {
	code   int
	stdout string
	stderr string
}

// runNode 在测试里直接跑 run()：不起进程、不碰网络、不读真实 stdin/stdout。
func runNode(t *testing.T, args []string, stdin string) nodeRun {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &errOut)
	return nodeRun{code: code, stdout: out.String(), stderr: errOut.String()}
}

// response 把 stdout 按协议读回来：它必须正好是一个 JSON 文档写成的一行。
// 判定不看退出码，只看中央真正会读到的那份文档。
func (r nodeRun) response(t *testing.T) nodeagent.Response {
	t.Helper()
	if !strings.HasSuffix(r.stdout, "\n") {
		t.Fatalf("响应没有以换行收尾: %q", r.stdout)
	}
	if lines := strings.Count(strings.TrimSuffix(r.stdout, "\n"), "\n"); lines != 0 {
		t.Fatalf("stdout 上有 %d 个换行，响应应当只有一行: %q", lines+1, r.stdout)
	}
	resp, err := nodeagent.ReadResponse(strings.NewReader(r.stdout))
	if err != nil {
		t.Fatalf("stdout 不是一份合法的响应: %v\n%s", err, r.stdout)
	}
	return resp
}

// TestBusinessFailuresExitZeroWithADecodableResponse：业务上的拒绝写在响应里，
// 退出码仍然是 0——SSH 层把非零退出当成"命令没跑成"，那会把一份已经写好的响应
// 连同里面的原因码一起丢掉。
func TestBusinessFailuresExitZeroWithADecodableResponse(t *testing.T) {
	cases := []struct {
		name string
		req  string
		code string
	}{
		{"不认识的 action", `{"action":"不认识的"}` + "\n", nodeagent.CodeUnknownAction},
		{"安装没有摘要", `{"action":"install","package":"hc","version":"0.1.23"}` + "\n", nodeagent.CodeDigestMissing},
		{"prepare 的允许根是相对路径",
			`{"action":"prepare","prepare":{"allowed_root":"srv/luwu"}}` + "\n", nodeagent.CodeBadRequest},
		{"没写 action", `{}` + "\n", nodeagent.CodeUnknownAction},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runNode(t, nil, tc.req)
			if got.code != 0 {
				t.Fatalf("业务拒绝的退出码 = %d，期望 0（stderr: %s）", got.code, got.stderr)
			}
			resp := got.response(t)
			if resp.Code != tc.code {
				t.Fatalf("原因码 = %q，期望 %q（%s）", resp.Code, tc.code, resp.Error)
			}
			if resp.Error == "" {
				t.Fatalf("原因码 %s 没有带上给人读的说明", tc.code)
			}
			if resp.AgentVersion != nodeagent.AgentVersion {
				t.Fatalf("代理版本 = %q，期望 %q", resp.AgentVersion, nodeagent.AgentVersion)
			}
		})
	}
}

// TestProtocolFailuresExitNonZero：连请求都没读成时，这一趟交换没有完成。
// 响应照样写出去（好让中央按同一份协议解它），但退出码说清"这不是一个被处理过的
// 请求"。
func TestProtocolFailuresExitNonZero(t *testing.T) {
	cases := []struct {
		name string
		in   string
		code string
	}{
		{"stdin 上一个字节都没有", "", "no-request"},
		{"只有一个换行", "\n", "no-request"},
		{"那一行不是 JSON", "这不是 JSON\n", nodeagent.CodeBadRequest},
		{"一行里有两个 JSON 文档",
			`{"action":"inventory"}{"action":"inventory"}` + "\n", nodeagent.CodeBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runNode(t, nil, tc.in)
			if got.code == 0 {
				t.Fatalf("没读成请求却报了成功（stdout: %s）", got.stdout)
			}
			// 退出码非零，但 stdout 上仍然有一份能解的 JSON：中央两条路都用得上。
			resp := got.response(t)
			if resp.Code != tc.code {
				t.Fatalf("原因码 = %q，期望 %q（%s）", resp.Code, tc.code, resp.Error)
			}
			if resp.Error == "" {
				t.Fatalf("原因码 %s 没有带上给人读的说明", tc.code)
			}
		})
	}
}

// brokenWriter 是写不出去的 stdout：响应写不成时，退出码必须非零。
type brokenWriter struct{}

func (brokenWriter) Write(p []byte) (int, error) { return 0, errors.New("写不了") }

func TestWriteFailureExitsNonZero(t *testing.T) {
	var errOut bytes.Buffer
	code := run(nil, strings.NewReader(`{"action":"not-an-action"}`+"\n"), brokenWriter{}, &errOut)
	if code == 0 {
		t.Fatalf("响应没写出去却报了成功")
	}
	if errOut.Len() == 0 {
		t.Fatalf("响应写失败时没有在 stderr 上说清")
	}
}

// TestVersionFlagReportsAgentVersion：--version 只报版本，不读 stdin、不写响应。
func TestVersionFlagReportsAgentVersion(t *testing.T) {
	for _, arg := range []string{"--version", "-version", "version"} {
		got := runNode(t, []string{arg}, "")
		if got.code != 0 {
			t.Fatalf("%s 的退出码 = %d，期望 0（stderr: %s）", arg, got.code, got.stderr)
		}
		if strings.TrimSpace(got.stdout) != nodeagent.AgentVersion {
			t.Fatalf("%s 报的版本 = %q，期望 %q", arg, got.stdout, nodeagent.AgentVersion)
		}
	}
}

// TestUnknownArgIsRefusedWithoutGuessing：不认识的参数不猜它的意思，也不冒充
// 一次请求交换。
func TestUnknownArgIsRefusedWithoutGuessing(t *testing.T) {
	got := runNode(t, []string{"--not-a-flag"}, `{"action":"inventory"}`+"\n")
	if got.code == 0 {
		t.Fatalf("不认识的参数却报了成功")
	}
	if got.stdout != "" {
		t.Fatalf("不认识的参数仍然写了响应: %q", got.stdout)
	}
	if !strings.Contains(got.stderr, "--not-a-flag") {
		t.Fatalf("stderr 没有说清是哪个参数: %q", got.stderr)
	}
}
