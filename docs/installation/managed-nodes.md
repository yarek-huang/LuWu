# 从 SSH 接入托管节点

[节点接入方式](node.md) · [项目与仓库](../usage/project.md) · [安全说明](../operations/security.md)

从 `v0.2.3` 起，`luwu serve` **默认启用**托管目录（未显式指定 `--managed-nodes-dir` 时用 `<数据目录>/managed`；可用 `--disable-managed-nodes` 显式关闭）。启动时会在托管目录里自动生成默认的 `luwu-default` SSH 钥匙对（`keys/luwu-default` / `keys/luwu-default.pub`），并把 GitHub / Gitee 官方主机的 `git_known_hosts` 内置写进 `git_known_hosts`，第一次连主流 Git 主机不用先手工收集主机公钥。网页里可以直接复制这把受管钥匙的公钥、保存只写不回显的 HTTPS 令牌、在线扫描并确认自建 Git 主机的指纹，以及在分发前用「测试连接并获取分支」一键探测远端分支与 Tag（详见 [项目与仓库](../usage/project.md) 与 [Docker 部署](docker.md)）。

启用后，已获授权的操作员可以让中央服务通过 SSH 在指定账户下安装程序、分发代码。请使用独立的低权限账户和可信的节点，限制控制服务的网络访问范围。允许的工作根目录约束 LuWu 的仓库操作，不能代替操作系统对编码程序的权限隔离。

## 1. 准备中央目录

在控制机准备绝对路径的私有目录，例如 `/srv/luwu-managed`，只让服务账户访问。控制机需有 OpenSSH 客户端、`ssh-keyscan` 和 Git。节点需支持 Linux amd64 或 arm64、非交互 SSH、基本 POSIX 命令、摘要校验和可写可执行的用户目录。节点不用预装 LuWu 服务。目标用户需要有权在工作根目录下创建副本和独立工作树。

```text
/srv/luwu-managed/
  keys/                         外部 SSH 身份文件，按文件名引用
  tokens/                       私有 HTTPS / 白名单 HTTP 的令牌文件（0600，第 1 行用户名、第 2 行令牌）
  git_ca_bundle.pem             可选：HTTPS 用的自定义 CA 链，存在时替换系统信任库
  known_hosts                   服务维护的节点信任记录
  packages/
    linux-amd64/
      luwu-node                 静态节点工具
      luwu-node.sha256
      hc                        0.1.23 的 Linux 可执行文件
      hc.sha256
      hc.version
      git                       含 bin/git 的未压缩 tar 工具链
      git.sha256
      git.version
      codex                     对应架构的独立可执行文件
      codex.sha256
      codex.version
    linux-arm64/                仅在有对应节点时准备
```

节点工具直接用同版本发布产物里的独立归档，不用自己装 Go：`luwu-node-<版本>-linux-amd64.tar.gz` 与 `luwu-node-<版本>-linux-arm64.tar.gz` 各对应一个节点架构。归档里只有两件平铺的文件：可执行的 `luwu-node` 与 `LICENSE`。在空目录里解开，把 `luwu-node` 放进对应架构的 `packages/` 目录，再写入它的摘要。

```sh
ver=0.2.5
arch=amd64                      # arm64 节点换成 arm64，目录名与归档名同时换
tar -tzf "luwu-node-$ver-linux-$arch.tar.gz"   # 先看一眼成员，应当只有 luwu-node 与 LICENSE
mkdir -p unpack && tar -xzf "luwu-node-$ver-linux-$arch.tar.gz" -C unpack
pkg=/srv/luwu-managed/packages/linux-$arch
mkdir -p "$pkg"
install -m 0755 unpack/luwu-node "$pkg/luwu-node"
sha256sum "$pkg/luwu-node" | cut -d ' ' -f 1 > "$pkg/luwu-node.sha256"
```

解包前先核对 `SHA256SUMS`，并确认归档成员只有这两件、名字是平铺的相对路径——出现子目录、绝对路径或 `..` 就不要解包，也不要把归档直接解到 `packages/` 之外的目录。

也可以从 LuWu 仓库根目录自行构建与当前控制服务配套的节点工具（下面以 amd64 为例，arm64 目标同时替换目录名与 `GOARCH`）：这样得到的二进制与发布归档里的那一份同源，只是没有版本归档可查。

```sh
pkg=/srv/luwu-managed/packages/linux-amd64
mkdir -p "$pkg"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$pkg/luwu-node" ./cmd/luwu-node
sha256sum "$pkg/luwu-node" | cut -d ' ' -f 1 > "$pkg/luwu-node.sha256"
```

第三方软件（`hc` / `git` / `codex`）可以由管理员从受信任的发行渠道预置，也可以让服务在节点页「从 URL 下载并校验」在线拉取（下一节）。手工预置时先核对发行者和版本，再将每个文件对应的 64 位十六进制 SHA-256 摘要写入同名 `.sha256` 文件，具体版本号写入 `.version` 文件。`hc.version` 填 `0.1.23`。不要把下载脚本、npm 入口脚本或指向控制机文件的软链接当成可执行包。Git 工具链应包含目标系统所需的组件，并在干净的 Linux 环境验证 `bundle`、`checkout` 和 `worktree`。控制服务不负责给第三方程序补齐系统动态库。

### 受管包的在线拉取（#61）

节点页的「受管软件包」区块逐项列出 `hc` / `git` / `codex` 在 `amd64` 与 `arm64` 下的目录项：可用性、版本、SHA-256、来源（「手工预置」或「在线缓存」）、来源 URL 与抓取时间。每行的「从 URL 下载并校验」弹窗：

- 包名由该行固定；填包架构、包版本、包 HTTPS URL、包 SHA-256。
- 服务端校验：只接受 `https://` 且不带账号信息的地址（重定向最多 5 跳、每跳都必须是 https）；`sha256` 必须是 64 位十六进制；版本号不能为空、不能是 `latest`；`hc` 的版本固定为 `0.1.23`。
- 边下载边算摘要（上限 256 MiB），摘要一致才原子落盘为与手工预置相同的四件套（包文件、`.version`、`.sha256`、`.source.json`），此后列表里来源显示「在线缓存」，并带来源 URL 与抓取时间；同架构同名的包版本与摘要都对上且校验通过时直接复用、不重复下载。失败只清掉临时文件，不动已有的有效缓存。
- 不支持在线拉取 `luwu-node`（它从版本归档或源码构建取得，见上文）。
- 恢复只读副本上不提供拉取入口，写明「受管包在线拉取已禁用」。
- 拉取会写一条审计（只记来源主机，不记 URL 路径与查询串）与一条业务事件。

节点密钥文件权限设为 `0600`，界面只填文件名。使用 `agent` 时，必须让控制服务自身能访问对应 SSH agent。私有 HTTPS 的令牌文件放在 `DIR/tokens/<name>`，权限 `0600`：第 1 行是用户名，第 2 行是令牌，两行都不能为空或含控制字符，文件不超过 8192 字节；建议使用只读 scope 的令牌。直接把文件删除或改名即撤销：下一次 `resolve_source` / `fetch_bundle` 会立即失败，旧缓存也不会被另一个引用或匿名请求复用（镜像缓存按凭据引用隔离）。不要把私钥、口令或令牌填到连接引用、仓库 URL、版本号或日志里。

选择仓库来源时，请按下表准备。节点接入和仓库获取分别核实主机，两边的凭据可以独立撤销。

| 取得方式 | 需要准备什么 |
| --- | --- |
| 公开 HTTPS | 使用无凭据、无查询参数的仓库 URL，凭据引用留空 |
| 私有 HTTPS | 把用户名与只读令牌按两行写入 `DIR/tokens/<name>`（权限 `0600`），凭据引用填该文件名（如 `github_ro`）；留空则按公开匿名方式拉取 |
| 私有 SSH | 将带外确认的 Git 服务器主机公钥按 OpenSSH 格式放入 `DIR/git_known_hosts`，指定只读部署密钥的文件名或 `agent` |
| 受信任内网 HTTP（需启动白名单） | 启动服务时用 `--git-http-allow-host host:port` 精确放行（可重复；不支持通配符、子域或 `:80`/`:8080` 互配）。匿名拉取可留空凭据引用；需要认证时同样用 `DIR/tokens/<name>`（`0600`，两行格式）。凭据与代码会明文传输，仅限受信任内网 |
| 离线仓库 | 管理员预置在 `DIR/sources/` 下，填写实际仓库绝对路径，凭据引用留空 |

`v0.2.4` 起不必手工改托管目录：节点页的「钥匙与主机信任」、项目页分发抽屉里的「管理钥匙与主机信任」打开同一个管理抽屉，可集中生成 / 删除受管 SSH 钥匙、保存 / 撤销 HTTPS 令牌、扫描并把确认过的 Git 主机公钥加入信任，或把已信任的主机公钥移除。私钥与令牌正文永不回显；删除钥匙或撤销令牌后，引用它的分发与节点连接会在下一次使用时立即失败。

`DIR/git_ca_bundle.pem` 是可选的 HTTPS 自定义 CA 包。文件不存在时 git 沿用系统信任库；文件存在时必须能解析为托管目录内的普通文件，且一旦存在就**替换** git 的系统信任库（不是追加），所以请放入「系统根证书 + 企业根证书」的完整链。断开的软链、指向托管目录之外的软链或非普通文件都会让 HTTPS 来源直接失败，不会静默回退到系统 CA。

企业代理在控制服务进程环境里设置 `HTTPS_PROXY` / `NO_PROXY` 即可，Git 子进程会自动继承，无需（也不提供）界面配置项。SSH 传输不为代理破例：仍保持 `ProxyJump=none` 与 `-F /dev/null`，不会读取操作员的 SSH 配置或代理。明文 HTTP 来源会以「明文 HTTP」标注在分发审计摘要、作业步骤详情（`resolve_source`、`fetch_bundle`）与 bundle 来源说明里。

从中央获取仓库时需要在数据盘为 Git 缓存和临时 bundle 留出空间。缓存可能包含私有仓库的历史内容，应按源码的访问级别保护。静态 SSH 端点仍可用于连接与终端。远程工作树操作需要托管通道，服务不会在控制机上按远端路径创建副本。

## 2. 开启与关闭

`v0.2.3` 起无需加任何参数：`luwu serve` 默认使用 `<数据目录>/managed` 作为托管目录，并在启动时准备好 `keys/`、`tokens/`、默认 `luwu-default` 钥匙与内置的 GitHub / Gitee `git_known_hosts`。想把托管目录放到别处（如 `/srv/luwu-managed`），在 `serve` 参数后增加 `--managed-nodes-dir /srv/luwu-managed`；第一次启用需要重启服务，之后新增托管连接无需改静态配置。要彻底关掉托管节点与托管钥匙串，加 `--disable-managed-nodes`（不能与 `--managed-nodes-dir` 同用）。请保持原来的数据目录和回环监听设置。

### Docker 部署（compose）

容器根文件系统只读，重建容器也会丢掉容器层，所以托管目录放在宿主机上再挂进容器。容器以固定的 `10001:10001` 运行，宿主上的目录与私钥要先归它所有、权限收紧：

```sh
sudo install -d -m 0700 -o 10001 -g 10001 ./managed ./managed/keys ./managed/packages
sudo install -m 0600 -o 10001 -g 10001 ./id_ed25519_node1 ./managed/keys/deploy_key
```

`compose.yaml` 里挂上托管目录，并让 `command` 带上 `--managed-nodes-dir`（`deploy/docker/compose.yaml` 里有同样的注释示例）：

```yaml
volumes:
  - ./managed:/srv/luwu-managed
  # 托管目录本身要可写（服务在这里写 known_hosts）；密钥与软件包只读即可。
  - ./managed/keys:/srv/luwu-managed/keys:ro
  - ./managed/packages:/srv/luwu-managed/packages:ro
...
command: ["serve", "--managed-nodes-dir", "/srv/luwu-managed"]
```

界面「凭据引用」只填文件名（如 `deploy_key`），不写 `keys/` 前缀或路径；私有 HTTPS 仓库的令牌文件放 `./managed/tokens/<name>`（`0600`、属主 `10001:10001`），凭据引用同样只填文件名。不要把整个个人 SSH 目录（如 `~/.ssh`）交给容器；容器里默认也没有转发宿主机的 `SSH_AUTH_SOCK`，`agent` 在容器部署里通常用不了，推荐密钥文件方式。完整步骤见 [Docker 部署](docker.md)。

## 3. 从节点登记到派发

1. 在节点页指定 Linux、绝对工作根目录和唯一连接引用。填写 SSH 主机名或 IPv4、端口、用户、凭据引用。主机扫描只提供候选公钥，请通过独立渠道核对指纹后才确认。
2. 选择需要安装的包并查看装配步骤。程序位于节点用户的 `~/.local/share/luwu/bin` 下。装配成功后核对运行时身份和能力快照。
3. 如果 Codex / Claude Code / Pi 尚未登录，由用户在目标账户完成工具授权，再回到节点页发起可信检查。观测检查会探测三款编码 CLI 的可用性与版本，并检查凭据文件是否存在；页面「CLI 探测」列出每款的可用状态、版本与认证状态（观测没带上认证检查时写「认证：未报告」）。授权信息留在节点。不要用客户端自报代替检查。
4. 在项目中登记逻辑仓库，选择分发目标和工作根目录下的新路径。分发后核对完整提交、工作区状态和路径，再人工确认绑定。含子模块或 LFS 的仓库还需单独核实其实际内容。
5. 在任务中选择 Bot 和绑定，检查预检计划再确认派发。确认工作树位于正确的节点和目录。终端接管与任务验收仍需原有授权。

## 4. 异常与恢复

主机指纹变化时先联系节点管理员核实。包损坏时先核对来源、架构、版本及摘要。目标目录有未提交内容时保留现场，改用空闲目录。断线时先核查远端已执行的步骤，取消或超时都不能证明远端未执行。恢复副本保持只读，避免对同一节点启动两套可写控制服务。

托管配置和作业记录可能包含主机地址、仓库来源与凭据引用。保护数据库备份，并独立管理外部密钥、包目录、节点工具登录和代码副本。真实双机和付费工具联调仍待验证。
