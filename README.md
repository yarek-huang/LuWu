# LuWu 个人版

LuWu 把项目、分工和编码终端放在同一个工作台。浏览器和 Electron 客户端连接同一套 Go 控制服务，数据保存在服务主机的本地 SQLite 中。

**个人版 0.2.5**。已有预编译包（Release 附件，未签名）、登录与双端配对、项目 / 节点 / 任务 / 终端 / 收件箱的值班台界面，以及默认启用的托管节点（SSH 接入、受管软件包、钥匙与主机信任）。真实节点与编码工具仍以独立测试目录试用，暂勿托管生产任务。

## 从安装包开始

1. 在 [Releases](https://github.com/yarek-huang/LuWu/releases) 下载对应平台的版本附件（或到 [GitHub Actions](https://github.com/yarek-huang/LuWu/actions) 选成功的 **Build** 下载测试构建）。需要校验文件时选 `luwu-版本-bundle`。
2. 在常开主机上启动一份服务。见 [Ubuntu / Linux](docs/installation/server-linux.md)、[Docker](docs/installation/docker.md)（只在 Linux 上，离线镜像）、[macOS](docs/installation/server-macos.md) 或 [Windows](docs/installation/server-windows.md)。服务已内嵌 Web 页面。
3. 跨机器使用时先开 [SSH 隧道](docs/installation/ssh.md)，然后用 [浏览器](docs/installation/web.md) 或 [桌面客户端](docs/installation/desktop.md) 完成 [首次登录](docs/usage/quick-start.md)。

[安装与运维手册](docs/installation/README.md) · [使用手册](docs/usage/README.md) · [交互流程泳道图](docs/usage/interaction-swimlane.html) · [备份与恢复](docs/operations/backup.md) · [故障排查](docs/operations/troubleshooting.md)

## 参与开发

[领域术语](GLOSSARY.md) · [个人版实施方案](docs/implementation/个人版实施方案-v0.1.md) · [桌面端开发](desktop/README.md) · [构建和发布](docs/ci.md) · [工单](https://github.com/yarek-huang/LuWu/issues) · [许可证](LICENSE)
