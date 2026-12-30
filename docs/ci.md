# 自动测试、跨平台构建、草稿 Release 与镜像发布

四个工作流，各自只做一件事：

| 工作流 | 触发 | 做什么 | 权限 |
| --- | --- | --- | --- |
| `ci.yml` | push 到 `main` / `dev/**` / `integration/**`、所有 `pull_request`、被下面两个工作流复用调用（`workflow_call`） | 前端测试与构建、桌面端 mock 测试、`go vet`、`go test -race` | `contents: read` |
| `build.yml` | `workflow_call`、`workflow_dispatch`、push 到 `build/**` | 先跑完整 CI，再按矩阵构建五种平台的独立 Web 服务、桌面包与同版本离线说明，汇总校验齐套（同名说明包安全去重）并生成 `SHA256SUMS`；**再用同一个 bundle** 构建 linux/amd64 与 linux/arm64 的镜像归档，合并成单独的镜像产物包 | `contents: read` |
| `release.yml` | push 到版本标签 `v*` | 严格校验 semver 标签 → 调用 `build.yml` → 只有全部成功才用一个最小权限作业创建**草稿** Release（原生产物与镜像产物包都先复核摘要再挂为附件） | 顶层 `contents: read`；只有发布作业 `contents: write` |
| `publish-image.yml` | **只有** `release: published`（人工把草稿改成公开） | 严格校验版本 → 下载同版本 Release 的两架构镜像归档 → 核对清单 / 架构 / 版本 / 提交 → 按精确版本合成多架构清单推 `ghcr.io/yarek-huang/luwu` | 顶层 `contents: read`；只有推送作业 `contents: read` + `packages: write` |

## 1. 为什么不会双跑

- `ci.yml` 的 push 触发只列研发分支，**不列** `build/**`，也**不列**任何标签。
- `build.yml` 的 push 触发只有 `build/**`，同样不列标签；它内部调用 `ci.yml`。
- `release.yml` 只监听 `v*` 标签；它内部调用 `build.yml`，`build.yml` 再调用 `ci.yml`。
- `publish-image.yml` 只监听 `release: published`（**人工**把草稿改成公开），不监听任何
  分支、标签或 PR：推标签不会触发它，建草稿也不会。

所以：推 `build/x` 只有一次 CI（由 `build.yml` 调起来），打 `v0.2.5` 这样的版本标签也只有一次构建，
不会出现「分支一条流水线、标签又一条流水线」各跑一遍的情况。镜像构建也一样——它长在
`build.yml` 里，跟着那次构建一起跑，没有第二个入口。

同一个分支连续推送时，`ci.yml` 按 ref 排队；只有 `pull_request` 会取消上一次
（`cancel-in-progress: ${{ github.event_name == 'pull_request' }}`）。分支推送与发布构建
都不取消，`build.yml`、`release.yml` 更是明确 `cancel-in-progress: false`——已经开始的
发布构建绝不被后来者打断。

## 2. 权限边界

- 四个工作流的**顶层**权限都是 `contents: read`，被复用的 `build.yml` 因此也拿不到写权限
  （可复用工作流的权限上限由调用方决定）。
- 全仓只有一处 `contents: write`：`release.yml` 的 `release` 作业，它的步骤只有三步——
  下载汇总产物与镜像产物包、按各自的摘要复核、创建草稿 Release。
- 全仓只有一处 `packages: write`：`publish-image.yml` 的 `publish` 作业，它只做一件事——
  把已经人工公开的版本推上 `ghcr.io/yarek-huang/luwu`。`ci.yml`、`build.yml`、`release.yml`
  里**连 `packages:` 这三个字都没有**：测试、构建与草稿阶段不可能推镜像。
- 每个 `checkout` 都写 `persist-credentials: false`：仓库凭据不留在工作区的 git 配置里。
- 全程不使用 `secrets.`，不引用任何签名、公证或发布凭据；`pull_request_target` 一次都没有。
  推 GHCR 用的是 GitHub 自动发的 `github.token`，只出现在推送作业的那一步。

## 3. 运行器与工具链

只用 GitHub 公开的标准运行器，且写明确版本，不用 `-latest`、不用大包运行器、不用预览镜像：

| 平台 | 运行器 | 架构 | 说明 |
| --- | --- | --- | --- |
| macOS | `macos-26-intel` | arm64、x64 | 两个架构都在 Intel x64 运行器上构建：x64 原生打包，arm64 交叉打包（electron-builder 取对应的 Electron） |
| Windows | `windows-2025` | x64 | |
| Linux | `ubuntu-24.04` | x64、arm64 | arm64 在 x64 运行器上交叉构建（`CGO_ENABLED=0` + `GOARCH=arm64`） |
| Linux 镜像 | `ubuntu-24.04`、`ubuntu-24.04-arm` | amd64、arm64 | 镜像**原生**构建：amd64 在 `ubuntu-24.04`、arm64 在 `ubuntu-24.04-arm`，不做跨架构模拟 |

工具链：Node 22（`22` → 取最新的 22.x）、Go 1.26.x。`GOTOOLCHAIN=local` 写死，不允许
`go` 命令自行去下载别的工具链——装了哪个版本就用哪个版本，缺版本直接失败。

`actions/*` 一律**钉到精确版本**（`actions/checkout@v7.0.1`、`actions/setup-node@v7.2.0`、
`actions/setup-go@v7.1.0`、`actions/upload-artifact@v7.0.2`、`actions/download-artifact@v8.0.2`），
不跟浮动大版本：旧大版本的 `checkout` 会把 `github.sha` 原样丢给 `git fetch`，在 SHA-256
对象格式的仓库上直接报 `couldn't find remote ref`，所有作业第一步就全挂。大版本不是稳定
契约，改动集中在三处 `uses:`，升级就是各改一行。

### 作业超时

每个**普通** `runs-on` 作业都写了 `timeout-minutes`，卡住的构建不会一直占着运行器：

| 工作流 | 作业与超时（分钟） |
| --- | --- |
| `ci.yml` | web 15、desktop 15、go 15 |
| `build.yml` | prepare 10、build 45、aggregate 15、docker 30、docker_bundle 15 |
| `release.yml` | verify 10、release 20 |
| `publish-image.yml` | verify 15、publish 20 |

通过 `uses:` 调用的可复用工作流作业（`build.yml` 里的 `ci`、`release.yml` 里的 `build`）**不**加——GitHub 的语法不支持在调用作业上写 `timeout-minutes`，超时由被调用工作流自己的作业控制。

## 4. 锁文件与 npm 源

`web/package-lock.json` 与 `desktop/package-lock.json` 的 `resolved` 都指向
`registry.npmmirror.com`，美区运行器取不到。`npm ci` 只认锁文件里的 `resolved`，改 npm
的 registry 配置没用，所以每次安装前跑一次替换：

```bash
node .github/scripts/rewrite-lockfile-registry.mjs web/package-lock.json desktop/package-lock.json
```

- 只替换 `"resolved"` 里的主机名为 `registry.npmjs.org`，路径与 `sha512` 摘要不动——镜像站
  的 tarball 路径与 npmjs 一致，替换后 `npm ci` 仍按摘要校验内容。
- 替换只发生在运行器的工作区，**入库的锁文件保持原样**。
- 脚本会在替换后核对：没有残留镜像主机、文件仍是合法 JSON、条目数不变；找不到可替换的
  地址就直接失败（锁文件来源变了要有人看一眼）。

所有安装都带 `--ignore-scripts`：测试与打包都不需要依赖的后置脚本（桌面端测试用 Node
mock 替换 `electron`，不需要下载 Electron 二进制）。

## 5. 产物清单

一次构建产出 18 件产物：17 件平台产物（3 个平台 × 3 件 + 2 个 Linux 平台 × 4 件，Linux 多
一件节点工具归档）+ 1 件通用离线说明包；加 `SHA256SUMS` 共 19 件进草稿 Release。文件名由
`.github/scripts/release-manifest.mjs` 一处决定：

| 平台-架构 | 独立 Web 服务 | 桌面端安装器 | 节点工具（仅 Linux） |
| --- | --- | --- | --- |
| mac-arm64 | `luwu-<版本>-darwin-arm64.tar.gz` | `LuWu-<版本>-mac-arm64.dmg`、`LuWu-<版本>-mac-arm64.zip` | — |
| mac-x64 | `luwu-<版本>-darwin-amd64.tar.gz` | `LuWu-<版本>-mac-x64.dmg`、`LuWu-<版本>-mac-x64.zip` | — |
| win-x64 | `luwu-<版本>-windows-amd64.zip` | `LuWu-<版本>-win-x64.exe`、`LuWu-<版本>-win-x64.zip` | — |
| linux-x64 | `luwu-<版本>-linux-amd64.tar.gz` | `LuWu-<版本>-linux-x64.AppImage`、`LuWu-<版本>-linux-x64.deb` | `luwu-node-<版本>-linux-amd64.tar.gz` |
| linux-arm64 | `luwu-<版本>-linux-arm64.tar.gz` | `LuWu-<版本>-linux-arm64.AppImage`、`LuWu-<版本>-linux-arm64.deb` | `luwu-node-<版本>-linux-arm64.tar.gz` |

服务包用 Go 的 `goos/goarch` 三元组命名，桌面包用 electron 的平台/架构叫法，两者一眼可分。

镜像的东西**不在这 19 件里**：它们是单独一个产物包（见 §8），原生产物一个字节都不动。

### 节点工具归档（仅 Linux）

托管节点要用 `luwu-node`（见 [docs/installation/managed-nodes.md](installation/managed-nodes.md)），
以前得自己装 Go 编一份。现在 Linux 目标的发布产物里直接带一件
`luwu-node-<版本>-linux-<amd64|arm64>.tar.gz`（`pack-server.mjs` 与同架构的服务包一起产出）：

- **真实编译**：`CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -o luwu-node ./cmd/luwu-node`
  ——纯 Go 静态二进制，不带 `-tags webui`（节点工具没有页面），与服务包共用一套交叉编译环境。
- **成员平铺、只有两件**：带可执行位的 `luwu-node` 与 `LICENSE`，没有子目录、没有绝对路径。
- **名字与服务包区分开**：前缀是 `luwu-node-`，不是 `luwu-`；托管节点只支持 Linux amd64 /
  arm64，所以非 Linux 目标不产出这一件，`nodeArchiveName()` 对它们直接失败。
- **每个架构一件、各归各的平台 artifact**：`luwu-linux-x64` 带 amd64 的归档，`luwu-linux-arm64`
  带 arm64 的归档；并入汇总时按 `platformFileNames` 逐件核对，撞名即失败。

### 同版本离线说明包

每个平台都额外带一件 `luwu-guide-<版本>.tar.gz`（`.github/scripts/pack-guide.mjs`）：

- **收哪些文件**：`docs/installation`、`docs/usage`、`docs/operations` 三个目录下的**全部 `.md` 与 `.html`**
  （递归，跳过隐藏文件），归档里保持仓库中的相对路径，例如 `docs/usage/nested/deep.md`；
  `docs/usage/interaction-swimlane.html`（交互流程泳道图）因此在离线包里也能直接用浏览器打开。
  三个目录一个都不能少，每个目录至少一篇 `.md` / `.html`，否则打包直接失败。
- **入口**：`docs/installation/README.md`，必须在包里且不是空文件。
- **名字只有版本号**，不带平台与架构：说明与平台无关，五个平台打出来的是同一份内容。
- **只用 Node 内置 zlib**，自己在 Node 里写 tar 头（ustar 格式、0644、mtime 归零、成员按路径
  排序、gzip 头写死字面量），不调 `tar` / `7z` / PowerShell——五个运行器走同一份代码，
  同一个提交打出来的字节完全相同（`zlib.deflateRawSync` + 自算 CRC32 与 ISIZE 尾）。
- **每个平台的 artifact 都带一份同名包**：平台 Actions 产物里也能直接取到同版本说明；
  汇总时这五份同名包**安全去重**只留一份（见 §7）。

### 独立 Web 服务（内嵌前端）

```bash
npm --prefix web ci --ignore-scripts --no-audit --no-fund
npm --prefix web run build          # 生成 web/dist
go build -tags webui -trimpath ...  # -tags webui 让 web/dist 编进二进制
```

- `-tags webui` 是关键：带这个标签构建，`web/webui.go` 才生效，页面与 `/api/v1` 同源；
  不带标签的构建对页面路径返回 503 并说明构建方法（`web/webui_noui.go`）。
- 打包用 `tar -czf`（Unix）与 PowerShell `Compress-Archive`（Windows），脚本
  `.github/scripts/pack-server.mjs` 把两个平台的差别收在一处，工作流里只有一行。
- **保权限**：tar 保留可执行位，解包即用；汇总校验会用 `tar -tvzf` 逐件确认 `luwu` 上是
  `-rwx` 开头的权限行，权限丢了就失败（zip 在 Windows 上不需要权限位）。

### 桌面端安装器

```bash
node desktop/scripts/pack-release.mjs --os mac --arch arm64
```

脚本内部只做一件事：用 electron-builder 出安装器，并且**明确 `--publish never`**、
**不签名、不公证**：

- `--publish never` 写死在命令行里；同时清空 `CSC_LINK`、`CSC_KEY_PASSWORD`、
  `APPLE_ID`、`APPLE_API_KEY`、`GH_TOKEN`、`GITHUB_TOKEN` 等变量，并设
  `CSC_IDENTITY_AUTO_DISCOVERY=false`，运行器上就算有钥匙串身份也用不上。
- 打包前核对 `desktop/package.json`：`build.publish` 必须是 `null`、
  `mac.identity` 必须是 `null`、`win.signAndEditExecutable` 必须是 `false`、不许出现
  `notarize` / `certificateFile` 之类的字段；任何一条被改过就直接失败。
- 打包后核对 `desktop/dist`：预期的安装器一件不少、一件不空；出现名字对不上的
  `LuWu-*` 文件（例如少了 `-x64`）就失败。
- **macOS 打包失败重试**：GitHub 的 macOS 运行器偶发 `hdiutil: couldn't eject "disk2" -
  Resource busy`（dmgbuild 报 `Unable to detach device cleanly`），会让整条 Release 失败。
  `pack-release.mjs` 只在 mac 目标上、`electron-builder` 退出码非 0 时最多再试 2 次（共 3 次
  尝试），每次重试前清掉 `desktop/dist`、退避 3 秒 × 第几次（3s、6s）；进程起不来不重试，
  其他平台失败就是失败。

### 为什么产物名要写死

electron-builder 的默认命名对 x64 会省略 `-x64`，于是 macOS 上会出现
`LuWu-0.2.5.dmg` 与 `LuWu-0.2.5-arm64.dmg` 并排——分不清架构，两个架构还可能互相覆盖。
所以 `artifactName` 里的版本、平台、架构全部写成字面量，只留 `${ext}` 给 electron-builder：

```
LuWu-<版本>-<平台>-<架构>.${ext}
```

## 6. 版本号

版本号有三个来源，规则只有一份（`.github/scripts/semver.mjs`）：

| 场景 | 来源 | 规则 |
| --- | --- | --- |
| 版本标签 | `v0.2.5` | 必须 `v` 开头，后面是**严格**语义化版本：`MAJOR.MINOR.PATCH`，可带 `-rc.1` 形式的预发布后缀；不许前导零（`01.2.3`）、不许 build metadata（`+abc`）、不许 `v1.2` |
| 手动/被复用调用 | `inputs.version` | 同上，但不带 `v` 前缀 |
| 构建分支 | `desktop/package.json` | 清单里已经定死的版本 |

标签或输入的版本号只经**环境变量**进入脚本（`TAG` / `REQUESTED_VERSION`），绝不拼进命令行。
解析出的版本写进 `desktop/package.json` 与 `desktop/package-lock.json`
（`.github/scripts/set-desktop-version.mjs`），因为 electron-builder 的版本来自清单，
不改清单打出来的包还是清单里的旧版本号。写版本号时会核对 `electron` 与 `electron-builder` 仍是
精确锁定的版本，防止顺手改坏工具链。

## 7. 汇总校验

每个平台的产物先传成一份 artifact（`luwu-<平台>-<架构>`，保留 7 天），汇总作业把它们
**按平台分目录**下载下来（`pattern: luwu-*`，**不用** `merge-multiple`），再由
`.github/scripts/collect-release-files.mjs` 并入 `build/release` 并做安全去重，最后逐条核对：

- **安全去重**：五个平台各带一份同名的 `luwu-guide-<版本>.tar.gz`。并入时先核对每个平台
  目录都带着自己的那几件产物（服务包 + 安装器，Linux 还带一件节点工具归档）和一份说明包
  （少一件、多一件都失败）；同名说明包逐份**比内容**（解包后按条目名与字节比对），
  一致才只留一份（去重掉四份），**不一致直接失败**——绝不会「谁最后解出来就留谁」。
  用 `merge-multiple` 一步兜在一起就没有这道核对了，同名包会在解包时互相覆盖。压缩后的
  字节哈希不参与判断：zlib 版本不同可能压出不同字节，但条目内容必须一致。
- **精确齐套**：预期 18 件（17 件平台产物 + 1 件说明包；Linux 多两件节点工具归档），
  少一件、多一件、名字不符都失败。预期清单来自 `release-manifest.mjs`，不是从产物反推出来的。
- **格式签名**：gzip、zip、PE（`MZ`）、ELF、ar（deb）按文件头核对，dmg 核对文件尾的
  `koly` 签名——空壳或错格式过不去。
- **归档内容**：`tar -tzf` / `tar -tvzf` 确认服务包里 `luwu` 带可执行位、`LICENSE` 在；
  `unzip -Z1` 确认 Windows 服务包里有 `luwu.exe`，桌面 zip 里有 `LuWu.app/` 或 `LuWu.exe`；
  节点工具归档的成员必须**正好**是平铺的 `luwu-node`（带可执行位、非空）与 `LICENSE`
  （非空）——多一件、少一件、子目录都失败；
  说明包按 tar 逐条解出来核对——只许有 `docs/installation`、`docs/usage`、`docs/operations`
  三个目录之下的 `.md` 与 `.html`，三个目录都要有内容，入口 `docs/installation/README.md` 必须在且非空。
  说明包只有几百字节到几 KB，所以不套二进制产物那 1024 字节的下限，它的门槛是内容本身。
- **成员路径**：服务包与节点工具归档逐个成员名核对——不许绝对路径（`/…`、`C:…`）、不许
  `..` 往上跳（路径穿越）、不许反斜杠、不许子目录、不许重名。解包后只会在当前目录落下两个
  文件，不会往目录外面写。
- **`SHA256SUMS`**：按文件名排序生成（18 行，说明包与节点工具归档都在内），写完立刻按它
  自己再核一遍（行数、文件名集合、每一条摘要重新算）。发布作业在上传前还会再跑一次
  `sha256sum -c --strict SHA256SUMS`。

汇总产物传成 `luwu-<版本>-bundle`，**保留 7 天**（`retention-days: 7`）：正式产物只在
草稿 Release 里，Artifacts 只是这次发布的短期中转。

## 8. 镜像归档：同一个 bundle，四件平铺的上下文

镜像**不在**原生产物那 19 件里，它跟着 `build.yml` 在汇总校验之后单独跑，最后合并成
**单独一个** artifact `docker-luwu-<版本>`：

| 文件 | 是什么 |
| --- | --- |
| `luwu-<版本>-docker-amd64.tar.gz` | `docker save \| gzip` 出来的 linux/amd64 镜像 |
| `luwu-<版本>-docker-arm64.tar.gz` | `docker save \| gzip` 出来的 linux/arm64 镜像 |
| `compose.yaml` | 取自 `deploy/docker/compose.yaml`（#41 提供），平铺 |
| `docker.md` | 取自 `docs/installation/docker.md`（#41 提供），平铺 |
| `DOCKER-SHA256SUMS` | 上面四件的 SHA-256，按文件名排序，写完立刻自核 |

- **原生运行器**：amd64 在 `ubuntu-24.04`、arm64 在 `ubuntu-24.04-arm`，各跑各的，不做
  跨架构模拟。
- **最小构建上下文**：`prepare-docker-context.mjs` 把上下文凑成**四件平铺**——从这次构建
  里那个已校验的 `luwu-<版本>-linux-<amd64|arm64>.tar.gz` 解出 `luwu` 与 `LICENSE`，加上
  `deploy/docker/entrypoint.sh` 与 `deploy/docker/Dockerfile`。上下文里没有 `.git`、没有
  `web/`、没有 `desktop/`、没有 `node_modules`，多一件少一件都失败；只按成员名解出那两件，
  不整包解开。Dockerfile 里必须有 `RUN apk`（#41 的约定），少了直接失败。
- **镜像里的 luwu 不另编一次**：它就是同一次构建、同一个 bundle 里那一份。
- **OCI 标注**：`org.opencontainers.image.source` = `https://github.com/yarek-huang/LuWu`、
  `org.opencontainers.image.revision` = `github.sha`、`org.opencontainers.image.version` =
  本次版本。三个都用 `docker build --label` 写在命令行上，不依赖 Dockerfile 里的 ARG。
  真实版本同时用 `--build-arg LUWU_VERSION=<版本>` 传进 Dockerfile（#41 的约定，参数名写在
  `docker-manifest.mjs` 一处），所以镜像自己声明的 version 与命令行上的 `--label` 是同一个值，
  不靠 Dockerfile 里的默认值（`ARG LUWU_VERSION`，当前是 `0.2.5`）。本仓库是 SHA-256 对象格式，`github.sha` 与
  `repos/<repo>/commits/v<版本>` 给出的提交号都是 64 位，`assertRevision` 认 40 位与 64 位两种。
- **只 inspect / save，绝不运行**：`docker image inspect` 核对架构、非 root `10001`、
  健康检查（`Healthcheck.Test` 不是 `NONE`）、OCI 标注与入口，然后 `docker save | gzip`。
  全程没有 `docker run`、没有 `docker exec`、没有 `docker compose up`——CI 里不启动产品。
- **本地标签** `luwu:<版本>-amd64` / `luwu:<版本>-arm64`，归档名
  `luwu-<版本>-docker-<架构>.tar.gz`；名字都在 `.github/scripts/docker-manifest.mjs` 一处定。
- 每个架构的中间 artifact 叫 `docker-luwu-<版本>-<架构>`（前缀是 `docker-` 而不是
  `luwu-`：汇总作业按 `luwu-*` 下载原生 19 件，两者绝不能撞在一起）。合并作业按架构分目录
  下载（不用 `merge-multiple`），一件一件核对后再并入，最后生成 `DOCKER-SHA256SUMS` 并自核。
- **合并完就核（`docker_bundle` 作业）**：`docker compose -f build/docker/bundle/compose.yaml
  config --quiet` 只解析那份 `compose.yaml`，确认它是 docker compose 认得的配置（不创建、
  不启动任何容器）；接着 `VERSION=<版本> REVISION=<github.sha>` 跑
  `verify-docker-assets.mjs --dir build/docker/bundle`，把两架构归档**真的 `docker load`
  回来再 `docker image inspect`**——文件集合精确、摘要对得上、架构与文件名一致、版本与提交
  就是这个版本与这次构建、非 root `10001`、健康检查在位。两处都只解析 / 只 `load` 与
  `inspect`：不运行镜像、不启动产品。

## 9. 正式发布之后才推 GHCR

`publish-image.yml` 是推镜像的**唯一**入口，触发条件只有 `release: published`——也就是
**人**把草稿 Release 改成公开的那一刻。CI、Build、草稿 Release 都拿不到 `packages` 权限，
所以那三步里不可能推镜像。

1. **严格校验版本**：标签经 `TAG` 环境变量交给 `resolve-version.mjs`，不是 `v` 加严格
   semver 就停。
2. **只下同一个版本的资产**：`gh release download` 按精确文件名取那五件
   （两个 `luwu-<版本>-docker-<架构>.tar.gz`、`compose.yaml`、`docker.md`、
   `DOCKER-SHA256SUMS`），先 `sha256sum -c --strict DOCKER-SHA256SUMS`，再算一次
   **`DOCKER-SHA256SUMS` 文件本身**的 SHA256 作为校验作业的输出 `sums`。
   推送作业**第二次下载**后、**登录之前**先把这个文件自己的摘要与 `sums` 比对（不一致就
   `exit 1`），再复核清单、再跑一次 `verify-docker-assets.mjs --dir dist` 严格核对预期文件
   （目录里正好是那五件，多一件少一件都失败）。两次下载之间附件被换过——哪怕换成另一份
   自洽的清单——都走不下去，不会从改过的附件继续推。
3. **核对架构 / 版本 / 提交**：`verify-docker-assets.mjs` 把每份归档 `docker load` 回来
   再 `docker image inspect`：架构与文件名一致、`org.opencontainers.image.version` 就是这个
   版本、`org.opencontainers.image.revision` 就是标签指向的提交（提交号向
   `repos/<repo>/commits/v<版本>` 问，不靠猜），顺带再核一遍非 root `10001` 与健康检查。
4. **合成多架构**：逐架构推 `ghcr.io/yarek-huang/luwu:<版本>-amd64` / `-arm64` 拿到 digest，
   再用 `docker buildx imagetools create` 用两个 digest 合成**精确版本**的多架构清单
   `ghcr.io/yarek-huang/luwu:<版本>`——不是把两个标签凑一起，而是一个真正的 manifest list。
5. **浮动标签按最高稳定 SemVer 判定**：`latest`、`<major>.<minor>`、`<major>` 只在本次
   发布是「已公开稳定 Release 里版本最高的那个」时才打——`github.event.release.prerelease`
   为假、版本号本身不是语义版本预发布（`${VERSION#*-}` 等于 `$VERSION`，即没有 `-rc.1` 之类
   后缀），并且本次版本 `>=` 仓库里所有已公开稳定 Release 的最高版本。判定由
   `.github/scripts/should-tag-floating.mjs` 做：`publish-image.yml` 用
   `gh api --paginate repos/$GITHUB_REPOSITORY/releases` 取全部 Release 列表交给脚本，脚本
   只认 `vMAJOR.MINOR.PATCH` 的稳定标签并按 SemVer 数值比较（预发布标签不参与最高版本的
   比较）。**不再看 GitHub 的「latest release」指针**——它只认「时间上最近公开」的那个，补发
   旧版本时（如 0.2.4 公开后才把 0.2.3 的草稿转公开）它会让浮动标签倒挂回旧版本。
   两种预发布都被排除：GitHub 标了 prerelease 的不打，标签本身是语义版本预发布的也不打；
   补发旧版本因为低于最高稳定版本也不打。脚本里再拦一道——`FLOATING=true` 配带预发布后缀的
   版本会直接失败。
   **不同 Release 的推送排成一队**：`concurrency.group` 是固定组名 `luwu-ghcr-publish`
   （不跟着 `github.ref` 走），否则两个 Release 会各自判定再各自覆盖浮动标签；
   `cancel-in-progress: false`，推送不会中途被打断。
6. **认证只出现在推送作业**：`docker login ghcr.io` 只出现一次，用的就是
   `github.token`（`packages: write`），校验作业里没有它。不引用任何 `secrets.`。
7. **禁止执行镜像内容**：没有 `docker run`、没有 `docker exec`，也没有 `eval` 或
   `curl | sh` 之类的东西；标签与版本只经环境变量进脚本，且先过严格 semver 校验，
   任何东西都不拼进命令行。

## 10. 草稿 Release：不公开、不覆盖

`release.yml` 的发布作业只做一件事：

```bash
gh release view "$TAG" --repo "$GITHUB_REPOSITORY"   # 已存在（含草稿）→ 直接失败
gh release create "$TAG" --draft --verify-tag --title ... --notes-file notes.md release/* docker/*
```

- **永远草稿**：`--draft` 写死，脚本里没有 `gh release edit`、没有 `--latest`，全仓也没有
  任何把草稿改成公开的命令。是否公开由人决定。
- **只认已有标签**：`--verify-tag` 写死，标签不存在时 `gh` 自己就失败，不会顺手造一个标签
  出来；标签只由人推。
- **绝不覆盖**：先 `gh release view` 查同名 Release，存在就 `exit 1`；没有 `--clobber`、
  没有 `gh release delete`，不会删了重来，也不会改已有草稿的内容。
- **两包各自先复核**：原生产物按 `SHA256SUMS`、镜像产物包按 `DOCKER-SHA256SUMS` 各跑一次
  `sha256sum -c --strict`，两处都过了才创建草稿；两包一起作为附件挂上去。
- 只有 `verify`、`build` 都成功才会跑到这一步（`needs: [verify, build]`）。
- Release 正文写明产物未签名、未公证，以及各平台首次打开会遇到什么。
- 草稿阶段**不推镜像**：这个作业的权限只有 `contents: write`，连 `packages:` 都没有。

## 11. 明确不做的事

- 不在 CI 里启动产品：不跑 `luwu serve`、不启动 Electron、不连节点、不碰任何真实数据目录，
  也**不运行镜像**（只有 `docker build` / `inspect` / `save` / `load` / `tag` / `push`）。
- 不 `git push`、不触发别的仓库或工作流、不发 npm 包。
- 不签名、不公证、不发布、不把草稿改成公开。
- 不在测试、构建与草稿阶段推镜像：推 GHCR 只在人工正式发布之后由 `publish-image.yml` 做。
- 不引用任何秘密；不使用第三方 action（只用 `actions/*` 官方 action 与本地可复用工作流）。

## 12. 本地校验

```bash
# 工作流静态校验（读取 .github/workflows 下的文件）
go test ./internal/ci/

# 桌面端脚本与清单的静态/单元校验（不需要安装 Electron）
npm --prefix desktop test

# 说明包与汇总去重的单元校验（临时夹具，不需要 docs/ 三个目录在位）
node --test desktop/test/guide.test.js

# 工作流语法与语义检查（需要网络取 actionlint，走 go 的工具链）
export PATH="/Users/huangyk/private/github/LuWu/.git/luwu-dev/go/bin:$PATH" GOTELEMETRY=off
go run github.com/rhysd/actionlint/cmd/actionlint@latest
```

`internal/ci` 里断言的是本文档写下的每一条硬约束：触发条件不双跑、顶层只读、只有发布
作业能写、只有推送作业能写 `packages`、`--publish never` 与签名变量清空、`run` 步骤里没有
表达式插值、只钉官方 action 到精确版本、只用标准公开运行器（含 `ubuntu-24.04-arm`）、
每个普通 `runs-on` 作业都带 `timeout-minutes`（可复用工作流调用作业除外，GitHub 语法不支持）、
矩阵与产物清单一致、镜像只 `docker image inspect` / `docker save` 而绝不运行、浮动标签按最高
稳定 SemVer 判定（不再看 GitHub 的 latest release 指针；脚本对补发旧版 / 预发布不打、`FLOATING=true` 配
预发布版本直接失败）、文档在位。

## 13. 未在本轮验证的部分

本地只做了静态校验（见 [docs/acceptance/31.md](acceptance/31.md) 与
[docs/acceptance/42.md](acceptance/42.md)）。真实的 GitHub Actions 运行、五个平台的交叉
打包、镜像的实际构建与 GHCR 推送、产物的实际可运行性，都需要推到远端由人核对：本轮没有
推送、没有触发远端工作流，也没有在本地构建过镜像（`deploy/docker/*` 要等 #41 集成之后才有）。
