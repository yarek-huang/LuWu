# LuWu 桌面端（Electron）

桌面端只是**同源页面的宿主**：它打开你自己启动的 Go 控制服务根页面
`http://127.0.0.1:7777/`，不启动、不重启、不停止服务，不接管任何业务逻辑。
控制服务、登录会话、API 与 WebSocket 全部仍然属于 Go 侧（见
[实施方案 §6.4](../docs/implementation/个人版实施方案-v0.1.md)）。

- 浏览器与会话安全边界在服务端，不在壳里：壳只负责**不改写**这些边界。
- 桌面壳没有 Node、没有 IPC、没有 preload：页面拿不到任何原生能力。
- 关闭桌面端不会停止服务——因为桌面端从来没有拥有过它。

## 1. 前置：服务由用户独立启动

桌面端不会拉起服务，也不会替你生成数据目录。先在自己的终端里启动控制服务：

```bash
# Web 组提供 -tags webui 构建：把 web/dist 嵌进 Go 二进制，同源提供根页面
cd web && npm ci && npm run build && cd ..
go build -tags webui -o bin/luwu ./cmd/luwu

# 然后由你自己启动，监听回环 7777（数据目录自己准备好）
./bin/luwu serve --data-dir ~/luwu-data --listen 127.0.0.1:7777
```

服务启动时会在**它自己那个终端**上打印一次性引导凭据（`CredentialSink: stdout`）。
桌面端不读取、不转发、不保存这个凭据，也不解析服务的任何日志。

### 登录与配对

根页面打开后是同源的中文界面，登录完全走服务端已有的契约：

1. 在桌面端窗口里粘贴上面那份一次性引导凭据，换取 HttpOnly / SameSite=Strict
   会话 Cookie；凭据一次性使用，交换后失效。
2. 另一端（另一个窗口、另一台机器的浏览器、或桌面端）登录时，由**已登录的一端**
   显式签发短期一次性配对码；配对码一次性、可撤销、有有效期。
3. 每一端是独立会话，各自可以单独注销；桌面端不共享、不代理任何 Cookie。
4. 跨机访问仍然按服务端要求走 SSH 本地端口转发，桌面端不打开任何额外端口。

## 2. 开发启动

```bash
cd desktop
npm ci                      # 装 Electron 与 electron-builder（版本精确锁定）

npm run dev                 # 连默认 http://127.0.0.1:7777/
npm run dev -- --port 7778  # 明确指定回环端口
LUWU_DESKTOP_PORT=7779 npm run dev
LUWU_DESKTOP_DEVTOOLS=1 npm run dev   # 开发期把开发者工具放进菜单
```

`npm run dev` 会先把目标交给 `src/target.js` 校验，非回环地址直接拒绝（退出码 2）。

目标只接受**回环地址**：`127.0.0.1`（默认）、`localhost`、`::1`，端口 1–65535。
参数 `--port` / `--host` 优先于环境变量 `LUWU_DESKTOP_PORT` / `LUWU_DESKTOP_HOST`。
`0.0.0.0`、`192.168.*`、机器主机名一律拒绝——远程访问请用 SSH 隧道。

## 3. 自动化测试

```bash
cd desktop
npm test          # node --test，不需要 Electron，也不需要服务在跑
```

测试用 Node mock 替换 `electron` 模块后 require **真实入口** `src/main.js`，
逐条驱动 Electron 会调用的回调：`will-navigate`、`will-redirect`、
`setWindowOpenHandler`、`will-attach-webview`、权限请求、`will-download`、
`onBeforeRequest`、`did-fail-load`、`did-finish-load`、`second-instance`、
`window-all-closed`。另外静态校验锁文件、打包配置与文档。

## 4. 未签名目录打包

```bash
cd desktop
npm run pack      # electron-builder --dir，只产出当前平台的未打包目录
```

产物在 `desktop/dist/`：

| 平台 | 产物 | 说明 |
| --- | --- | --- |
| macOS | `dist/mac-arm64/LuWu.app`、`dist/mac/LuWu.app` | 未签名、未公证、未启用 hardened runtime；首次打开会被 Gatekeeper 拦下，需要右键「打开」或在「隐私与安全性」里放行 |
| Windows | `dist/win-unpacked/LuWu.exe` | 未签名（不调用 signtool，也不改可执行文件）；SmartScreen 会提示未知发布者 |
| Linux | `dist/linux-unpacked/luwu-desktop` | 未签名；不产出 AppImage / deb / rpm |

`npm run pack` 强制 `CSC_IDENTITY_AUTO_DISCOVERY=false` 并清空 `CSC_LINK` /
`APPLE_ID` / `GH_TOKEN` 等变量，保证不会拿本机钥匙串里的身份去签，也不会发布。
`package.json` 的 `build` 段同样写死了 `mac.identity: null`、
`win.signAndEditExecutable: false`、`publish: null`，三平台目标都只有 `dir`。

**签名、公证、安装器与自动更新都不在本次范围内**：本轮只做开发启动与未签名目录
打包，产物仅供本机核对。分发前需要另行授权处理各平台的签名与公证。

### 4.1 发布用安装器（CI 用，仍然不签名不公证不发布）

```bash
VERSION=0.1.0 node scripts/pack-release.mjs --os mac --arch arm64   # 或 npm run pack:release -- --os mac --arch arm64
```

`pack:release` 与 `pack` 的分工：`pack` 只出未签名目录供本机核对；`pack:release` 出安装器
（macOS dmg + zip、Windows nsis + zip、Linux AppImage + deb），供 GitHub Actions 汇总进
**草稿** Release。它同样**明确 `--publish never`、不签名、不公证**，并且把版本号、平台、
架构写死进产物名（electron-builder 的默认命名会对 x64 省略 `-x64`，两个架构会撞名）。
触发条件、产物清单与权限边界见 [docs/ci.md](../docs/ci.md)。

进包的文件是白名单：`build.files` 只有 `src/**/*` 与 `package.json`。测试与脚本
不进包。

## 5. 三平台说明

| | macOS | Windows | Linux |
| --- | --- | --- | --- |
| 开发启动 | `npm run dev`；服务监听 `127.0.0.1:7777` | 同左，`npm run dev` 走 `scripts/dev.mjs`，跨平台 | 同左 |
| 编辑快捷键 | `Command+Z / Shift+Command+Z / X / C / V / A` | `Control+Z / Control+Y / X / C / V / A` | `Control+Z / Control+Y / X / C / V / A` |
| 菜单 | 有应用菜单（关于 / 隐藏 / 退出），窗口关闭即退出桌面端 | 无应用菜单，菜单栏含编辑 / 视图 / 窗口 | 同 Windows |
| 未签名目录产物 | `dist/mac*/LuWu.app` | `dist/win-unpacked/LuWu.exe` | `dist/linux-unpacked/luwu-desktop` |
| 实测状态 | 未在本轮授权范围（见下） | 未在本轮授权范围 | 未在本轮授权范围 |

三平台的桌面**实机**运行、签名与分发都不在本轮授权内：本轮交付的是源码、
锁文件、脚本、Node mock 自动化测试与未签名目录打包验证。

## 6. 安全模型（逐条对应实现）

| 要求 | 实现位置 |
| --- | --- |
| 严格目标 | `src/target.js`：唯一目标是回环服务的根页面；主机与端口校验，非回环直接退出码 2 |
| 资源白名单 | `src/policy.js` 的 `isAllowedRequest` + `session.webRequest.onBeforeRequest`：只放行目标同源 http(s)、目标同端口的 ws(s)、本机离线页与 `data:`/`blob:`/`about:`；CDN、字体、遥测一律取消 |
| 禁止危险跳转 | `will-navigate` / `will-redirect` 对非同源一律 `preventDefault`；`file:`、`javascript:`、`data:`、`smb:` 等既不开也不转发（参数按 Electron 45 的 `details` 对象读，并兼容已弃用的位置参数） |
| 子窗口与外链 | `setWindowOpenHandler` 永远返回 `{ action: 'deny' }`；被拒的跳转与 `window.open` 一律丢弃 —— **全仓没有一处 `shell.openExternal`**，桌面端一次都不打开系统浏览器 |
| webview | `will-attach-webview` 直接阻止；`webviewTag: false` |
| 权限 | `setPermissionRequestHandler` / `setPermissionCheckHandler` / `setDevicePermissionHandler` / `setDisplayMediaRequestHandler`：摄像头、麦克风、定位、通知、剪贴板读取、屏幕捕获全部拒绝 |
| 下载 | `session.on('will-download')` 一律 `preventDefault`，不落盘，只提示名字 |
| 无 Node / IPC 曝露 | 不设 `preload`；`nodeIntegration: false`、`contextIsolation: true`、`sandbox: true`；全仓不使用 `ipcMain` / `ipcRenderer` / `contextBridge` / `executeJavaScript` |
| 沙箱隔离 | Chromium 沙箱 + 上下文隔离；`webSecurity: true`、`allowRunningInsecureContent: false`、`experimentalFeatures: false`、`navigateOnDragDrop: false`、`spellcheck: false`（拼写检查会去远端取词典） |
| 单实例 | `app.requestSingleInstanceLock()`；第二个进程立刻退出，`second-instance` 把焦点交回第一个窗口 |
| 标准编辑快捷键 | `src/menu.js` 的编辑菜单挂 `undo/redo/cut/copy/paste/selectAll` 并绑定各平台惯用组合键 |
| 关闭不停止服务 | 桌面端从不 spawn 子进程、不持有服务句柄；`window-all-closed` 只是 `app.quit()` |
| 离线提示与重试 | 首屏与重试走同一条路径：先对目标根页面做一次 `GET` 探测（4 s 超时、`redirect: 'error'` 禁重定向），**只有 200 + `text/html` 的根页面才算在线**；404/503（服务在跑但没带 `-tags webui` 构建）时离线页写明构建方法并保持 1.5 s→8 s 退避重试；`did-fail-load` 与 `loadURL` 的拒绝都接住并进入离线态；只有目标同源的 200 主文档加载完成才退出离线态（本机离线页加载完成不清定时器）；菜单「重试连接」与离线页链接走同一条路径 |
| Cookie 按目标隔离 | `webPreferences.partition = persist:luwu-<host>-<port>`；同一回环地址的不同端口（Chromium 里同 site，Cookie 不按端口隔离）各自一个 session，权限/下载/资源白名单钉在该 session 上 |
| Electron 45 导航事件 | `will-navigate` / `will-redirect` 在 45 里发 `(details, url?, isSameDocument?, isMainFrame?, …)`，`details` 自己就是可 `preventDefault()` 的事件并带 `url`；`app.js` 的 `readNavigation` 优先取 `details.url`，旧的 `(event, url)` 形状仍兼容，取不到地址时按拒绝处理 |

`src/offline.html` 自带 `Content-Security-Policy: default-src 'none'`，不加载任何
远端资源，也没有任何 IPC 通道。

## 7. 目录

```
desktop/
├── package.json          # 清单、脚本与 electron-builder 打包配置
├── package-lock.json     # 精确锁定的 Electron 与 electron-builder
├── scripts/
│   ├── dev.mjs           # 开发启动（先校验回环目标再启动 Electron）
│   └── pack-unsigned.mjs # 未签名目录打包（--dir，禁签名禁发布）
├── src/
│   ├── main.js           # Electron 入口：只把 electron 交给 app.js
│   ├── app.js            # 装配、单实例、窗口、权限、下载、离线重试
│   ├── policy.js         # 跳转 / 资源 / 权限 / 下载的全部判断
│   ├── target.js         # 唯一回环目标的解析与校验
│   ├── menu.js           # 应用菜单与标准编辑快捷键
│   └── offline.html      # 本机离线提示页
└── test/                 # Node mock 自动化测试（不运行 Electron）
```

## 8. 明确不做的事

- 不启动、不重启、不停止 Go 控制服务，不创建数据目录，不迁移数据库。
- 不内置终端模拟器、不直接连节点、不装 `hc`、不读 SSH 配置、不跑编码 CLI。
- 不提供自动更新，不发布产物，不做签名与公证。
- 不接受非回环目标，不为「方便远程」放开监听或导航。
