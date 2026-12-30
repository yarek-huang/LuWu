# 环境要求与下载核对

[手册目录](README.md) · [SSH 隧道](ssh.md) · [故障排查](../operations/troubleshooting.md)

下面每一条都按仓库源码核实；没有实测过的部分直接写明。当前的包是未签名构建，三平台实机安装和真实节点接入以发布说明为准。

## 1. 控制服务主机

| 项目 | 要求 | 依据 |
| --- | --- | --- |
| 系统与架构 | macOS arm64、macOS x86_64、Windows x64、Linux x64、Linux arm64 | 构建矩阵只产出这五种组合，没有 Windows ARM 包 |
| 运行时 | 不需要 Go、Node.js、数据库服务或图形桌面 | 单文件 Go 二进制，纯 Go SQLite（`CGO_ENABLED=0`），页面内嵌在二进制里 |
| 监听 | 本机回环 `127.0.0.1:7777`（可用 `--listen` 换端口），非回环地址直接报错退出 | `requireLoopback` 拒绝非回环监听 |
| 磁盘 | 本地磁盘。数据目录建为 0700，库与备份文件 0600 | 单实例锁是操作系统文件锁，一致性快照依赖本地文件系统；不要放在网络盘或云同步目录 |
| 时钟 | 系统时间要准。各凭据的有效期按毫秒比较 | 按需签发的引导凭据 30 分钟（首次安装的启动凭据一直到首次会话建立为止）、配对凭据 5 分钟、会话 720 小时（30 天）、空闲 168 小时（7 天）、WebSocket 票据 30 秒。会话时长可用 `--session-ttl` / `--idle-ttl` 或 `LUWU_SESSION_TTL` / `LUWU_IDLE_TTL` 调整 |
| 空间 | 备份前要求目标盘至少 3 × 数据库大小 + 1 MiB 空闲 | 备份的默认空间下限 |
| 单条材料 | 一个对象上限 4 MiB | blob 存储上限 |
| 远程访问 | 只能靠 SSH 本地端口转发，服务不提供内置远程登录，也不接受非回环监听 | 见 [SSH 隧道](ssh.md) |

最低操作系统版本没有在源码里声明，构建运行器是 `macos-26-intel`、`windows-2025`、`ubuntu-24.04`（镜像 arm64 用 `ubuntu-24.04-arm`）。解包后先执行 `./luwu version` 与 `./luwu help`，能跑再往下做。预编译包的版本输出是构建时的版本号（开发构建可能带 `-dev` 后缀，如 `0.2.5-dev`），来源以包名和 `SHA256SUMS` 为准。

## 2. 客户端

- **浏览器**：需要支持现代 JavaScript、WebSocket 和 Cookie 的浏览器。页面与 `/api/v1` 同源，不加载任何外部资源（CSP `default-src 'self'`），所以客户端不需要能上外网。会话 Cookie 是 `HttpOnly` + `SameSite=Strict`，浏览器必须允许本站 Cookie；从别的站点点进来时第一次请求不带 Cookie，页面会要求重新登录。
- **桌面端**：Electron 45 打包，只承载 `http://127.0.0.1:7777/` 根页面。它不启动服务、不连节点，也不能代替服务。见 [桌面客户端](desktop.md)。
- 两个客户端都只和本机回环地址说话。跨机访问先建隧道，再用同一套客户端。

## 3. 解压与校验工具

| 平台 | 解包 | 校验 |
| --- | --- | --- |
| macOS | `tar -xzf`、`unzip`（系统自带） | `shasum -a 256 --check --strict` |
| Linux | `tar -xzf`、`unzip` | `sha256sum --check --strict` |
| Windows | `Expand-Archive`（PowerShell 自带） | `Get-FileHash -Algorithm SHA256` |

服务机另外需要 `curl`（健康检查用）。桌面端不需要这些工具。

## 4. 下载与核对

1. 正式发布的版本在 [LuWu Releases](https://github.com/yarek-huang/LuWu/releases) 下载；要取最新构建，打开 [GitHub Actions](https://github.com/yarek-huang/LuWu/actions)，选一次成功的 **Build**，在页面底部 **Artifacts** 下载对应平台的包（产物保留 7 天）。`CI` 只做检查，不产出安装包。
2. 需要一次拿齐全部平台和 `SHA256SUMS` 时，下载同次运行的 `luwu-<版本>-bundle`。
3. 解开 GitHub 外层 ZIP。外层 ZIP 是 GitHub 的封装，摘要校验针对内层产物，不要拿内层文件的摘要去校验外层包。
4. 单个服务包的校验命令见 [macOS](server-macos.md) / [Windows](server-windows.md) / [Linux](server-linux.md)，桌面端见 [桌面客户端](desktop.md)。

校验和只能说明文件没被改坏，**不能代替开发者签名**：这些产物没有签名，也没有公证。

## 5. 明确不需要的东西

- 公网入口、域名、TLS 证书、反向代理。服务只监听回环，`Host` 只接受 `127.0.0.1`、`localhost`、`::1`，反向代理改写了 `Host` 会被 403 拒绝。
- 数据库服务、Go 工具链、Node.js。
- `hc`、Git、编码 CLI、SSH 私钥。服务默认启用托管节点，但不会自动连接任何节点：这些只在你要在节点上执行时才需要，安装到「服务跑起来并登录」这一步并不需要（见 [多机与节点接入](node.md)）。服务不读取你的 SSH 配置。

## 6. 尚未验证的部分

三平台实机安装、桌面端安装器在真实机器上的打开方式、真实节点与编码工具联调都应以发布说明与各安装页写的验证范围为准；以上要求来自源码和构建脚本。
