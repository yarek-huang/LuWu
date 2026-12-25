# Alma Electron 实现与 LuWu 个人版的兼容边界

本次对照 [Alma 源码版本](https://github.com/yetone/alma/tree/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron) 和 [hc v0.1.23 固定提交](https://github.com/herdrdev/herdr-core/tree/d21484342a1431b018f41e753b328ad049983649)。LuWu 以 Go 独立实现，使用合成回归数据。上游许可全文见文末。

| 参考位置 | 选择和限制 | 本次验证 |
| --- | --- | --- |
| [core-client.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr/core-client.ts) | 传入目标节点已获授权的配置值，依优先级选择端点。显式地址有误即失败，不尝试其他账户、会话或邻近管道。只有成功协商才切帧，保留缓冲区内首帧。 | [三平台端点与协议](../acceptance/36.md) |
| [tunnel.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr-remote/tunnel.ts) 与 [index.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr-remote/index.ts) | 上游用直连和中继。LuWu 借鉴失联与重建边界，用独立的 OpenSSH 标准输入输出承载 `hc connect`。不分配本地监听端口，区别于浏览器访问控制服务的 SSH 端口转发。仅在只读建连阶段有限重试。 | [SSH 适配器](../acceptance/37.md) |
| [core-machine.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr/core-machine.ts)、[core-status.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr/core-status.ts) 与同目录的三种 session 实现 | 将进程观测、会话归属和对话轮次分开。优先使用程序自报。只在授权样本与明确实例匹配时补充展示，不影响写权、交付、取消或重新派发。 | [三种 CLI 观测](../acceptance/38.md) |
| [worktree.ts](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr/worktree.ts) 与 [固定样本测试](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/electron/herdr/worktree.golden.test.ts) | 限制继承的 Git 环境，检查分支组件、仓库顶层、未提交条目变化。授权按规范路径精确比较，冲突检测采取保守规则。 | [工作树保护](../acceptance/39.md) |

## 实测前的限制

本轮不接入真实机器。未启用控制服务到 SSH 的默认连接，不扫描机器配置或会话文件。#17 仍需分别核对 Unix 套接字权限、原生 Windows 管道 ACL、SSH 退出与回收、三种工具的实际文件格式以及进程替换。未能核实原进程时保留未知状态，绝不根据会话文件或断线自行重派。

## Alma 原始授权

[上游 LICENSE](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/LICENSE)

```text
MIT License

Copyright (c) 2025-2026 yetone

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
