# 用 Docker 在 Ubuntu 上运行中央控制服务

[手册目录](README.md) · [Ubuntu 原生安装](server-linux.md) · [SSH 隧道](ssh.md) · [备份与只读恢复](../operations/backup.md) · [故障排查](../operations/troubleshooting.md)

这一页按 Ubuntu 22.04 / 24.04、Docker Engine 与 `docker compose` 插件编写，**离线优先**：安装全程只用一次从 GitHub Actions 下载来的文件，不需要外网、不需要 Go、Node.js 或数据库服务。当前是未签名的构建，**容器里的这一套还没有实机验证**（第 13 节）。

镜像里是：Alpine 3.25.1（多架构，amd64 / arm64 同一个索引）加已内嵌 Web 的 linux `luwu` 二进制，再加 `ca-certificates`、`git`、`openssh-client`、`wget` 四个系统包。进程以固定的非 root 账户 `10001:10001` 运行，只监听回环，数据在 `/var/lib/luwu`，一次性引导凭据只落在 tmpfs 的 `/run/luwu/bootstrap`。镜像里没有编译器、没有 Go 和 Node.js，也不下载任何源码——二进制是预编译好的。

**只在 Linux 上用。** 服务只监听回环地址（`--listen` 传非回环地址会直接报错），所以 `compose.yaml` 用宿主网络（`network_mode: host`）：容器里的 `127.0.0.1:7777` 就是宿主机的 `127.0.0.1:7777`。Docker Desktop 的 host 网络不等于宿主回环，macOS 与 Windows 请按 [macOS 服务](server-macos.md)、[Windows 服务](server-windows.md) 安装原生服务。

## 1. 取包与核对

登录 GitHub，可在 [LuWu Releases](https://github.com/yarek-huang/LuWu/releases) 直接下载正式发布的版本附件，或在 [LuWu Actions](https://github.com/yarek-huang/LuWu/actions) 成功的 **Build** 页面底部 **Artifacts** 下载对应版本的 `docker-luwu-<版本>` 产物（Actions 产物保留 7 天，过期需要重新构建；`CI` 只做检查，不产出安装包）。本页文件名以 0.2.5 举例。对应 Docker 部署的五件文件如下（Actions 下载需先解开外层 ZIP）：

| 文件 | 用途 |
| --- | --- |
| `luwu-0.2.5-docker-amd64.tar.gz` | x86_64 镜像归档；`docker load` 之后是 `luwu:0.2.5-amd64` |
| `luwu-0.2.5-docker-arm64.tar.gz` | ARM64 镜像归档；`docker load` 之后是 `luwu:0.2.5-arm64` |
| `compose.yaml` | 就是仓库里的 `deploy/docker/compose.yaml` |
| `DOCKER-SHA256SUMS` | 上面四件（两个归档、`compose.yaml`、本页）的校验和 |
| `docker.md` | 本页 |

把这五件放到服务器上的同一个空目录，在该目录打开终端。文件名以 0.2.5 举例，其他版本换成实际版本号。

这一页在 `docker-luwu-0.2.5` 里单独带一份 `docker.md`，只有本页，所以页内指向别的章节的相对链接在那一份里打不开；要跳转请用同一次构建的 `luwu-0.2.5-bundle` 里的离线手册（`luwu-guide-0.2.5.tar.gz`，见 [手册目录](README.md)），或直接看仓库在线版。

```bash
uname -m
# x86_64 → amd64；aarch64 或 arm64 → arm64
```

校验分两种。五件都在同一目录时一次校完：

```bash
sha256sum --check --strict DOCKER-SHA256SUMS
```

只留下了其中一两件时，按文件名过滤那一行再校：

```bash
awk '$2 == "luwu-0.2.5-docker-amd64.tar.gz" {print}' DOCKER-SHA256SUMS | sha256sum --check --strict -
awk '$2 == "compose.yaml" {print}' DOCKER-SHA256SUMS | sha256sum --check --strict -
```

只有看到所选文件名与 `OK` 才继续。缺条目、校验失败或文件来自不同构建，停下重新核对来源。校验和只能发现文件损坏，**不能代替开发者签名**——这些产物没有签名。

## 2. 导入镜像（离线）

```bash
docker load -i luwu-0.2.5-docker-amd64.tar.gz
docker image ls luwu
```

预期看到 `luwu` 与标签 `0.2.5-amd64`（ARM64 换成 `-arm64`，标签是 `0.2.5-arm64`）。`docker load` 不需要外网；镜像里的系统包已经打好，运行期不再下载任何东西。

## 3. 预创建宿主目录（一次性）

在放 `compose.yaml` 的目录里执行：

```bash
sudo install -d -m 0700 -o 10001 -g 10001 ./data ./backups
```

- `./data` 是数据目录，挂到容器的 `/var/lib/luwu`。服务要求数据目录 0700、库与备份文件 0600。
- `./backups` 只用于备份与只读恢复演练的输出，挂到容器的 `/var/backups/luwu`。
- **必须由宿主预创建**：容器以 `10001:10001` 运行且根文件系统只读，它不会（也不该）去 `chown` 宿主目录。属主或权限不对时容器会在启动服务之前停下，并打印该执行的那条命令。

数据目录放在本地磁盘，不要放进云同步目录或共享盘；不要两个容器指向同一个 `./data`。

## 4. 启动

**首选把镜像标签写进同目录的 `.env`**：`docker compose` 的 `up`、`run`、`logs` 每次都会读它，写一次，第 9 节的 `docker compose run --rm luwu backup` 也就跟着用同一个镜像。

```bash
grep -q '^LUWU_IMAGE=' .env 2>/dev/null || printf 'LUWU_IMAGE=luwu:0.2.5-amd64\n' >> .env
docker compose up -d
```

- **不要用 `>` 覆盖已有的 `.env`**（`echo … > .env` 会把你之前写在里面的别的设置一起抹掉）。上面那一行只在还没有 `LUWU_IMAGE` 时追加；已经有这一行就打开文件把值改成当前标签，同一份 `.env` 里只留一行。
- `compose.yaml` 默认镜像写的是 `ghcr.io/yarek-huang/luwu:0.2.5`（要等 `v0.2.5` 的 Release 人工公开后 `publish-image` 才会推这个标签；写这份手册时 GHCR 上已公开的最高版本标签是 `0.2.4`，见第 12 节）；离线安装或测试未发布构建时，用 `LUWU_IMAGE` 把它覆盖成本地 `docker load` 出来的镜像，ARM64 写 `luwu:0.2.5-arm64`。
- 只在前台写一次也可以：`LUWU_IMAGE=luwu:0.2.5-amd64 docker compose up -d`。但那个变量只跟着这一条命令——**后面每一条 `docker compose run` 都要自己再带上同样的前缀**，否则它会回到 `compose.yaml` 的默认镜像（离线环境或未发布版本就会拉取失败）。写进 `.env` 就没有这个坑。

查看状态与日志：

```bash
docker compose ps
docker compose logs --tail 20 luwu
```

日志走标准错误，里面只有服务日志。**一次性引导凭据不会出现在 `docker logs` 里**——入口脚本把带凭据的标准输出直接写进了 tmpfs 上的文件，`serve` 与 `restore` 两条路径都是如此。

### 托管接入节点（托管目录与 SSH 凭据引用）

`v0.2.3` 起 `serve` 默认启用[托管接入节点](managed-nodes.md)：容器里的默认托管目录是 `/var/lib/luwu/managed`，也就是宿主机上 `./data/managed`（已经由 `./data:/var/lib/luwu` 持久化，服务会在里面自动生成 `luwu-default` 钥匙与内置的 GitHub / Gitee `git_known_hosts`）。想用独立的宿主目录 `/srv/luwu-managed` 时按下面四步挂载并传 `--managed-nodes-dir`；不用托管能力就加 `--disable-managed-nodes`。注意容器根文件系统只读，重建容器也会把容器层里的东西丢掉，托管目录必须落在宿主挂载进来的卷上，不能指望容器自己保存。

`v0.2.4` 起不用手工改托管目录：节点页的「钥匙与主机信任」或项目页的「管理钥匙与主机信任」可以集中生成 / 删除受管 SSH 钥匙、保存 / 撤销 HTTPS 令牌、扫描并信任或移除已信任的 Git 主机公钥——容器里同样落在你这个挂载进来的托管目录上。

下面是把托管目录单独放在宿主机 `./managed` 的步骤（也是容器里用预置私钥、令牌文件的方式）：

1. 在宿主机（放 `compose.yaml` 的目录）准备托管目录与密钥目录，属主设为容器运行用户 `10001:10001`、权限 `0700`：

   ```sh
   sudo install -d -m 0700 -o 10001 -g 10001 ./managed ./managed/keys ./managed/packages
   ```

2. 把宿主机上预先准备好的**无口令** SSH 私钥放进 `./managed/keys/<name>`，权限 `0600`、属主 `10001:10001`：

   ```sh
   sudo install -m 0600 -o 10001 -g 10001 ./id_ed25519_node1 ./managed/keys/deploy_key
   ```

   私有 HTTPS 仓库的令牌文件同样放在托管目录里：`./managed/tokens/<name>`，`0600`、属主 `10001:10001`，第 1 行用户名、第 2 行令牌，格式见[托管节点](managed-nodes.md)第 1 节。

3. 在 `compose.yaml` 里挂载托管目录，并在 `command` 里传 `--managed-nodes-dir`（`compose.yaml` 的 `volumes` 与 `command` 旁边就有同样的注释示例）：

   ```yaml
   volumes:
     - ./managed:/srv/luwu-managed
     # 托管目录本身要可写：服务在这里写 known_hosts。密钥与软件包只读即可：
     - ./managed/keys:/srv/luwu-managed/keys:ro
     - ./managed/packages:/srv/luwu-managed/packages:ro
   ...
   command: ["serve", "--managed-nodes-dir", "/srv/luwu-managed"]
   ```

4. `docker compose up -d` 让新的 `command` 与挂载生效，然后在 Web UI 的「凭据引用」里只填**文件名**，例如 `deploy_key`：不写 `keys/` 前缀，也不写任何路径。不用密钥文件时才填 `agent`。

- 凭据引用是「引用」不是「值」：带路径、绝对路径或 `..` 的名字会被直接拒绝；私钥文件权限比 `0600` 宽（组或其他用户可读）也会被拒绝。
- **不要**为了省事把宿主机个人的 `~/.ssh` 整个目录挂进容器：那等于把操作员的全部私钥交给服务。只放这台节点要用的那一把。
- `agent` 在容器部署里通常用不了：`compose.yaml` 没有把宿主机的 `SSH_AUTH_SOCK` 传进容器，容器里默认那个 `SSH_AUTH_SOCK` 是空的。容器部署请用上面的密钥文件方式。
- 第一次启用需要重启服务（上面的 `up -d` 就是一次重启），之后新增托管连接不用再改配置。更多前置目录（`packages/`、`tokens/`、`git_ca_bundle.pem`）见[托管节点](managed-nodes.md)。

## 5. 取一次性引导凭据

**首选免重启实时签发**：

```bash
docker compose exec luwu luwu bootstrap
```

它向正在运行的服务要一张新的一次性引导凭据，直接打印在你当前这条 `docker compose exec` 的终端上：**不进 `docker logs`，也不写 `/run/luwu/bootstrap`**。所以无论容器刚启动还是已经运行多日，都不需要重启，也不需要重新 `up`；每签发一张，之前没用过的那张立即作废（同一时间只有一张有效）。凭据 30 分钟有效、只能用一次。

服务启动时还会自己打印一张「启动凭据」，放在 tmpfs 上的 `/run/luwu/bootstrap`（权限 0600、只有容器用户 `10001` 可读；路径写死在入口脚本里，没有可调的环境变量）。仍可以这样看：

```bash
docker compose exec luwu cat /run/luwu/bootstrap
```

- **首次登录前有效**：当这个安装还没有任何存活会话（刚初始化，或刚恢复的副本还没人登录过）时，启动凭据是「首次登录前有效，单次使用」的——它不会在 30 分钟后过期，而是在第一张会话建立（用引导凭据或登录口令）的那一刻作废。第一张会话建立后，下一次启动打印的就是普通的 30 分钟凭据。
- **已经用过的那一串，再 `cat` 一次还是同一串**——文件里放的是这次启动签发的值，读它不会签新的，也不会变成另一张。凭据过期或作废了就再 `docker compose exec luwu luwu bootstrap` 要一张新的（不用重启）、在已经登录的一端「生成配对凭据」接入另一端（5 分钟、一次性），或者安排重启后再取。
- **就在终端里看、当场用，不要再往别处存一份**：复制到宿主上的文件、粘进聊天或工单、写进命令行参数，都会让它多留一份（宿主文件、shell 历史、屏幕录制）。不要用 `docker logs` 找凭据——那里没有。

### 可选：管理员登录口令

不想每次都用一次性凭据，可以在服务器本机给这个安装设一个登录口令（之后登录页可以直接输口令登录，引导凭据仍然可用）：

```bash
docker compose exec -i luwu luwu password set     # 从标准输入读一行口令，不回显
docker compose exec -i luwu luwu password clear   # 清除口令，回到只用引导凭据
```

- 口令只从标准输入读（`-i` 让 stdin 进容器）：**命令行里没有 `--password` 这样的参数**，传了会被当作未知选项直接拒绝，免得口令留在 shell 历史与进程列表里。
- 长度 10 到 256 个字符（首尾空格也算口令的一部分）。口令只以 PBKDF2-HMAC-SHA256 的加盐哈希存在数据库里，日志、审计与备份里都没有明文。
- 口令登录连续失败 5 次会冷却 60 秒（429），冷却期间引导凭据照常可用。忘记口令时在服务器本机重新 `luwu password set` 即可覆盖（不需要旧口令）；恢复只读副本上不允许设置或清除口令。
- 会话默认 30 天有效、7 天不用才失效（宿主 `.env` 里的 `LUWU_SESSION_TTL` / `LUWU_IDLE_TTL` 可改）。

### 会话应急吊销

怀疑 Cookie 泄漏或笔记本丢失时：

```bash
docker compose exec luwu luwu session revoke-all
```

它立即撤销全部浏览器会话、ticket、配对凭据与未用的引导凭据，并轮换数据目录里的会话密钥（`./data/session.key`）；在线走本机管理通道，服务没运行时（`docker compose run --rm luwu session revoke-all`）直接拿数据目录锁离线完成。吊销之后按上面的方式重新取一张引导凭据登录。普通重启（`restart`）**不会**把已登录的会话踢掉——会话密钥在 `./data/session.key` 里。

## 6. 确认服务与页面

```bash
curl -fsS http://127.0.0.1:7777/api/v1/health
curl -fsS -o /dev/null -w '%{http_code} %{content_type}\n' http://127.0.0.1:7777/
docker compose ps
```

健康检查打的就是 `/api/v1/health`（容器内用 `wget` 每 30 秒一次），`docker compose ps` 应显示 `healthy`。首次正常安装应看到 `data.status` 为 `ok`、`read_only` 为 `false`，首页为 `200 text/html`。健康只说明控制服务可访问：`recovery` 表示 [只读恢复](../operations/backup.md) 副本。

## 7. 从 Mac 或其他电脑登录（SSH 转发）

容器用宿主网络，所以宿主机上的 `127.0.0.1:7777` 就是它。隧道命令与原生安装完全一样，见 [SSH 隧道](ssh.md)：

```bash
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:7777:127.0.0.1:7777 your-user@your-server
```

保持这个窗口开着，在客户端访问 `http://127.0.0.1:7777/api/v1/health`，对比 `installation_id`，再打开 `http://127.0.0.1:7777/` 用第 5 节的凭据登录。不需要给 `docker compose` 加端口发布，也不必开放服务器防火墙的 7777。

## 8. 版本切换与升级

换版本就是换镜像标签。数据在 `./data` 的 bind mount 里，`docker compose down`、`up -d` 都不会动它——这里没有匿名卷或命名卷需要清理。

```bash
docker load -i luwu-0.2.5-docker-amd64.tar.gz     # 新版本归档
docker compose stop luwu                          # 停机
# 备份与校验见第 9 节；这一步不要省
sed -i 's/^LUWU_IMAGE=.*/LUWU_IMAGE=luwu:0.2.5-amd64/' .env   # 只换这一行，不动 .env 里的其他设置
docker compose up -d
docker compose ps                                 # 应为 healthy
```

- `.env` 里还没有 `LUWU_IMAGE` 这一行时，用第 4 节那条 `grep … || printf … >> .env` 追加；**不要用 `echo … > .env` 覆盖**，那会把 `.env` 里已有的其他设置一起抹掉。
- 回退：把 `.env` 里的标签换回旧版本再 `up -d`。数据库迁移**只向前**，回退前请用第 9 节从旧版本做的那份备份恢复到新目录核对。
- 换版本、重启不会把已登录的浏览器踢掉：会话密钥保存在 `./data/session.key`（0600），普通重启复用它。每次启动仍会作废未用的旧引导凭据并发一张新的；需要让所有会话立即失效时用第 5 节的 `docker compose exec luwu luwu session revoke-all`。
- 不要为了「不中断」而同时起两个容器指向同一个 `./data`：数据目录锁会拒绝第二个实例（「数据目录已被另一个控制服务实例占用」）。

## 9. 备份、校验与只读恢复

与原生安装一样，备份期间服务必须停。`docker compose run --rm` 用同一份配置（只读根文件系统、非 root、同一批挂载）起一个一次性容器，镜像取自同一份 `.env` 里的 `LUWU_IMAGE`（第 4 节）——换版本时改的是那一行，`up` 与 `run` 一起换；只在命令行上临时给 `up` 换标签的话，这里的 `run` 会用回默认镜像。

```bash
docker compose stop luwu
stamp=$(date +%Y%m%d-%H%M%S)
docker compose run --rm luwu backup --out "/var/backups/luwu/$stamp"
docker compose run --rm luwu verify --from "/var/backups/luwu/$stamp"
docker compose start luwu
```

- `/var/backups/luwu` 就是宿主的 `./backups`，所以备份落在 `./backups/<stamp>`；目录必须不存在，`luwu backup` 自己建。
- 未给 `--data-dir` 时入口脚本用 `$LUWU_DATA_DIR`（默认 `/var/lib/luwu`）；要给别的目录就显式加 `--data-dir`。
- 只有 `verify` 通过才算备份可用。备份可能包含私有代码，放受限存储、按需加密并保留异机副本。
- 备份期间服务是停的；如果这次只做备份，`docker compose start luwu` 之后要重新取引导凭据。

只读恢复演练（**目标必须是新目录，不要覆盖原库**）：

```bash
docker compose stop luwu
stamp=20260101-120000                                   # 换成上一步的 $stamp
docker compose run --rm luwu restore \
  --from "/var/backups/luwu/$stamp" \
  --data-dir "/var/backups/luwu/restore-$stamp"
LUWU_DATA_DIR="/var/backups/luwu/restore-$stamp" LUWU_LISTEN=127.0.0.1:17778 docker compose up -d
docker compose exec luwu cat /run/luwu/bootstrap
curl -fsS http://127.0.0.1:17778/api/v1/health
```

- `restore` 也会打印一次性引导凭据，它同样只进容器里的 `/run/luwu/bootstrap`；`run --rm` 的容器一结束，那块 tmpfs 就没了。所以演练接下来用 `serve` 把恢复副本跑起来，用**那一次**启动的凭据登录。
- `restore` 的目标目录由它自己创建（0700、属主 10001），父目录 `./backups` 必须可写。
- 健康检查里 `installation_id` 应已变化、`mode` 为 `recovery`、`read_only` 为 `true`。用最近的引导凭据和独立的浏览器配置文件登录，抽查任务与交付记录。
- 核对完回到正式数据：`docker compose up -d`（不带那两个环境变量即可，容器会按默认配置重建）。

**恢复演练到只读核对为止。** 正式切换需要先确认原服务已停、没有残余执行、写入来源唯一，并由人确认激活。页面有激活舱（#64）：恢复副本的顶栏亮出「只读恢复模式」徽标，点开是实例诊断，勾选「我已核对恢复副本状态，确认退出恢复只读模式」并填写理由后点「激活为可写模式」即可退出（理由进审计）。不要直接改数据库，也不要把凭据写进命令行参数、历史或日志。

## 10. 安全重启与停止

```bash
docker compose restart luwu     # 重启：已登录会话保留（session.key 在 ./data），启动凭据重新签发
docker compose stop luwu        # 停止
docker compose start luwu       # 再启动
docker compose down             # 删除容器（不删 ./data 与 ./backups）
```

- 入口脚本最后一行是 `exec`，容器里的 PID 1 就是 `luwu` 本身，`docker stop` 的 SIGTERM 直接送到服务：它停止接受新请求、让已开始的短事务收尾、释放数据目录锁，预算 15 秒；compose 给了 30 秒（`stop_grace_period`）。
- 不要用 `docker kill`、`docker rm -f` 代替正常停止，也不要在服务运行时直接复制 `./data` 当备份。
- 不要删除 `.luwu.lock` 来「解锁」数据目录；进程退出时操作系统自己会释放它。
- 怀疑凭据泄漏时按这个顺序：`docker compose exec luwu luwu session revoke-all`（撤销全部会话与未用引导凭据并轮换会话密钥）→ 看 `docker compose logs luwu` 与审计里的 `session.*`、`installation.*` → 需要时按第 9 节从干净备份恢复到新目录。

## 11. 常见错误

| 现象 | 原因与下一步 |
| --- | --- |
| 容器启动即退出，日志说「数据目录 … 不存在」或属主不是 UID 10001 | 宿主目录没建或属主不对。执行第 3 节的 `sudo install -d -m 0700 -o 10001 -g 10001 ./data ./backups`。 |
| 日志说「私密运行时目录 /run/luwu 的属主/权限不对」 | `compose.yaml` 里的 tmpfs 挂载选项被改过：`/run/luwu` 需要 `mode=0700,uid=10001,gid=10001`。不要改成 1777 之类的宽权限——凭据就放在那里。 |
| `docker compose up` 卡在拉镜像 / `pull access denied` | 默认镜像在 GHCR（第 12 节）：若服务器无外网连接，或你填的是尚未正式发布 Release 的版本号，就会拉不到。离线安装或测试未发布构建时，把 `LUWU_IMAGE=luwu:0.2.5-amd64` 写进 `.env`（第 4 节）指向本地导入的镜像。 |
| `Exec format error` | 镜像架构与宿主 CPU 不符（`uname -m`）。amd64 宿主用 `-amd64` 归档，ARM64 宿主用 `-arm64`。 |
| `docker load` 后找不到镜像标签 | 用 `docker image ls luwu` 核对实际标签；镜像归档自带的标签就是 `luwu:0.2.5-amd64` / `luwu:0.2.5-arm64`。 |
| 健康状态 `unhealthy`，但日志看起来正常 | 先 `curl -fsS http://127.0.0.1:7777/api/v1/health`。若 `LUWU_LISTEN` 换过端口，健康检查会跟着走；若 `data.status` 是 `degraded`，看日志里的存储错误。 |
| 端口被占用 / `bind: address already in use` | 宿主机上已有程序占着 7777：`ss -ltnp \| grep 7777`。不要停未知进程，改用 `LUWU_LISTEN=127.0.0.1:17777` 并同步改隧道端口。 |
| 「数据目录已被另一个控制服务实例占用」 | 有另一个实例（原生安装或另一个容器）在用同一个 `./data`。停掉其中一个，保留锁文件。 |
| 健康正常但首页 503 | 镜像里应是内嵌 Web 的构建；确认用的是本页的 Docker 归档而不是自己编的 `luwu`。 |
| `403 HOST_NOT_ALLOWED` / Origin 被拒 | 直接访问回环 HTTP 地址，不要在中间放改写 `Host` 的反向代理，也不要为了「方便」加 `--allow-origin`。 |
| 401，引导凭据被拒 | 引导凭据一次性、每次启动都会作废旧凭据：首次安装（或恢复后还没人登录）的启动凭据在首次会话建立前一直有效，之后启动打印的是 30 分钟凭据；`luwu bootstrap` 实时签发的也是 30 分钟。**再 `cat` 一次还是同一串，不会变成新的**（文件里是这次启动签发的那一个）：用 `docker compose exec luwu luwu bootstrap` 实时签发一张（免重启），或在已登录的一端「生成配对凭据」接入另一端，或者安排重启后再取。 |
| 容器说「未知子命令 …」或「第一个参数 … 是选项」 | 入口脚本只接受 `serve`、`restore`、`backup`、`verify`、`bootstrap`、`session`、`password`、`version`、`help`，而且第一个参数必须是子命令，选项写在它后面（`docker compose run --rm luwu backup --out /var/backups/luwu/20260101-120000`）。不写子命令时 luwu 会默认 `serve` 并把一次性引导凭据打到标准输出，所以这类调用一律拒绝。 |
| `luwu bootstrap` 说控制服务未在运行 | 容器没在跑（`docker compose ps`），或 `LUWU_DATA_DIR` 指到了别的目录：管理文件 `.luwu.admin` 只在服务运行期间存在于数据目录里。 |
| `docker compose exec` 说容器没在运行 | 服务已退出或被停掉；先 `docker compose ps`，再看 `docker compose logs luwu`。 |
| 备份或恢复报权限错误 | `./backups` 也必须是 0700、属主 10001；恢复的目标目录必须是新目录。 |
| 托管节点连不上，日志说「凭据 `keys/<名字>` 权限 … 过宽，应为 0600」或「托管凭据目录 … 不可用」 | 托管目录没挂进容器、属主不对，或私钥权限比 0600 宽。宿主上执行 `sudo install -d -m 0700 -o 10001 -g 10001 ./managed ./managed/keys ./managed/packages` 与 `sudo install -m 0600 -o 10001 -g 10001 <私钥> ./managed/keys/<名字>`，确认 `compose.yaml` 挂了 `./managed:/srv/luwu-managed` 且 `command` 带 `--managed-nodes-dir /srv/luwu-managed`；凭据引用只填文件名（如 `deploy_key`），见第 4 节「托管接入节点（托管目录与 SSH 凭据引用）」。 |

## 12. GHCR 镜像：人工发布后推送（已公开 v0.2.4 及更早版本）

`compose.yaml` 的默认镜像是 `ghcr.io/yarek-huang/luwu:0.2.5`。**推送这条路已经接线**（#42 的 `publish-image.yml`），触发方式只有一种：**人工发布** GitHub Release（`release: published`）。人把草稿 Release 正式发布之后，它才核对同一个版本 Release 里的两架构归档，再合成多架构清单推 `ghcr.io/yarek-huang/luwu`（先推精确版本标签；浮动标签 `latest` / `<major>.<minor>` / `<major>` 只在本次版本是「已公开稳定版本里的最高 SemVer」时才更新）。草稿、标签推送、分支推送、PR 都触发不了它；`ci.yml`、`build.yml`、`release.yml` 拿不到 `packages` 权限，一个字节都推不出去。

写这份手册时的状态：`v0.2.2`、`v0.2.3`、`v0.2.4` 都已正式公开，`ghcr.io/yarek-huang/luwu:0.2.2` / `0.2.3` / `0.2.4` 的精确标签与 `linux/amd64` + `linux/arm64` 多架构清单都可匿名拉取。因为 `v0.2.3` 是在 `v0.2.4` 之后补公开的，而当时的浮动标签规则还是看 GitHub 的「latest release」指针（只认时间上最近公开的那个），浮动标签 `latest` / `0.2` / `0` 目前指向 `0.2.3`——**这是规则修复前的历史遗留，不是当前写入路径的行为**：`publish-image.yml` 的浮动判定已改为比较全部已公开稳定 Release 的最高 SemVer（#93），下一次正式发布（`v0.2.5` 公开后）会把 `latest` / `0.2` / `0` 指向当时最高的版本，再补发旧版本不会把浮动标签倒挂回去。

`v0.2.5` 还没有正式公开，GHCR 上也还没有 `ghcr.io/yarek-huang/luwu:0.2.5`。联网的 Ubuntu 服务器准备好 `compose.yaml` 与第 3 节的宿主目录后，跑已公开的版本（如 `v0.2.4`，把 `.env` 里 `LUWU_IMAGE=luwu:0.2.4-amd64` 或直接用 `ghcr.io/yarek-huang/luwu:0.2.4`）不配 `LUWU_IMAGE` 也能直接 `docker compose up -d`；跑 `v0.2.5`、离线环境或测试未发布的新版本构建时，仍走第 1、2、4 节的 `docker load` + `.env` `LUWU_IMAGE`。等 `v0.2.5` 的 Release 人工公开（`release: published`）之后，`publish-image.yml` 才会推 `ghcr.io/yarek-huang/luwu:0.2.5` 并更新浮动标签。

## 13. 还没验证的部分

- 上面每一步都是按源码、镜像定义与 Docker / compose 的公开行为写的，**没有在真机上跑过**：没有 `docker build`、没有 `docker load`、没有 `docker compose up`、没有真实 SSH 隧道联调。本轮只做静态校验（`internal/ci/docker_runtime_test.go`）。
- 宿主网络与 tmpfs 选项（`uid`/`gid`/`mode`）是按内核与 compose 的传递行为写的，Docker Desktop 上不成立，因此只声明支持 Linux。
- 真实的多机、真实节点与编码工具执行仍未验证，见 [多机与节点接入](node.md) 与 [安全配置](../operations/security.md)。
