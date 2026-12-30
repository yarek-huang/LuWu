# LuWu 个人版 0.2.5 安装与运维手册

首次试用建议先让浏览器显示收件箱，再加桌面端。这样可以分别确认服务、网络和客户端是否正常。当前产物是未签名构建，实机安装与真实节点派发以发布说明和各页「还没验证的部分」为准。

## 离线阅读

若外层 ZIP 中有 `luwu-guide-0.2.5.tar.gz`，在空目录中运行 `tar -xzf luwu-guide-0.2.5.tar.gz`，用 Markdown 阅读器打开 `docs/installation/README.md`。请保留整个 `docs` 目录，便于跳转；交互流程泳道图是 HTML 页面，用浏览器打开 `docs/usage/interaction-swimlane.html`（无外链，离线可用）。旧构建没有手册时可直接阅读仓库在线版。

## 选包

成熟版本直接到 [LuWu Releases](https://github.com/yarek-huang/LuWu/releases) 下载发布附件；想取最新构建，登录 GitHub 打开 [LuWu Actions](https://github.com/yarek-huang/LuWu/actions)，在成功的 **Build** 页面底部找 **Artifacts**，核对分支、提交和构建日期。下载后先解压 GitHub 外层 ZIP。构建产物通常保留 7 天，过期后需要重新构建。`CI` 只做检查，不产生安装包。

| 主机 | 平台包 | 其中的控制服务 | 桌面端任选一种 |
| --- | --- | --- | --- |
| Ubuntu 等 Linux，Intel / AMD 64 位 | `luwu-linux-x64` | `luwu-0.2.5-linux-amd64.tar.gz` | AppImage、DEB |
| Linux，ARM64 | `luwu-linux-arm64` | `luwu-0.2.5-linux-arm64.tar.gz` | AppImage、DEB |
| Ubuntu 等 Linux，用 Docker 运行 | `docker-luwu-0.2.5` | 镜像归档 `luwu-0.2.5-docker-amd64.tar.gz`、`luwu-0.2.5-docker-arm64.tar.gz` | 同上，客户端不变 |
| Mac，Apple 芯片 | `luwu-mac-arm64` | `luwu-0.2.5-darwin-arm64.tar.gz` | DMG、ZIP |
| Mac，Intel | `luwu-mac-x64` | `luwu-0.2.5-darwin-amd64.tar.gz` | DMG、ZIP |
| Windows，x64 | `luwu-win-x64` | `luwu-0.2.5-windows-amd64.zip` | EXE、ZIP |

文件名以 0.2.5 举例，其他版本换成实际版本号。`amd64` 与 `x64` 指同一架构。**只装一套控制服务**。在服务器上不需要安装桌面端，客户端机器也不需要再开一套服务。需要一次下载全部平台及 `SHA256SUMS` 时选同次运行的 `luwu-0.2.5-bundle`。校验和能发现文件损坏，不能代替开发者签名。

托管节点还要给节点准备节点工具，不用自己装 Go：Linux amd64 与 arm64 的平台包里另有 `luwu-node-0.2.5-linux-amd64.tar.gz` 与 `luwu-node-0.2.5-linux-arm64.tar.gz`。归档里只有两件平铺的文件——带可执行位的 `luwu-node` 与 `LICENSE`，与同架构节点的 `packages/linux-<架构>/` 一一对应，具体放法见 [SSH 接入托管节点](managed-nodes.md)。它与控制服务包 `luwu-0.2.5-linux-<架构>.tar.gz` 不是同一个东西，别混用。

用 Docker 运行是另一条路，只在 Linux 上成立（服务只监听回环，compose 走宿主网络）：见 [Docker 部署](docker.md)。那条路是离线优先的，`docker-luwu-0.2.5` 里带镜像归档、`compose.yaml`、`DOCKER-SHA256SUMS` 与本手册的 `docker.md`。

托管节点从 `v0.2.3` 起默认启用（托管目录默认 `<数据目录>/managed`，`--disable-managed-nodes` 可关）；`v0.2.4` 起节点页的「钥匙与主机信任」和项目页的「管理钥匙与主机信任」可以集中管理、撤销受管 SSH 钥匙、HTTPS 令牌与已信任的 Git 主机公钥；`0.2.5` 起节点页的「受管软件包」还能从 HTTPS 地址下载并校验受管包（见 [托管节点](managed-nodes.md)）。

## Ubuntu 服务器与 Mac 客户端示例

| 在哪台机器 | 要做什么 | 成功标志 |
| --- | --- | --- |
| Ubuntu | [核对架构](requirements.md)，按 [Linux 安装](server-linux.md) 启动服务 | 本机健康检查返回 `ok`，首页返回 HTML |
| Mac | [转发端口](ssh.md)，保持 SSH 窗口打开 | Mac 上能读到与服务器相同的 `installation_id` |
| Mac 浏览器 | 打开 [Web 页面](web.md)，输入服务启动时给出的引导凭据 | 看到收件箱，首次可为空 |
| Mac 桌面 | [安装 Electron](desktop.md)，用浏览器生成的配对凭据登录 | 两端独立登录，退出一端后另一端仍可用 |
| 执行节点（可选） | 见 [多机与节点接入](node.md) 与 [托管节点](managed-nodes.md) | 安装到登录即可结束本轮试用；真实节点联调另行验证 |

如果在同一台电脑上试用，直接打开 `http://127.0.0.1:7777/`，跳过 SSH。其他服务主机见 [macOS 服务](server-macos.md) 和 [Windows 服务](server-windows.md)。

## 使用与维护

- [使用手册目录](../usage/README.md) · [首次使用](../usage/quick-start.md) · [项目与仓库](../usage/project.md) · [Bot 与编码程序](../usage/bot.md) · [任务与验收](../usage/task.md)
- [交互流程总览](../usage/interaction.md) · [交互流程泳道图（HTML）](../usage/interaction-swimlane.html)
- [备份与只读恢复](../operations/backup.md) · [升级与回退](../operations/upgrade.md) · [安全配置](../operations/security.md) · [故障排查](../operations/troubleshooting.md)
