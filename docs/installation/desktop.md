# 桌面客户端（Electron）

[手册目录](README.md) · [浏览器使用](web.md) · [多机与节点接入](node.md)

桌面端只是**同一个页面的宿主**：它打开你自己启动的 Go 控制服务根页面 `http://127.0.0.1:7777/`，不启动、不重启、不停止服务，也不接管任何业务逻辑。关闭桌面端不会停止服务。

## 1. 先准备服务

桌面端不会拉起服务，也不会替你建数据目录。先按 [macOS](server-macos.md) / [Windows](server-windows.md) / Linux 启动服务，并确认 `http://127.0.0.1:7777/api/v1/health` 返回 `ok`、根页面返回 `200 text/html`。远程主机先建 [SSH 隧道](ssh.md)，让本机 7777 通到服务器。

## 2. 下载哪一种

| 平台-架构 | 安装器 | 便携包 |
| --- | --- | --- |
| macOS arm64 | `LuWu-<版本>-mac-arm64.dmg` | `LuWu-<版本>-mac-arm64.zip` |
| macOS x64 | `LuWu-<版本>-mac-x64.dmg` | `LuWu-<版本>-mac-x64.zip` |
| Windows x64 | `LuWu-<版本>-win-x64.exe` | `LuWu-<版本>-win-x64.zip` |
| Linux x64 / arm64 | `LuWu-<版本>-linux-x64.AppImage`、`-linux-arm64.AppImage` | `LuWu-<版本>-linux-x64.deb`、`-linux-arm64.deb` |

架构别选错：macOS 上 `uname -m` 输出 `arm64` 或 `x86_64`。校验方法与服务包相同（摘要取自同次构建的 `SHA256SUMS`）：

```bash
# macOS：把文件名换成实际下载的那一件
awk -v file="LuWu-0.2.5-mac-arm64.dmg" '$2 == file {print}' SHA256SUMS | shasum -a 256 --check --strict -
```

```powershell
# Windows
$pkg = 'LuWu-0.2.5-win-x64.exe'
$want = (Select-String -Path .\SHA256SUMS -SimpleMatch $pkg).Line.Split(' ')[0]
(Get-FileHash -Algorithm SHA256 $pkg).Hash -eq $want
```

## 3. 未签名带来的风险与打开方式

所有桌面包都是**未签名、未公证**的（打包脚本写死了 `--publish never`、清空了签名与公证相关变量、`mac.identity` 为 `null`、`win.signAndEditExecutable` 为 `false`）。

| 平台 | 首次打开会遇到的拦截 | 系统给出的继续方式 |
| --- | --- | --- |
| macOS | Gatekeeper 提示无法验证开发者 | 在「访达」里右键应用选「打开」，或在「系统设置 → 隐私与安全性」按提示放行 |
| Windows | SmartScreen 提示未知发布者 | 对话框右侧「更多信息 → 仍要运行」 |
| Linux | 没有可信发行源签名 | AppImage 需要 `chmod +x` 后自行执行；deb 用 `sudo apt install ./LuWu-0.2.5-linux-x64.deb`。AppImage 依赖 FUSE，缺 FUSE 时改用 deb |

必须清楚的三点：

1. **校验和只能证明文件没被改坏，不能证明是谁打的包。**没有签名，就没有可验证的发布者身份。
2. 上面列的是系统自带的继续入口。**不要**为此关闭 Gatekeeper、系统完整性保护或 Defender，也不要加全局排除项。
3. 如果所在环境的安全策略禁止未签名程序，正确做法是不安装，而不是绕过。签名与公证不在本轮范围内。

## 4. 目标地址只能回环

桌面端只接受回环地址：默认 `127.0.0.1:7777`，也接受 `localhost` 与 `::1`，端口 1–65535。`0.0.0.0`、`192.168.*`、机器主机名一律拒绝并直接退出（退出码 2）。要换端口用参数或环境变量：

| 方式 | 写法 |
| --- | --- |
| 命令行 | `--port 7778`、`--host localhost` |
| 环境变量 | `LUWU_DESKTOP_PORT=7779`、`LUWU_DESKTOP_HOST=localhost` |
| macOS 已安装应用传参 | `open -a LuWu --args --port 7778`（尚未实机验证） |

服务端换端口时，启动命令也要同步改：`./luwu serve --data-dir … --listen 127.0.0.1:7778`。

**同一个回环地址的不同端口是两个独立的桌面会话**：Cookie 按目标分区存放，所以在 7777 登录过的桌面端切到 17777（SSH 隧道备用端口）后需要重新登录。

## 5. 登录与配对

桌面端窗口里出现的输入框与服务端契约一致：粘贴**一次性引导凭据**（首次安装的启动凭据「首次登录前有效」；`luwu bootstrap` 按需签发的是 30 分钟、单次使用），或由**已登录的一端**签发的一次性配对凭据。

1. 先在浏览器完成引导登录（见 [浏览器使用](web.md)）。
2. 在已登录页面点「生成配对凭据」，把显示出来的那串值复制到桌面端的输入框。
3. 配对凭据 5 分钟有效、只能用一次；同一个会话再次生成会让上一个未用的配对凭据作废；签发它的那一端点「退出本端」时，未用的配对凭据立即失效。
4. 每一端是独立会话：桌面端可以单独「退出本端」，浏览器照常可用。桌面端不共享、不代理任何 Cookie。
5. 普通重启服务不会让已登录的会话（含桌面端）失效：会话密钥保存在数据目录的 `session.key` 里；重启只重新打印引导凭据并作废旧凭据。要从备份恢复出来的副本、或执行了 `luwu session revoke-all` 之后，旧会话才失效，届时用新签发的引导凭据重新登录。

## 6. 离线页与重试

打开桌面端时它先对目标根页面做一次 `GET` 探测（4 秒超时、禁止重定向），**只有 `200` 加 `text/html` 才算在线**；否则显示本机离线页，写明目标地址和失败原因，并按 1.5 秒到 8 秒退避重试。菜单里有「重试连接」。常见三种情况：

| 离线页说明 | 实际原因 | 怎么办 |
| --- | --- | --- |
| 端口有服务在响应，但没交出 LuWu 根页面（HTTP 404） | 端口上是别的程序 | 核对端口；服务是否真的在跑 |
| 返回 `503` | 服务在跑但没内嵌页面 | 换成 -tags webui 构建的服务包 |
| 连接失败 / 超时 | 服务没启动、端口不对、隧道断了 | 先启动服务或重建隧道 |

## 7. 安全边界（这一层做了什么）

- 页面拿不到 Node：不设 preload，`nodeIntegration: false`、`contextIsolation: true`、`sandbox: true`、`webviewTag: false`，全仓没有 `ipcMain`/`ipcRenderer`/`contextBridge`。
- 资源白名单：只放行目标同源的 http(s)、目标同端口的 ws(s)、本机离线页与 `data:`/`blob:`/`about:`；CDN、字体、遥测一律取消。
- 跳转与外链：非同源导航、重定向、`window.open` 全部拦截或丢弃；没有一处 `shell.openExternal`，桌面端不会打开系统浏览器。
- 权限与下载：摄像头、麦克风、定位、通知、剪贴板读取、屏幕捕获与所有下载一律拒绝（下载只提示文件名，不落盘）。
- 单实例：第二个进程立刻退出，焦点回到已有窗口。
- 桌面端不内置终端、不连节点、不装 `hc`、不读 SSH 配置、不跑编码 CLI、不提供自动更新。

## 8. 三平台差异与退出

| | macOS | Windows | Linux |
| --- | --- | --- | --- |
| 应用菜单 | 有（关于 / 隐藏 / 退出 / 编辑 / 视图 / 窗口） | 菜单栏含编辑 / 视图 / 窗口 | 同 Windows |
| 编辑快捷键 | `Command+Z / Shift+Command+Z / X / C / V / A` | `Control+Z / Control+Y / X / C / V / A` | 同 Windows |
| 安装器产物 | dmg、zip | exe（NSIS）、zip | AppImage、deb |

关闭窗口即退出桌面壳，服务继续运行。本轮的桌面包没有在三平台真机上实测过；上述行为来自源码与 Node 模拟测试，实机打开方式要由使用者确认。
