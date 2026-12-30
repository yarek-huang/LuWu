# 在 macOS 上安装中央控制服务

[手册目录](README.md) · [远程连接](ssh.md) · [浏览器使用](web.md) · [故障排查](../operations/troubleshooting.md)

以下命令按 macOS、系统自带 `bash`/`zsh`、本地磁盘编写，尚待实机验证。服务是单个可执行文件，已内嵌页面，不需要装 Go、Node.js 或数据库。

## 1. 解包与核对

把服务包和同次构建的 `SHA256SUMS` 放进同一个空目录，在该目录打开终端。Apple 芯片用 `darwin-arm64`，Intel 机器用 `darwin-amd64`。

```bash
pkg=luwu-0.2.5-darwin-arm64.tar.gz
# Intel 机器把上一行换成：pkg=luwu-0.2.5-darwin-amd64.tar.gz
awk -v file="$pkg" '$2 == file {print}' SHA256SUMS | shasum -a 256 --check --strict -
```

看到所选文件名与 `OK` 才继续。缺少对应条目或校验失败时停下，重新核对下载来源。

```bash
mkdir -m 700 unpack && tar -xzf "$pkg" -C unpack && cd unpack
ls -l luwu LICENSE
./luwu version
```

目录已存在时另建空目录，别覆盖旧文件。后面命令都在含 `luwu` 的目录里执行。

下载来的二进制是**未签名**的。macOS 若拦住它（提示无法验证开发者），按系统提示在「系统设置 → 隐私与安全性」里放行，或把整个目录换到本地磁盘后重试。**不要**为此关闭系统完整性保护或 Gatekeeper。

## 2A. 前台试用

```bash
umask 077
mkdir -p "$HOME/luwu-data"
./luwu serve --data-dir "$HOME/luwu-data" --listen 127.0.0.1:7777
```

第一次启动会创建 `luwu.db`、`install.id`、`.luwu.lock`、`session.key` 和 `blobs/` 并执行迁移。保持在同一个终端窗口里：

- 标准输出打印 `LuWu 控制服务已就绪 …` 和一行引导凭据：库里没有存活会话时是 `一次性引导凭据（首次登录前有效，单次使用…）: <值>`，否则是 `一次性引导凭据（有效期 30m0s…）: <值>`。**只在这个终端里**，不要贴到聊天、工单或截图。
- 标准错误是 JSON 日志，访问日志不带 Cookie、查询串和请求体。

按 `Ctrl+C` 正常停止（会等已开始的短事务结束并释放目录锁），用同样命令和目录重启。

## 2B. 用 launchd 常驻

只需要常驻时再做。以下是全新安装示例，不需要管理员权限（用户代理，随登录会话启动）。先确认 `~/Library/LaunchAgents/dev.luwu.control.plist` 与 `~/luwu-data` 不存在或已确认用途，并先停掉 2A 的进程。

`serve` 把一次性凭据写在标准输出上。这里让它在只属于本用户（0700）的目录里落地，日志单独写文件。

```bash
mkdir -m 700 "$HOME/.luwu"
```

新建 `~/Library/LaunchAgents/dev.luwu.control.plist`，把其中的 `/Users/你的用户名/luwu/luwu` 换成实际二进制路径：

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>dev.luwu.control</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>-c</string>
    <string>umask 077; exec "/Users/你的用户名/luwu/luwu" serve --data-dir "$HOME/luwu-data" --listen 127.0.0.1:7777 &gt; "$HOME/.luwu/bootstrap.txt" 2&gt;&gt; "$HOME/.luwu/control.log"</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>ThrottleInterval</key><integer>10</integer>
</dict>
</plist>
```

先检查语法再加载：

```bash
plutil -lint "$HOME/Library/LaunchAgents/dev.luwu.control.plist"
launchctl bootstrap gui/"$(id -u)" "$HOME/Library/LaunchAgents/dev.luwu.control.plist"
launchctl print gui/"$(id -u)/dev.luwu.control" | head -20
```

`launchctl print` 里状态应为运行中。反复重启时先 `launchctl bootout gui/"$(id -u)/dev.luwu.control"` 停下，再看 `tail -n 50 "$HOME/.luwu/control.log"`。

## 3. 确认服务和页面都可用

在另一个终端窗口执行：

```bash
curl -fsS http://127.0.0.1:7777/api/v1/health
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7777/
```

首次正常安装应看到 `data.status` 为 `ok`、`data.read_only` 为 `false`，首页为 `200`。健康接口正常而首页是 `503`，说明这份二进制没内嵌页面，请换用服务包。`mode` 为 `recovery` 表示 [只读恢复](../operations/backup.md)。健康接口只说明服务可访问，不代表节点或派发可用。

## 4. 取引导凭据并登录

- 2A：直接看启动窗口里的那一行。
- 2B：`cat "$HOME/.luwu/bootstrap.txt"`，只复制凭据的值。

在浏览器打开 `http://127.0.0.1:7777/`，把凭据粘贴进输入框，点「换取会话」。首次安装的启动凭据是「首次登录前有效、单次使用」，在第一张会话建立时作废；按需 `luwu bootstrap --data-dir "$HOME/luwu-data"` 签发的凭据 30 分钟内有效、单次使用（免重启）。之后的做法见 [浏览器使用](web.md)；要接桌面端见 [桌面客户端](desktop.md)。

**普通重启不会让已登录的会话失效**（会话密钥保存在数据目录的 `session.key`）；重启只作废旧的一次性引导凭据并打印新的。忘了凭据时用 `luwu bootstrap` 现取一张，或按需重启。

## 5. 停止、重启与卸载

| 操作 | 命令 |
| --- | --- |
| 停止（2B） | `launchctl bootout "gui/$(id -u)/dev.luwu.control"` |
| 启动（2B） | `launchctl bootstrap gui/"$(id -u)" "$HOME/Library/LaunchAgents/dev.luwu.control.plist"` |
| 重启（2B） | `launchctl kickstart -k "gui/$(id -u)/dev.luwu.control"` |
| 停止（2A） | 在启动窗口按 `Ctrl+C` |

卸载前先确认服务已停止、[备份已校验](../operations/backup.md)。把本次安装的 `luwu` 二进制、解包目录和 plist 移到受保护的归档目录，保留 `~/luwu-data` 以便回查。**不要删除数据目录，也不要靠删除 `.luwu.lock` 强行启动第二个实例**：锁由操作系统持有，删除锁文件不能解决占用，只会让排查更困难。
