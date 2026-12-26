#!/bin/sh
# LuWu 中央控制服务容器的入口。
#
# 这个脚本只做三件事：核对宿主给的目录与私密运行时目录能不能用、把带凭据的标准
# 输出挡在 docker logs 之外、然后 exec 换成 luwu 自己。exec 是关键：PID 1 直接是
# luwu，SIGTERM 落到它手上而不是先被一层 shell 吃掉，`docker stop` 因此是一次
# 正常关闭（撤销会话、释放数据目录锁、15 秒内收尾）。
#
# 标准输出是凭据通道：`luwu serve` 与 `luwu restore` 都会把一次性引导凭据打到标准
# 输出。它只能落到 /run/luwu/bootstrap（tmpfs、0700、只有本用户可读），绝不能进
# docker logs。所以本脚本自己说的话一律走标准错误，标准输出只在 exec 那一行被重定向
# 到凭据文件——serve 与 restore 两条路径都是。
#
# 子命令是一张白名单，其余一律拒绝：
#   serve（默认）  启动服务，凭据 → /run/luwu/bootstrap
#   restore        只读恢复，凭据 → /run/luwu/bootstrap（随容器一起消失，见 docker.md）
#   backup         备份，未给 --data-dir 时用 $LUWU_DATA_DIR
#   verify         校验备份
#   bootstrap      向正在运行的服务实时签发一张一次性引导凭据（标准输出直接回到 exec 的终端，
#                  不进 docker logs，也不进凭据文件）
#   session        会话维护（revoke-all），未给 --data-dir 时用 $LUWU_DATA_DIR
#   password       管理员登录口令（set / clear），标准输入读口令，未给 --data-dir 时用 $LUWU_DATA_DIR
#   version、help  原样交给 luwu
#
# 为什么不把「其他」原样交给 luwu：cmd/luwu 的 run() 在第一个参数以 - 开头时把子命令
# 当成 serve。`docker compose run --rm luwu --data-dir …` 于是变成一次服务启动，一次性
# 引导凭据直接打到标准输出——在这里就是 docker logs。所以第一个参数是选项、或者是不
# 认识的命令，都在这里停下，一个字节都不往下传。
set -eu

# 权限一律收在 077：exec 那一行的重定向因此创建出 0600 的凭据文件，luwu 自己建的
# 库、备份与恢复目录也一样（与 systemd 单元的 UMask=0077 一致）。放在最前面，是因为
# backup / verify 这些不碰凭据的路径同样会写文件。
umask 077

LUWU_BIN=/usr/local/bin/luwu
DATA_DIR=${LUWU_DATA_DIR:-/var/lib/luwu}
LISTEN=${LUWU_LISTEN:-127.0.0.1:7777}
LOG_LEVEL=${LUWU_LOG_LEVEL:-info}
# 凭据文件写死在 tmpfs 上的这一个路径，不留可调项：换成别处就等于把凭据写到宿主目录、
# 可写卷或者别人读得到的地方。目录由文件路径推出来，两者不会各说各的。
BOOTSTRAP_FILE=/run/luwu/bootstrap
BOOTSTRAP_DIR=$(dirname "$BOOTSTRAP_FILE")
HOST_HINT="sudo install -d -m 0700 -o 10001 -g 10001 ./data"

fail() {
    printf 'luwu 容器入口：%s\n' "$1" >&2
    exit "${2:-1}"
}

# 数据目录由宿主预创建（compose 的 ./data）。根文件系统只读，容器不会替你 chown，
# 所以属主、权限不对就在这里停下说清楚，不要带着坏权限往下跑——SQLite 会以
# 「打不开 / 数据目录已被占用」之类的样子失败，那些信息都指不到真正的原因。
require_data_dir() {
    if [ ! -d "$DATA_DIR" ]; then
        fail "数据目录 $DATA_DIR 不存在。请在宿主上预创建：$HOST_HINT"
    fi
    owner=$(stat -c %u "$DATA_DIR" 2>/dev/null || printf '未知')
    if [ "$owner" != "$(id -u)" ]; then
        fail "数据目录 $DATA_DIR 的属主是 UID ${owner}，不是容器用户 $(id -u)。请在宿主上执行：sudo chown 10001:10001 ./data && sudo chmod 0700 ./data"
    fi
    if [ ! -w "$DATA_DIR" ]; then
        fail "数据目录 $DATA_DIR 不可写。请在宿主上执行：sudo chmod 0700 ./data"
    fi
}

# 私密运行时目录是 tmpfs（compose 里挂的 /run/luwu）。它必须是本用户所有、0700：
# 凭据只落在这里，别的进程不该看得见。tmpfs 的属主来自挂载选项，所以这里核对
# 不过就直接说挂载选项少了什么。
require_bootstrap_dir() {
    if [ ! -d "$BOOTSTRAP_DIR" ]; then
        fail "缺少私密运行时目录 ${BOOTSTRAP_DIR}：compose 里的 tmpfs 挂载没有生效"
    fi
    owner=$(stat -c %u "$BOOTSTRAP_DIR" 2>/dev/null || printf '未知')
    if [ "$owner" != "$(id -u)" ]; then
        fail "私密运行时目录 $BOOTSTRAP_DIR 的属主是 UID ${owner}，不是容器用户 $(id -u)：tmpfs 需要 uid=$(id -u),gid=$(id -g),mode=0700"
    fi
    mode=$(stat -c %a "$BOOTSTRAP_DIR" 2>/dev/null || printf '未知')
    if [ "$mode" != "700" ]; then
        fail "私密运行时目录 $BOOTSTRAP_DIR 的权限是 ${mode}，应为 700：凭据只给本用户读"
    fi
}

# 凭据文件：先删掉上一次留下的（restart 不一定换掉 tmpfs），再确认这里写得进去。
# 上面那条 umask 077 让 exec 那一行的重定向创建出 0600 的文件。
prepare_bootstrap() {
    require_bootstrap_dir
    rm -f "$BOOTSTRAP_FILE"
    if ! ( : > "$BOOTSTRAP_FILE" ) 2>/dev/null; then
        fail "无法在 $BOOTSTRAP_DIR 里创建凭据文件 $BOOTSTRAP_FILE"
    fi
    rm -f "$BOOTSTRAP_FILE"
}

command_name=${1:-serve}
if [ $# -gt 0 ]; then
    shift
fi

case "$command_name" in
serve)
    require_data_dir
    prepare_bootstrap
    # 标准输出重定向到凭据文件：一次性引导凭据与「已就绪」那一行都进不去 docker logs。
    # 标准错误留在原地，普通日志照常由 docker logs 收走。
    exec "$LUWU_BIN" serve --data-dir "$DATA_DIR" --listen "$LISTEN" --log-level "$LOG_LEVEL" "$@" >"$BOOTSTRAP_FILE"
    ;;
restore)
    # 恢复也会打印一次性引导凭据，同样只能进凭据文件。恢复目标是 --data-dir 指定的
    # 空目录，不由这里代填（见 docker.md 的演练步骤）。
    prepare_bootstrap
    exec "$LUWU_BIN" restore --log-level "$LOG_LEVEL" "$@" >"$BOOTSTRAP_FILE"
    ;;
backup)
    require_data_dir
    has_data_dir=false
    for arg in "$@"; do
        case "$arg" in
        --data-dir | --data-dir=*) has_data_dir=true ;;
        esac
    done
    if [ "$has_data_dir" = true ]; then
        exec "$LUWU_BIN" backup --log-level "$LOG_LEVEL" "$@"
    fi
    exec "$LUWU_BIN" backup --data-dir "$DATA_DIR" --log-level "$LOG_LEVEL" "$@"
    ;;
verify)
    exec "$LUWU_BIN" verify "$@"
    ;;
bootstrap)
    # 标准输出不重定向：`docker compose exec luwu luwu bootstrap` 的凭据要直接回到
    # 管理员手里。它只存在于这次 exec 的终端，不进 docker logs，也不写凭据文件。
    require_data_dir
    has_data_dir=false
    for arg in "$@"; do
        case "$arg" in
        --data-dir | --data-dir=*) has_data_dir=true ;;
        esac
    done
    if [ "$has_data_dir" = true ]; then
        exec "$LUWU_BIN" bootstrap "$@"
    fi
    exec "$LUWU_BIN" bootstrap --data-dir "$DATA_DIR" "$@"
    ;;
session)
    # 子命令在前（session revoke-all），--data-dir 补在后面：luwu 的子命令解析与
    # backup 一样按参数位置走。
    require_data_dir
    has_data_dir=false
    for arg in "$@"; do
        case "$arg" in
        --data-dir | --data-dir=*) has_data_dir=true ;;
        esac
    done
    if [ "$has_data_dir" = true ]; then
        exec "$LUWU_BIN" session "$@"
    fi
    exec "$LUWU_BIN" session "$@" --data-dir "$DATA_DIR"
    ;;
password)
    # 口令从标准输入读（`docker compose exec -i`），绝不从命令行参数读。
    require_data_dir
    has_data_dir=false
    for arg in "$@"; do
        case "$arg" in
        --data-dir | --data-dir=*) has_data_dir=true ;;
        esac
    done
    if [ "$has_data_dir" = true ]; then
        exec "$LUWU_BIN" password "$@"
    fi
    exec "$LUWU_BIN" password "$@" --data-dir "$DATA_DIR"
    ;;
version)
    # 版本号与用法文本本来就是给人看的，不是凭据，原样到终端。
    exec "$LUWU_BIN" version "$@"
    ;;
help | -h | --help)
    # -h 与 --help 也收成 help：cmd/luwu 的 run() 会把 `luwu --help` 当成 serve 去解析
    # 选项，这里直接给它子命令，免得走一遍服务那条路径。
    exec "$LUWU_BIN" help "$@"
    ;;
-*)
    # 第一个参数是选项而不是子命令。绝不能往下传：luwu 会把 --data-dir 这类首参数
    # 当成 serve 的选项，于是起一次服务、把一次性引导凭据打到标准输出。
    fail "第一个参数 ${command_name} 是选项，不是子命令。请写明子命令（serve、restore、backup、verify、bootstrap、session、password、version、help），选项写在子命令后面，例如 compose run --rm luwu backup --out /var/backups/luwu/20260101-120000" 2
    ;;
*)
    fail "未知子命令 ${command_name}。容器入口只接受 serve、restore、backup、verify、bootstrap、session、password、version、help：不写子命令时 luwu 会默认 serve 并把一次性引导凭据打到标准输出，所以这里一律拒绝" 2
    ;;
esac
