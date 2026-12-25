# Alma 连接与终端设计在 LuWu 中的应用

核对日期 2026-12-25。参考 [yetone/alma 固定提交](https://github.com/yetone/alma/tree/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr) 的部分 Go 文件。上游许可为 MIT。本轮独立实现，只借鉴行为设计，未搬运源码、素材或引入 Alma 运行依赖。

## 已落地

| 上游场景 | LuWu 的处理 | 验证依据 |
| --- | --- | --- |
| [远端握手](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr/remote_client.go#L228-L265) 中传输已连通，主机却没有回应 | 已建立传输后，hc 握手最多等待 10 秒，调用者给出更短时限时从短。超时关闭传输，解除阻塞，通知等待中的请求。调用前已取消则不读写，传输仍归调用方。 | [握手与断线用例](../acceptance/34.md) |
| [屏幕订阅](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr/screen_feed.go#L56-L88) 区分首次等待和正常静默 | 从取票到收到终端附加确认共用 10 秒。确认后不再用这个计时器判断终端是否在线。失败后提示人工重连，禁止自动补发输入。 | [终端连接用例](../acceptance/35.md) |
| 远端客户端按连接代次处理失败 | 主动重连换连接 ID。旧票据、旧帧、旧渲染确认及迟到的接管与释放结果不改变新连接。每次重连从只读开始。 | [终端面板](../../web/src/terminal/TerminalPane.tsx) |

两处 10 秒分别属于不同操作，不能相加作为用户等待上限。数值是 LuWu 的初始工程选择，尚无真实网络数据。传输实现须保证关闭能解除阻塞。连接故障不能证明远端程序退出，禁止用它自动释放原分工或重发启动。固定协议仍为 hc v0.1.23。

## 真实节点接入时要核实的场景

- [路径探测](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr/remote_tunnel.go#L164-L201) 可帮助区分网络不通与服务无响应。#17 只测已授权入口，分开记录 SSH 建连、hc 握手、终端附加时长。地址能连通仍需核验节点和原进程。模拟主机休眠、隧道断开和恢复，确认没有重复启动。
- [活动记录](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr/activity.go#L164-L212) 和 [多机提醒](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/herdr/notifier.go#L288-L335) 提供跨节点汇总思路。#20 验证首次快照不会把历史事件当成刚发生的提醒，已读仍阻塞、解除后复发才生成新提醒。桌面系统通知未启用。
- [工作树保护](https://github.com/yetone/alma/blob/e5e84ba580b0196df01ff47992bf2cacbb267dd1/desktop-native/internal/app/hds_worktree.go#L176-L193) 提醒我们在 #19 核实未提交改动与重试。若工作树已建成但启动回执丢失，保留原目录和占用，核对后再由人决定新尝试。不得自动清理有改动的工作树。

## 验收边界

本轮证据限内存传输、模拟 WebSocket 与组件测试。后续在授权环境记录实际延迟、三平台终端行为，以及 Web 与 Electron 同时接管的服务端结果。没有引入上游中继、屏幕轮询、自动切换节点或新的权限通道。
