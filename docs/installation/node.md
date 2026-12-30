# 多机与节点接入

[手册目录](README.md) · [SSH 隧道](ssh.md) · [项目与仓库](../usage/project.md) · [Bot 与编码程序](../usage/bot.md)

**默认启动不会自动连接任何节点，但托管节点能力从 `v0.2.3` 起默认启用。** 节点要由你在节点页登记；登记后按下面两种方式之一接通。

| 接入方式 | 启动参数 | 适用场景 |
| --- | --- | --- |
| [中央托管](managed-nodes.md)（默认启用） | 不用加参数（托管目录默认 `<数据目录>/managed`）；也可 `--managed-nodes-dir DIR` 指定目录；`--disable-managed-nodes` 关闭 | 从中央准备 Linux 执行环境和仓库 |
| 手工静态接入 | `--runtime-config FILE` | 已配置好的 SSH 别名或本机 hc 端点 |

同时启用时，静态配置与托管节点使用不同的节点 ID 和连接引用。真实双机验收仍待完成。

受管软件包（`hc` / `git` / `codex`）不必手工拷进目录：节点页的「受管软件包」区块可以「从 URL 下载并校验」——填包架构、版本、HTTPS 地址与 SHA-256，服务端边下载边校验摘要，通过后才落盘并标记来源为「在线缓存」（`hc` 固定在 `0.1.23`）；手工预置的包来源显示「手工预置」。详见 [托管节点](managed-nodes.md)。

Docker 部署时，`--managed-nodes-dir` 填容器内的挂载路径（如 `/srv/luwu-managed`）：宿主上的托管目录要归容器用户 `10001:10001` 所有、目录 `0700`，无口令 SSH 私钥（`0600`）放在其中的 `keys/` 下，再把宿主目录挂进容器。宿主机准备命令与 `compose.yaml` 片段见[托管节点](managed-nodes.md)与 [Docker 部署](docker.md)。

## 1. 手工接入示例

以「Ubuntu 常开主机跑控制服务 + Mac 上操作」为例（也可以反过来，谁常开谁做服务主机）：

```
Mac 浏览器 / 桌面端
   │  同一来源的页面（SSH 隧道，见 ssh.md）
   ▼
Ubuntu 控制服务 luwu serve（数据只在 /var/lib/luwu 或 $HOME/luwu-data）
   │  ← --runtime-config：SSH hc connect 或本机 hc 端点
   ▼
执行节点：Git 副本 + hc + 编码 CLI（由你自行准备）
```

本例使用 `--runtime-config FILE`（见第 2 节）。无论哪种方式，服务都不会把宿主自动登记成节点。

## 2. 现在登记节点会发生什么

界面有「节点」页（登记节点、追加端点、发起检查、查看能力快照），走的就是下表这些接口。也可以直接走 API：每个动作都需要有效会话 Cookie、同源 `Origin`、`X-LuWu-CSRF`，写动作还要 `Idempotency-Key`。

| 动作 | 接口 |
| --- | --- |
| 手工登记节点（一次带上第一个入口） | `POST /api/v1/nodes`，字段 `display_name`、`allowed_root`、`os`、`connection_ref` |
| 追加连接入口 | `POST /api/v1/nodes/{id}/endpoints` |
| 记一次检查 | `POST /api/v1/nodes/{id}/checks`，`mode` 为 `probe` 或 `self_report` |
| 读能力快照 | `GET /api/v1/nodes/{id}/capabilities` |

约束（都来自源码校验）：

- `allowed_root` 必须是绝对路径，且不含 `.` 或 `..` 段。
- `os` 只接受 `linux`、`darwin`、`windows`、`unknown`（留空即 `unknown`）。
- `connection_ref` 不能为空、不超过 200 字符、不能含空白或控制字符。它是你自己起的连接引用（例如一个 SSH 别名），服务不会替你解析或连接它。

### probe 与 self_report 的区别

| 模式 | 结果 | 可信 |
| --- | --- | --- |
| `mode=probe` | 尝试问节点运行时要一份观测 | 只有这种能确认身份、能力与编码工具 |
| `mode=self_report` | 把你填的内容记下来 | **不可信**：只展示，永远不能当作证据，也不能代替 probe |

没有连接入口时，`mode=probe` 返回不可用。`self_report` 始终标为 `trusted: false`。配置完成后，`probe` 走 `connection_ref` 绑定的传输，身份不完整时结果仍是 `unknown`。

### 运行时配置 `--runtime-config FILE`

```json
{
  "connections": {
    "mac-mini": {"node": "<节点 ID>", "ssh": {"host": "mac-mini", "session": "work"}},
    "local-1": {"node": "<节点 ID>", "local": {"platform": "linux", "hc_socket": "/run/user/1000/herdr-core/default.sock"}}
  }
}
```

- 键是 `connection_ref`，与界面登记节点时填写的引用一致；`node` 是该入口绑定的节点 ID。
- `ssh.host` 是 `~/.ssh/config` 中已有的主机别名（服务不读该文件、不追加选项），`session` 对应 `hc connect --session`。
- `local` 字段沿用 hc 0.1.23 端点输入（`hc_socket`、`config_socket`、`session`、`home`、`xdg_runtime_dir`、`xdg_state_home`、`username`、`uid`、`run_user_dir`），全部显式给出，不读服务进程的环境变量；目前只实现 Unix 套接字，Windows 命名管道会被拒绝。
- 只拨显式绑定的引用；未绑定的节点在探测、终端与派发三处都不可达。配置缺失或非法时服务启动失败，不静默降级。

Docker 部署时把配置文件只读挂载进容器，并在 `command` 里加上 `--runtime-config /path/in/container.json`。

## 3. 终端与派发的现状

- 两种接入方式同时被关掉时（加了 `--disable-managed-nodes` 又没给 `--runtime-config`），`/api/v1/terminals/ws`、`/api/v1/terminal-sessions/*` 都返回 `503`（`TERMINAL_UNAVAILABLE`），派发接口同样 `503`。默认拒绝，而不是伪造一个终端。
- 接入后，终端源、节点探测、派发端口与停止动作（`StopPort`）经同一条节点连接工作；`luwu serve` 启动时会按接入的节点连接装配停止端口（`cmd/luwu` 的 `nodeStopPort`，经同一个连接池调用 `StopAndInspect` / `Interrupt`），没接入节点时停止请求如实返回 `pending`。节点身份未确认时终端仍不可写，已结束的记录不可交互。
- 节点观测会探测 `hc`、`git`、`codex`、`claude`、`pi` 与 `luwu-node` 是否可用及版本，并检查 `codex-login` / `codex-auth` / `claude-auth` / `pi-auth` 凭据文件是否存在（只看存在性与权限，不读内容）；页面「CLI 探测」按服务端返回的数组展示。
- 预检与派发仍需可信的节点观测与已确认的预检凭据。

## 4. 手工接入准备

采用静态接入时，先完成下列准备。

1. 节点上装好 Git、`hc`（固定版本）、以及计划使用的编码 CLI，并用自己的账号登录。凭据留在这个节点上，不要交出去。
2. 确认你能用 SSH 登录这台节点，主机指纹可信。同一个节点可能有多个 SSH 别名——多个别名可能指向同一台机器，登记时别重复建节点。
3. 想好允许访问的根目录（绝对路径），以及每个逻辑仓库在这台节点上的副本位置。
4. 服务主机与节点都各自准备本地磁盘空间；备份只包含控制服务的数据库与材料对象，**不包含**节点 Git 副本、SSH 私钥、`hc` 运行时、终端屏幕历史、编码 CLI 凭据。

## 5. 手工模式的边界

- 不安装、不更新节点上的 `hc` 或编码 CLI。
- 不读取、不改写你的 SSH 配置，不接手你的私钥。
- 不把 `self_report` 当成观测证据，不因为「填了内容」就认为节点就绪。
- 不用本地模拟或假终端掩盖未接入的状态。

## 6. 尚未验证

真实 SSH 连接、主机身份变化、`hc` 版本与接口、三款编码 CLI（Claude Code、Codex、Pi）的状态覆盖、断网与重启恢复，都还没有实机验收记录；只装到「服务能跑、两端能独立登录」不需要这些。
