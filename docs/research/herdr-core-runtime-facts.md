# herdr-core 与编码 CLI：能力、版本和验证缺口

研究票：[核查 herdr-core 与编码 CLI 的能力及真实环境验证缺口](https://github.com/yarek-huang/LuWu/issues/2)。主地图：[个人版跨机交付：从产品目标到可实施方案](https://github.com/yarek-huang/LuWu/issues/1)。

调查日期：2026-12-23 UTC。本文只回答事实问题，不批准技术栈、状态模型、降级路线或发布标准。研究材料保存在 `research/herdr-core-runtime-facts` throwaway 分支，不开 PR，不合并。仓库基线为 `ac3a929bba7963adf4d48e0c628511b568e76f0137b26828e34b5b967109c392`。

## 1. 结论与证据等级

herdr-core 官方发行版提供本地与 SSH 远程终端、派发、查询、可变标签、带快照的事件订阅、二进制终端附加和丢失后的新 shell 恢复；这些接口足以说明存在可复用的运行时接入面，不能证明 LuWu 的真实跨机闭环已经通过。[H1–H6]

必须区分程序自报状态、终端/进程生命周期、连接可达性和人工验收。hc 只保存 OSC 7501 状态，不识别 CLI 品牌、不从屏幕猜测；未上报的状态为 null。`done` 不等于进程退出，退出码 0 也不等于任务通过验收。Claude Code / Codex 有各自官方事件接口，但本轮没有验证它们在 hc PTY 中会原生上报 OSC 7501，也没有验证事件到 hc 的桥接。[H1,H2,H7,C1,O1,O2]

| 等级 | 本文使用方式 | 不能据此声称 |
| --- | --- | --- |
| A：官方文档/源码/Schema | 引用固定发行标签；master 单独固定提交；CLI 在线文档标明调查日期 | 文档承诺已在本机或跨机实测通过 |
| B：本机可观察事实 | 工具存在性、版本输出、CLI 包元数据、运行 core 返回的 schema | 已登录、远端可达、有可用额度或 CLI 状态可用 |
| C：原产品说明书的概念验证记录 | 单独引用个人版 §10.5 的项目自述，本轮不重演 | 本轮重新验证、真实 SSH 或真实 Mac + Linux 通过 |
| D：真实设备验证缺口 | 列出尚待执行的实验与需收集的证据 | 已获得执行授权、已确定门槛或替代方案 |

## 2. 版本依据与漂移

- 官方标签 `v0.1.23` 指向 `d21484342a1431b018f41e753b328ad049983649`，提交时间为 2026-12-01T15:41:42Z。[H0]
- 调查时 master 为 `b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e`，2026-12-23T00:40:31Z；其 crate 版本仍为 0.1.23。[M0]
- 本机 `hc --version` 返回 `hc 0.1.23`。`hc schema` 返回 `info.version=0.1.23`，共 36 个方法。将返回值与官方 `v0.1.23/schema/hc.openrpc.json` 分别解析成 JSON 后，完整对象相等；这只证明 API 文档一致，不证明安装二进制的源码或供应链完全一致。[B1,H3]
- 上述本机 schema 以 Python `json.dumps(sort_keys=True,separators=(",",":"),ensure_ascii=False)` 规范化后 SHA-256 为 `64dc830148d567e07cf2504a17b13606c581aab9d9a7ed679e8ced203c4ac95f`。未发布实际终端、节点、环境或目录记录。
- 本机 schema 与 master schema 不等。master 多 13 个方法：`machine.access`、`machine.block`、`network.invite.cancel/create/list`、`network.leave`、`network.login.cancel/start/wait`、`network.relays`、`network.status`、`stream.check/open`；多个既有方法及 `AttachResult` 等类型也有变化。master 文档新增 SIZE_CONTROL 帧与协商，而 v0.1.23 帧表没有 kind 7。[H2,H3,M1,M2]
- 因而“版本号相同”不能替代 `hello.generation`、`hello.methods/features` 和实际 schema 核对。本轮没有调用远程 `hello`，也没有读取或暴露本机机器清单；远端版本和端到端 feature 支持均未知。
- GitHub `releases/latest` API 本次返回 404；这不表示项目没有发行版。已确认 Git 标签存在，官方 README 说明通过 `releases.herdr.dev` 安装/更新；本轮没有下载或安装发行包。[H0,H1,H5]

## 3. 发行版支持矩阵

下表“有”均指 v0.1.23 官方定义存在。除 schema 导出外，本轮未执行表中运行、终端或节点操作。[H2–H6]

| 能力 | 官方接口/语义 | 边界与仍需验证事项 |
| --- | --- | --- |
| 能力探测 | `hello`、`rpc.discover`；generation 1，API 状态 preview/0.x；OpenRPC 配合 JSON Schema | 兼容性约定是同一代扩展式增长；远端能力仍须握手核对，不能把 master 当发行版 |
| 节点接入 | `machine.add/list/connect/rename/rm`，CLI 有 `machine login/update` | SSH 登录、主机密钥、密码/二次验证由 SSH 处理；安装/更新会复制代码并重启远端 core。本轮均未执行 |
| 无 PTY 命令 | `machine.exec`，argv、cwd、env、超时、退出码；`file.read/write/edit` | 执行命令和文件编辑不是目录沙箱。`exec` 超时会结束程序及其启动的程序；与 `run/wait` 的等待超时不同 |
| 派发 | `terminal.run`，argv 或 shell line、cwd、on、labels、parent、keep；结果包含终端和首条消息发送情况 | `run --bg` 异步返回；模板启动需等待 readiness。没有原生业务 request_id/idempotency_key；超时不能当作“未启动”重新派发 |
| 重复保护相关 | live name 唯一；`spawn_pending` 保留初次启动占位；core 重启会核对 holder | 名称冲突和启动占位不等于 LuWu 请求的持久幂等保证。请求与终端身份的恢复规则留给后续决策 |
| 查询 | `terminal.list/get/read`；CLI `ls --all` 可含结束记录 | `state` 是 live/finished，独立于 `status`。`read` 是屏幕与历史，不是可信结构化任务报告 |
| 标签关联 | `terminal.run.labels`、`terminal.label`、list/events 标签过滤；CLI 多个过滤条件均须满足 | 标签可由同账户客户端改写。只能作检索线索，不能承担授权、费用或清理归属的信任根 |
| 事件 | `events.subscribe` 初始快照及 seq；created/lost/restarted/keep/finished/removed/status/turn/title/labels/size/foreground | 15 秒心跳；落后时 `missed` 给新快照；seq 随 core 进程重启归零，不是持久日志游标。重连需重新订阅/取快照 |
| 远端事件 | 本地 core 汇总已添加机器，以节点限定地址转发；重连可再次发 created 替换整条记录、removed 删除记录 | 不应把 created 一律当新 Run；当前终端快照不保证补回离线期间全部状态历史 |
| 输入/等待 | `terminal.send/keys/interrupt/wait`；send 可带 `if=idle/working`，`--force` 可向 blocked 程序输入 | 正常 send 尊重未完成草稿和 blocked；这些不是权限边界。wait 结束不保证业务成功；run/wait 超时通常留下仍运行程序 |
| 终端附加 | `terminal.attach` 必须 framed mode，支持 observe；首屏后跟原始输出，输入为 DATA，尺寸/焦点有独立帧 | observe 不输入/不改尺寸。需要客户端实现分帧、credit、尺寸、CLOSE 和能力协商，不是直接接一个文本 WebSocket |
| 流量控制 | 帧头 channel u32 LE、kind u8、len u32 LE；单帧 payload ≤16 MiB；初始 credit 256 KiB；落后超过 4 MiB 用新屏重绘 | 不保证所有原始输出无损留存；性能、中文宽字符、输入和慢链路仍需实测 |
| core 重启/升级 | holder 拥有终端，官方说明 core restart/update 可保留正在运行的程序 | 未测实际 holder 存活、屏幕精度与平台恢复；`screen=inexact` 可表示崩溃后的历史不全 |
| 丢失程序恢复 | `run --keep` / `terminal.keep`：等待新 shell；lost 关闭旧附加流，restarted 后重新 attach | v0.1.23 文档明确不重跑原命令；正常退出和显式 kill 仍为终态。终端记录存活不等于编码进程存活 |
| 文档存储 | `doc.get/set` 使用 version 做条件写入，冲突报 conflict；单值 ≤1 MiB | opaque JSON，非 LuWu 状态模型或事务数据库。doc 事件不带值，重连/missed 后需重新读取；不为本项目选型作决定 |

### 事件与恢复的必要语义

`finished` 前状态会先被清空；应区分“曾上报”“最后观测状态”“最终进程结果”。`status` 事件包含 `status/records/reported/status_ms`，根状态离开 working 会增加 turn，不应把任意 turn 增量解释为成功。[H2,H7]

`spawn_pending` 的原程序可能已经启动，官方明确不凭猜测清掉 claim 或再启动。SSH 失联也不意味着远端程序停止。官方说明已添加机器会重试连接，认证失败进入 needs_login 并按 2、5、10 分钟重试；恢复连接后重新附加。Linux 注销存活取决于 systemd/logind lingering 等条件，相关字段为 unknown/null 时不能当通过；注销存活也不等于重启机器后进程存活。[H2,H4]

master 的 run/keep 参数文案提到 OSC 7577 resume command，而发行标签文档明确新 shell、不重跑原命令。master 存在私有 per-PTY resume 状态和启动实现；这不是已证实的 Claude/Codex 跨机上下文迁移，更不是本机 v0.1.23 的兼容性承诺。本轮不依赖该开发中能力。[H2,M2,M3]

## 4. 安全边界

以下是上游声明的边界，不是本轮进行过的隔离或入侵测试。[H5]

- core 以其 OS 账户权限运行。连接原始 API 的客户端能运行程序、读写文件和控制终端；无独立 API 密码或逐客户端授权。Unix 本地 socket 的目录权限、Windows pipe 的账户/SYSTEM 规则决定接入边界。
- Unix 新建 state/socket 目录使用 0700，不修复已有目录权限。其他同账户进程属于信任边界。HC_SESSION 只分离状态与终端，config/templates 仍可共享，不构成安全隔离。
- SSH 承担认证、主机密钥和加密；自定义连接命令自行承担传输信任。core 不额外认证远程用户。添加机器等于给本地客户端该远端 hc 账户的命令、文件和终端访问权。
- templates、角色提示词、blocked 状态和标签都不是沙箱或权限代理。Git worktree 只分离工作目录，也不能隔离同账户凭据。[H5,P1 §9.2/10.4]
- state、日志、屏幕与终端历史可能含秘密，core 不加密这些状态。forget/rm machine 只移除本地连接，不停止远端程序或清除远端状态。
- 发布下载以 HTTPS 与 manifest 内 SHA-256 校验为基础；manifest 无独立签名密钥验证，Windows 签名依发布工作流配置而定。master 另有 macOS bundle 签名检查说明，应与发行版安全文档分别阅读；本轮没有执行更新或核验本机二进制签名。[H5,M4]
- 浏览器桥接、CSRF/来源与 WebSocket 检查、结构化命令范围、用户同意及 OS 隔离是 LuWu 仍需设计/验证的控制面责任，不能由 core 的存在替代。[P1 §10.4,P2 §8–9]

## 5. Claude Code 与 Codex 状态依据

本节区分“官方提供可观测事件”与“hc 能直接收到 OSC 7501”。后者本轮未验证。在线文档可能晚于本机安装版本；不能把在线新增事件无条件归入本机版本。

### 5.1 Claude Code

官方 hooks 文档提供 UserPromptSubmit（处理前）、PermissionRequest（需要工具权限决定）、Notification（含 permission_prompt、idle_prompt 等类型）、PostToolUseFailure（一次工具失败）、Stop（结束响应）、StopFailure（API 错误结束 turn）、SessionEnd（会话终止）。输入字段含 session_id、hook_event_name，部分事件另有 tool_name/tool_use_id、notification_type、stop_hook_active 等关联数据。[C1]

这些可作为适配器的原始事实来源，不能直接视作现成的 hc 状态桥。PermissionRequest 是某次权限决定点；Notification 的等待提示不保证覆盖全部提问/登录等待。单次工具失败可能被 Agent 自行修复，不应直接当整个 Run 失败。Stop 表示一轮响应结束，不是程序退出或任务验收。Stop hook 还可要求继续，须避免将早期事件固化为最终成功。[C1]

本机只读包元数据显示 `@anthropic-ai/claude-code 2.1.295`，没有运行 Claude Code。官方 hooks 文档本次包含明确晚于本机版本的字段/条件（例如某些功能要求 2.1.314 或 Azure 的 cloud_credential_error 要求 2.1.317）；因此本文只确认存在这些官方接口描述，不宣称本机覆盖完整在线 hooks 集。CLI 的 resume 需要可取得的会话历史；恢复新进程与继续原 PTY 是不同能力。[B2,C1]

### 5.2 Codex

官方 non-interactive 文档：`codex exec --json` 的 stdout 为 JSONL，事件包括 thread.started、turn.started、turn.completed、turn.failed、item.* 和 error。thread_id 可关联会话；item 事件记录工具/命令项，turn.completed 可带 usage。它是非交互执行的事件接口，不能据此认定交互 TUI 屏幕或 hc 状态自动结构化。exec resume 可指明会话 ID；恢复历史不保证正在运行的 OS 进程或任意跨机环境自动迁移。[O1]

官方 app-server 提供 thread/start、thread/resume、turn/start、turn/interrupt，以及 turn/started、turn/completed、item/started/completed 等通知和权限/用户输入请求。它提供另一种结构化接入面，但与“直接运行 Codex TUI 并人工附加”是不同的集成方式；本研究不替后续票选择二者。[O2]

固定的 rust-v0.107.0 README 已明确：turn/started 的状态为 inProgress；turn/completed 的最终状态为 completed、interrupted 或 failed，失败带 error。具体权限请求名为 item/commandExecution/requestApproval 与 item/fileChange/requestApproval；用户输入请求段落使用 item/tool/requestUserInput，且声明实验性能力。中断请求成功返回空对象不代表清理完成，须等待 turn/completed。commandExecution 的 exitCode 是所执行命令的结果，不是 Codex 进程退出码，也不是任务验收结论。[O3]

本机只读包元数据为 `@openai/codex 0.107.0`，没有启动 Codex。对应官方标签 `rust-v0.107.0` 提交为 `19f8797c0f62abecb347e817aac36d18c5fc554e`（2026-03-02T17:17:13Z）。对于本机版本，应优先用该标签 README/协议定义复核；在线文档中的实验性接口不能直接视为本机支持。[B2,O3]

### 5.3 尚不能下的结论

- 未证实两类 CLI 在当前安装版本、当前启动方式下原生输出 OSC 7501；也不能仅因官方没提到便断言绝不支持。
- 未安装或更改 hooks/notify/插件配置，未查看私人对话/运行日志；桥接是否存在、是否向正确 PTY 发送、事件是否丢失或串会话均未知。
- 没有模型调用、费用、真实 permission dialog、问答等待、限流、认证过期或失败恢复的实测。
- 未确定状态归一化模型；至少需为“未上报/连接过期/丢失后新 shell”保留事实，而非擅自映射为 idle/done。

## 6. 本机只读观察

探测仅检查命令存在性、无任务的版本输出，以及从 claude/codex 已解析可执行文件附近读取匹配包名的 package.json 版本；不列出解析后的私人路径。不读取 SSH 配置、主机别名、凭据、登录状态、机器列表或用户目录清单。

| 项目 | 结果 | 证据限制 |
| --- | --- | --- |
| 系统 | macOS 26.7 / Darwin / arm64 | 不构成 Linux 环境 |
| hc | 存在；`hc 0.1.23`；schema 与 v0.1.23 完整相等 | schema 查询不是终端运行/恢复测试 |
| Git | 2.50.1（Apple Git-155） | 未测试另一个仓库或远端权限 |
| SSH | OpenSSH_10.3p1 / LibreSSL 3.3.6 | 只执行 `ssh -V`，未发起 SSH 连接 |
| gh | 2.103.3（2026-10-26） | 本票认领与公开来源读取可用；研究发布另记于票 |
| Claude Code | PATH 存在；包版本 2.1.295 | 未执行 CLI，包版本不等于已验证实际运行能力 |
| Codex | PATH 存在；包版本 0.107.0 | 同上 |
| Node / npm | v22.23.4 / 10.9.4 | 未安装依赖 |
| Python | 3.9.6 | 用于内存中解析与比较公开 schema |
| cargo / rustc / tmux | 当前 PATH 未发现 | 不代表系统其他位置绝不存在；不代表 hc 必须依赖 tmux |

**探测副作用限制：** `hc schema` 的官方实现通过 rpc.discover 访问 core，调用路径使用 connect_or_start，并非纯静态二进制转储。[H8] 本轮未记录查询前 core 的进程基线，不能证明 daemon 原本已运行，也不能保证该命令没有触发按需启动或内部状态维护。未显式执行 server start/restart/stop/update，未创建终端或编码任务，未修改配置文件。后续若要求严格零 daemon 启动，应只读取公开 schema，并以 require-existing 的传输另作设计，不能假定 `hc schema` 完全无副作用。

## 7. 原说明书概念验证与本轮的区别

个人版 §10.5 记录：macOS hc 0.1.23、两个临时目录的隔离实例、用本机管道/hc connect 模拟第二节点；三个短时程序带项目/仓库/任务标签；导出 OpenRPC、得到节点限定终端地址、按标签筛出目标程序、模拟 working → blocked → done、观察未上报状态为 null 及退出后状态清空。[P1]

这些是**原文档自述的概念验证结果**。仓库只有文档，本轮未找到并重新执行该试验的独立脚本/日志；没有把它提升为本轮亲测。两个本机实例不验证 SSH 认证/主机密钥、真实丢包、Linux 注销行为、跨 OS PTY、CLI 真实状态、浏览器终端性能或服务数据库恢复。多人版 §11 也明确是待执行验收设计，不是已完成的多人安全验证。[P1,P2]

## 8. 下一张技术门槛票的实机试验清单

以下是需协商的试验与证据输入，不是本研究替用户批准的门槛。共同前置条件：一台真实 Mac 与一台真实 Linux、用户指定并授权的 SSH 通道、两个测试仓库/副本、两个 Bot、明确允许的 CLI 与费用上限；不得把本机双实例当跨机替代。先使用无模型成本的探针程序验证运行时，真实 CLI 测试另行取得执行授权。

| 试验 | 建议收集的可观察证据 | 当前状态 |
| --- | --- | --- |
| 版本/能力握手 | 两端 OS/架构、hc 安装与运行版本、generation、methods/features、schema 摘要；固定 CLI 版本和启动模式 | 只有本机版本/schema；远端未知 |
| SSH 信任与登录 | 用户确认主机密钥的连接、登录失败/过期如何显示、非交互 stdout 无杂字节、Linux 注销存活字段及实际注销后的进程核对 | 未连接真实远端 |
| 两仓两 Bot 派发 | 启动与返回地址、固定请求 ID 与 Run 的关联、标签检索、错误 cwd/不可达的结果、响应丢失与 spawn_pending 后不会重复启动的核对记录 | 未派发 |
| 两类 CLI 的状态 | 各自正常处理/一轮结束/问题等待/权限等待/认证或 API 错误/工具失败/中断/进程退出；同时采集官方事件、hc 状态和人工实际画面，注明缺失类别 | 未启动 CLI |
| 中文交互终端 | 中文输入法、宽字符/emoji、粘贴、Ctrl+C、resize、observe 与可写附加切换、草稿保护；输入内容与实际程序接收一致 | 未附加 |
| 事件漏收与重连 | 心跳、missed、新快照、seq 跨重启、label 进出过滤、远端 created 替换；不能把历史状态误当当前状态 | 未订阅事件流 |
| 断网/重连 | 在启动响应前后和工作中断链，复网先查远端既有进程；不误报成功、不重复计费派发；原程序存活则重新附加 | 未断链 |
| core/控制服务重启 | 区分 holder 仍活、holder 丢失、normal exit、keep 新 shell；核对状态、屏幕精度和进程身份；新 shell 不误当旧 CLI 正在继续 | 未重启服务 |
| 高输出/慢消费者 | 多终端并发、超过流窗口、repaint、事件延迟、内存和交互响应；具体性能预算由门槛票确定 | 未做性能测试 |
| Git 与证据闭环 | 保护既有脏目录、独立工作树、两个候选提交、局部返工、旧联测证据失效、新证据与人工验收 | 产品未实现，未验证 |
| 安全接入边界 | 后续控制服务拒绝任意原始 RPC/越界路径/未授权 WebSocket；测试素材不含真实秘密，日志导出脱敏 | 仅上游安全文档，未做产品隔离测试 |

建议下一票：[确定 herdr-core 技术门槛与失败后的替代路线](https://github.com/yarek-huang/LuWu/issues/3)。应由用户决定首批固定版本、哪些缺失可接受降级、哪些需暂停或换路线、实机执行预算与通过标准。本轮不关闭该 grilling 票，也不选 Go/SQLite/React/xterm.js 或替代运行时。

## 9. 来源索引与复核方法

### herdr-core 固定发行版

- [H0：v0.1.23 标签](https://github.com/herdrdev/herdr-core/tree/v0.1.23)；[提交与时间](https://github.com/herdrdev/herdr-core/commit/d21484342a1431b018f41e753b328ad049983649)。
- [H1：README](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/README.md)。
- [H2：API、帧、事件、恢复和状态](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/schema/README.md)。
- [H3：OpenRPC Schema](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/schema/hc.openrpc.json)。
- [H4：机器、SSH、重连和 Linux 注销](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/docs/machines.md)。
- [H5：安全与更新边界](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/docs/security.md)。
- [H6：命令参考](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/docs/commands.md)；[模板 readiness 与无状态程序](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/docs/templates.md)。
- [H7：状态字段、turn 与清空逻辑](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/crates/herdr-core/src/status.rs)。
- [H8：CLI schema 调用路径](https://github.com/herdrdev/herdr-core/blob/d21484342a1431b018f41e753b328ad049983649/crates/herdr-core/src/cli.rs)。

### master 开发快照：不能混同发行版

- [M0：固定提交](https://github.com/herdrdev/herdr-core/commit/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e)；[crate 版本](https://github.com/herdrdev/herdr-core/blob/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e/crates/herdr-core/Cargo.toml)。
- [M1：API 文档、含 SIZE_CONTROL](https://github.com/herdrdev/herdr-core/blob/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e/schema/README.md)。
- [M2：扩展后的 Schema](https://github.com/herdrdev/herdr-core/blob/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e/schema/hc.openrpc.json)。
- [M3：私有 resume 实现](https://github.com/herdrdev/herdr-core/blob/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e/crates/herdr-core/src/resume.rs)。
- [M4：master 安全说明](https://github.com/herdrdev/herdr-core/blob/b7a5ad18f4c96ed49d1242d7aa43dc07abfde70e/docs/security.md)。

### 编码 CLI 官方来源

- [C1：Claude Code hooks 官方参考](https://code.claude.com/docs/en/hooks.md)，在线文档，2026-12-23 读取；不是固定安装版本的证明。
- [O1：Codex 非交互与 JSONL](https://developers.openai.com/codex/noninteractive.md)，在线文档，同日读取。
- [O2：Codex App Server](https://developers.openai.com/codex/app-server.md)，在线文档，同日读取；含实验性 API。
- [O3：本机包版本对应的 rust-v0.107.0 app-server README](https://github.com/openai/codex/blob/19f8797c0f62abecb347e817aac36d18c5fc554e/codex-rs/app-server/README.md)。

### 项目依据与本机记录

- [P1：个人版说明书 v1.0](../Project-first-多机多仓AI编程编排平台-产品说明书-v1.0.md)，重点 §9.2–9.3、§10.1–10.5、§12。
- [P2：多人协作版说明书 v1.0](../Project-first-多机多仓AI编程编排平台-多人协作版产品说明书-v1.0.md)，重点 §8–9、§11。
- B1/B2 为本轮工具结果，在第 2、6 节记录脱敏事实；不包含机器清单、私人路径、会话记录或凭据。公开源码经 `gh api repos/<owner>/<repo>/contents/<path>?ref=<commit>` 读取；大 JSON 在单个 Python 进程内解码比较，避免终端输出截断影响结果。

## 10. 未决事项

事实调查可以关闭，实机技术门槛尚未通过。未知项包括：真实 Linux/SSH 可用性与生命周期、两类 CLI 实际状态覆盖和 OSC 桥接、原生会话恢复适用范围、终端体验与吞吐、幂等派发与控制服务恢复、后续产品的授权/目录/证据边界。所有接受/拒绝这些风险的决定仍属于地图中后续 HITL 票。
