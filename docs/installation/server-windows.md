# 在 Windows 上安装中央控制服务

[手册目录](README.md) · [远程连接](ssh.md) · [浏览器使用](web.md) · [故障排查](../operations/troubleshooting.md)

以下命令按 Windows x64、PowerShell 5.1 及以上、本地 NTFS 磁盘编写，尚待实机验证。服务是单个 `luwu.exe`，页面已内嵌，不需要装 Go、Node.js 或数据库，也不需要 WSL。

## 1. 解包与核对

把服务包和同次构建的 `SHA256SUMS` 放进同一个空目录，在该目录打开 PowerShell。

```powershell
$pkg = 'luwu-0.2.5-windows-amd64.zip'
$want = (Select-String -Path .\SHA256SUMS -SimpleMatch $pkg).Line.Split(' ')[0]
(Get-FileHash -Algorithm SHA256 $pkg).Hash -eq $want
```

必须输出 `True` 才继续；输出 `False` 或报错（找不到条目）就停下，重新核对下载来源。

```powershell
Expand-Archive -Path $pkg -DestinationPath unpack
cd unpack
.\luwu.exe version
```

后面命令都在含 `luwu.exe` 的目录里执行。路径里有空格会让下面的 `Start-Process` 变麻烦，建议整个目录放在不含空格的本地路径下。

下载来的可执行文件是**未签名**的。首次运行时 SmartScreen 可能提示「未知发布者」，按系统对话框右边「更多信息 → 仍要运行」继续；**不要**为此关闭 Defender 或添加全局排除项。如果所在环境的安全策略禁止未签名程序，请不要安装。

## 2A. 前台试用

```powershell
New-Item -ItemType Directory -Force "$env:USERPROFILE\luwu-data" | Out-Null
.\luwu.exe serve --data-dir "$env:USERPROFILE\luwu-data" --listen 127.0.0.1:7777
```

第一次启动会创建 `luwu.db`、`install.id`、`.luwu.lock`、`session.key` 和 `blobs\` 并执行迁移。这个 PowerShell 窗口里会打印：

- `LuWu 控制服务已就绪 …` 和一行引导凭据：库里没有存活会话时是 `一次性引导凭据（首次登录前有效，单次使用…）: <值>`，否则是 `一次性引导凭据（有效期 30m0s…）: <值>`。**只在这个窗口里**，不要贴到聊天、工单或截图。
- 其余是 JSON 日志，访问日志不含 Cookie、查询串和请求体。

按 `Ctrl+C` 正常停止，服务会等已开始的短事务结束并释放目录锁。用同样命令和目录重启。

## 2B. 后台运行

需要关掉窗口也能继续运行时用。凭据与日志写到当前用户自己的目录（`%LOCALAPPDATA%\luwu`，默认只有本用户和管理员可读），不要放到公共目录或共享盘。

```powershell
New-Item -ItemType Directory -Force "$env:LOCALAPPDATA\luwu" | Out-Null
$p = Start-Process -FilePath "$PWD\luwu.exe" `
  -ArgumentList @('serve','--data-dir',"$env:USERPROFILE\luwu-data",'--listen','127.0.0.1:7777') `
  -RedirectStandardOutput "$env:LOCALAPPDATA\luwu\bootstrap.txt" `
  -RedirectStandardError "$env:LOCALAPPDATA\luwu\control.log" `
  -WindowStyle Hidden -PassThru
$p.Id
```

`Start-Process` 每次启动都会覆盖 `bootstrap.txt`，也就是每次启动只有最新的那份凭据。

## 3. 确认服务和页面都可用

另开一个 PowerShell 窗口（用 `curl.exe`，不要用 `curl`，后者是 `Invoke-WebRequest` 的别名）：

```powershell
curl.exe -fsS http://127.0.0.1:7777/api/v1/health
curl.exe -sS -o NUL -w '%{http_code} %{content_type}' http://127.0.0.1:7777/
Get-NetTCPConnection -LocalPort 7777 -State Listen | Select-Object LocalAddress,LocalPort
```

首次正常安装应看到 `data.status` 为 `ok`、`data.read_only` 为 `false`，首页为 `200 text/html`，监听地址是 `127.0.0.1`。健康接口正常而首页是 `503`，说明二进制没内嵌页面，请换用服务包。`mode` 为 `recovery` 表示 [只读恢复](../operations/backup.md)。

## 4. 取引导凭据并登录

- 2A：看启动窗口里的那一行。
- 2B：`Get-Content "$env:LOCALAPPDATA\luwu\bootstrap.txt"`，只复制凭据的值。

在同一台机器的浏览器打开 `http://127.0.0.1:7777/`，粘贴凭据后点「换取会话」。首次安装的启动凭据是「首次登录前有效、单次使用」，在第一张会话建立时作废；按需 `luwu.exe bootstrap --data-dir "$env:USERPROFILE\luwu-data"` 签发的凭据 30 分钟内有效、单次使用（免重启）。之后见 [浏览器使用](web.md)；接桌面端见 [桌面客户端](desktop.md)。从别的电脑访问见 [SSH 隧道](ssh.md)，Windows 自带 `ssh` 客户端，命令相同。

**普通重启不会让已登录的会话失效**（会话密钥保存在数据目录的 `session.key`）；重启只作废旧的一次性引导凭据并打印新的。忘掉凭据时用 `luwu bootstrap` 现取一张，或按需重启。

## 5. 停止、重启与卸载

| 操作 | 命令 |
| --- | --- |
| 正常停止（2A） | 在启动窗口按 `Ctrl+C` |
| 查看是否在跑（2B） | `Get-Process -Name luwu` |
| 结束（2B） | `Stop-Process -Id <上面记下的 Id>` |
| 端口与监听 | `Get-NetTCPConnection -LocalPort 7777 -State Listen` |

`Stop-Process` 是强制结束进程：目录锁会随进程结束由操作系统释放（不会留下陈旧锁），但正在进行的写入可能被打断，所以能用 `Ctrl+C` 就用它。

卸载前先确认服务已停止、[备份已校验](../operations/backup.md)。把 `luwu.exe`（或整个解包目录）和 `%LOCALAPPDATA%\luwu` 里的输出移到受保护的归档目录，保留 `%USERPROFILE%\luwu-data` 以便回查。服务不写注册表、不装系统服务，所以没有需要清理的注册项。**不要删除数据目录，也不要靠删除 `.luwu.lock` 强行启动第二个实例**：占用由操作系统锁决定，删锁文件不解决问题。

防火墙方面：服务只绑回环地址，**不需要**在 Windows 防火墙里放行 7777 入站。`--listen` 传非回环地址会被程序直接拒绝，这是有意设计。
