# 在 Ubuntu 上安装中央控制服务

[手册目录](README.md) · [远程连接](ssh.md) · [故障排查](../operations/troubleshooting.md)

以下命令按 Ubuntu 22.04 / 24.04、Bash 和本地磁盘编写，尚待实机验证。其他 Linux 发行版可按 CPU 选择同一服务包，账户与服务管理命令可能不同。预编译服务包含 Web 与 SQLite，无需装 Go、Node.js、数据库服务或图形桌面。

## 1. 在服务器上确认架构和下载内容

运行 `uname -m`。`x86_64` 选 `linux-amd64`，`aarch64` 或 `arm64` 选 `linux-arm64`。其他输出请先确认支持情况。可用 `df -h "$HOME"` 检查本地空间。准备 `curl`、`tar`、`sha256sum`，远程连接还需已配置好的 SSH 登录。

按 [选包表](README.md) 下载并解开外层 ZIP。推荐从同一次构建的合集取出服务压缩包和 `SHA256SUMS`，用 SFTP 传到服务器上同一空目录。在该目录打开终端。以下示例以 0.2.5 为准。

```bash
uname -m
pkg=luwu-0.2.5-linux-amd64.tar.gz
# ARM64 请改用下一行
# pkg=luwu-0.2.5-linux-arm64.tar.gz
awk -v file="$pkg" '$2 == file {print}' SHA256SUMS | sha256sum --check --strict -
```

只有看到所选文件名及 `OK`（或本地化的成功提示）才继续。缺少对应条目、校验失败或下载来自不同构建时，停下并重新核对来源。不要对外层 ZIP 使用内层文件的摘要。

```bash
mkdir -m 700 unpack && tar -xzf "$pkg" -C unpack && cd unpack
ls -l luwu LICENSE
./luwu version
```

目录已存在时另建空目录，避免覆盖旧文件。后续安装命令在含 `luwu` 的目录执行。开发构建的 `version` 可能带 `-dev` 后缀（如 `0.2.5-dev`），用构建提交和校验值确认来源。

**下面 A、B 选其一**。只想看界面用 A。计划长期保留测试数据用 B。两者是不同的数据目录；从 A 改成 B 不会自动迁移。不要同时占用同一个端口或让两个实例共写同一目录。

## 2A. 普通用户前台试用

```bash
umask 077
mkdir -p "$HOME/luwu-data"
./luwu serve --data-dir "$HOME/luwu-data" --listen 127.0.0.1:7777
```

第一次启动会创建 `luwu.db`、`session.key` 并执行迁移。保持终端打开，记住一次性引导凭据显示的位置。请勿将输出粘贴到聊天、工单或共享日志。直接跳到第 3 节。按 `Ctrl+C` 正常停止，以相同命令和目录重启。

## 2B. 用 systemd 常驻

以下是全新安装示例，需要管理员权限。先检查 `getent passwd luwu`、`systemctl cat luwu.service` 和目标路径。若已有同名账户、程序、服务或数据，先确认用途并参考 [升级](../operations/upgrade.md)，不要直接覆盖。先停止 A 的试用进程。专用账户不需要 sudo 权限。

```bash
sudo useradd --system --home-dir /var/lib/luwu --no-create-home --shell /usr/sbin/nologin --user-group luwu
sudo install -d -m 0700 -o luwu -g luwu /var/lib/luwu
sudo install -m 0755 -o root -g root ./luwu /usr/local/bin/luwu
sudoedit /etc/systemd/system/luwu.service
```

将下面的完整内容放入服务文件。`serve` 在标准输出打印一次性凭据。这里让专用账户将其写入仅本账户与管理员可读的运行时目录，标准错误单独送入 journal。停止服务后 systemd 清除运行时目录，数据库保留在 `/var/lib/luwu`。

```ini
[Unit]
Description=LuWu personal control service
After=local-fs.target

[Service]
Type=simple
User=luwu
Group=luwu
WorkingDirectory=/var/lib/luwu
UMask=0077
RuntimeDirectory=luwu
RuntimeDirectoryMode=0700
ExecStart=/bin/sh -c 'exec /usr/local/bin/luwu serve --data-dir /var/lib/luwu --listen 127.0.0.1:7777 > /run/luwu/bootstrap'
StandardError=journal
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

保存并先检查配置。检查失败时先修复提示的错误。

```bash
sudo systemd-analyze verify /etc/systemd/system/luwu.service
sudo systemctl daemon-reload
sudo systemctl enable --now luwu.service
systemctl is-active luwu.service
systemctl is-enabled luwu.service
```

预期分别为 `active` 和 `enabled`。出现反复重启时用 `sudo systemctl stop luwu.service` 暂停，再查看 `sudo journalctl -u luwu.service -n 50 --no-pager`。不要把凭据输出改到 journal。

## 3. 确认服务和页面都可用

在 Ubuntu 的另一个登录窗口执行。

```bash
curl -fsS http://127.0.0.1:7777/api/v1/health
curl -fsS -o /dev/null -w '%{http_code} %{content_type}\n' http://127.0.0.1:7777/
```

首次正常安装应看到 `data.status` 为 `ok`、`read_only` 为 `false`，首页为 `200 text/html`。若健康接口正常而首页为 503，请换用内嵌 Web 的服务包。`recovery` 表示 [只读恢复](../operations/backup.md)。健康检查仅说明控制服务可访问。

## 4. 从 Mac 或其他电脑登录

在客户端电脑执行下面命令。把 `your-user`、`your-server` 换成你能登录 Ubuntu 的 SSH 用户名与主机名，不能用禁止交互登录的 `luwu` 服务账户。首次连接先核实服务器指纹。

```bash
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:7777:127.0.0.1:7777 your-user@your-server
```

保持这个窗口开启。在客户端访问 `http://127.0.0.1:7777/api/v1/health`，对比第 3 节的 `installation_id`，再打开 `http://127.0.0.1:7777/`。不必开放服务器防火墙的 7777 端口。端口占用见 [SSH 说明](ssh.md)。

A 方案从启动窗口取凭据。B 方案只在可信的服务器终端执行 `sudo cat /run/luwu/bootstrap`。只复制引导凭据的值，在页面点击「换取会话」。首次安装的启动凭据是「首次登录前有效、单次使用」，在第一张会话建立时作废；按需 `luwu bootstrap --data-dir /var/lib/luwu` 签发的凭据 30 分钟内有效、单次使用（免重启）。登录后可在已登录端点击「生成配对凭据」接入 [桌面端](desktop.md)。普通重启不会让已登录的会话失效（会话密钥在数据目录的 `session.key`）；要作废全部会话用 `luwu session revoke-all --data-dir /var/lib/luwu`。

## 5. 停止、重启和卸载

B 方案按需单独使用以下命令。升级前先 [备份并校验](../operations/backup.md)。

| 操作 | 命令 |
| --- | --- |
| 停止 | `sudo systemctl stop luwu.service` |
| 启动 | `sudo systemctl start luwu.service` |
| 重启 | `sudo systemctl restart luwu.service` |
| 查看状态 | `systemctl status luwu.service --no-pager` |
| 停用并取消开机启动 | `sudo systemctl disable --now luwu.service` |

卸载时确认已停用且备份校验通过，将本次安装的 `/etc/systemd/system/luwu.service` 和 `/usr/local/bin/luwu` 移到受保护的归档目录，再执行 `sudo systemctl daemon-reload`。保留 `/var/lib/luwu` 和对应账户以便回查。A 方案停止后移走解包目录即可，保留 `$HOME/luwu-data`。不要删除数据目录或通过删除锁文件强行启动。
