# LuWu 个人中央控制服务镜像（v0.1）。
#
# 构建上下文是平的，只有四件：`luwu`（已内嵌 Web 的 linux 可执行文件）、`LICENSE`、
# `entrypoint.sh` 与 `Dockerfile` 自己。所以下面每一条 COPY 都只写文件名：没有目录、
# 没有 `COPY .`——上下文里多一件、少一件、换成目录，构建当场就会失败（#42 负责把
# 这四件摊平放进构建上下文）。
#
# 这里没有 `# syntax=` 指令：那会让 BuildKit 先去 Docker Hub 拉一个前端镜像。本镜像的
# 约定是构建阶段除了 `apk add` 的系统包之外不下载任何外部内容，也不跑 `go build`、
# `npm`、`git clone`、`curl`——二进制是预编译好的，镜像里不构建、不取源码。
#
# 基镜像钉住 Alpine 3.25.1 的精确版本与多架构索引摘要（2026-12-16 取自 Docker Hub
# 官方 library/alpine 的 3.25.1 标签）。三件事一起定下来：受支持的分支、多架构
# （amd64 / arm64 同一个索引）、以及不会因为上游某天重打标签而悄悄换掉内容。
# 升级 Alpine 就是同时改这两处，并重跑一次 #42 的双架构构建。

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# 版本号只进标签，不参与构建；#42 按发布版本传进来。
ARG LUWU_VERSION=0.1.1
# BuildKit 的自动平台参数；老构建器里为空，架构核对就跳过（见下面的 RUN）。
ARG TARGETARCH

LABEL org.opencontainers.image.title="LuWu" \
      org.opencontainers.image.description="LuWu 个人中央控制服务（只监听回环、非 root、内嵌 Web）" \
      org.opencontainers.image.version="${LUWU_VERSION}" \
      org.opencontainers.image.source="https://github.com/yarek-huang/LuWu" \
      org.opencontainers.image.licenses="MIT"

# 只有这四个系统包，一个不多：
#   ca-certificates  HTTPS 与 git 需要根证书；
#   openssh-client   节点接入用的 ssh；
#   git              仓库操作；
#   wget             健康检查（GNU wget，busybox 自带的那个不带全部开关）。
# 没有编译器、没有 Go、没有 Node.js、没有数据库——运行时是单文件二进制。
RUN apk add --no-cache ca-certificates git openssh-client wget \
    && rm -rf /var/cache/apk/*

# 固定非 root 账户：UID/GID 10001。宿主的 ./data 必须由同一个 UID 预创建（见
# docker.md 第 3 节）——根文件系统只读，容器不会、也不该替你 chown 宿主目录。
RUN addgroup -S -g 10001 luwu \
    && adduser -S -D -H -u 10001 -G luwu -h /var/lib/luwu -s /sbin/nologin luwu \
    && mkdir -p /var/lib/luwu /var/backups/luwu \
    && chown 10001:10001 /var/lib/luwu /var/backups/luwu \
    && chmod 0700 /var/lib/luwu /var/backups/luwu

# 上下文里就这四件。LICENSE 按 MIT 要求随二进制一起分发。
COPY luwu /usr/local/bin/luwu
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
COPY LICENSE /usr/share/doc/luwu/LICENSE
RUN chmod 0755 /usr/local/bin/luwu /usr/local/bin/entrypoint.sh

# 二进制架构与目标架构对不上就直接失败，不让「amd64 的镜像里装着 arm64 的二进制」
# 混到运行期才以 Exec format error 的形式出现。ELF 头的 e_machine 在偏移 18 处两个
# 字节（小端）：0x3E00 是 x86-64，0xB700 是 AArch64。TARGETARCH 为空（老构建器）
# 时跳过核对，只记下实际架构。
RUN set -eu; \
    machine=$(od -An -tx1 -j18 -N2 /usr/local/bin/luwu | tr -d ' \n'); \
    want=""; \
    case "${TARGETARCH:-}" in amd64) want=3e00 ;; arm64) want=b700 ;; esac; \
    if [ -z "$machine" ]; then echo "无法读取 luwu 二进制的 ELF 头" >&2; exit 1; fi; \
    if [ -n "$want" ] && [ "$machine" != "$want" ]; then \
        echo "luwu 二进制的架构 $machine 与目标架构 $TARGETARCH（应为 $want）不一致" >&2; exit 1; \
    fi; \
    echo "luwu 二进制架构=$machine 目标架构=${TARGETARCH:-未指定}"

USER 10001:10001
WORKDIR /var/lib/luwu

# HOME 指向数据目录：根文件系统只读，指向别处只会让工具去写一个写不了的地方；
# 指向 /tmp（tmpfs）则是把家目录放到世界可写的目录里。数据目录是唯一的 0700
# 可写位置，今天也没有东西往里写点文件（git 的 GIT_CONFIG_GLOBAL 被钉在空设备上）。
#
# 凭据文件不在这里：它写死在入口脚本里的 /run/luwu/bootstrap，没有可调的环境变量。
# 那是一条「谁能读到凭据」的边界，不该由容器的环境变量决定。
ENV HOME=/var/lib/luwu \
    LUWU_DATA_DIR=/var/lib/luwu \
    LUWU_LISTEN=127.0.0.1:7777 \
    LUWU_LOG_LEVEL=info

# 服务只监听回环（cmd/luwu 的 requireLoopback 拒绝非回环地址），所以容器要走宿主
# 网络：端口发布转发到的是容器 IP，回环监听收不到。EXPOSE 只是文档，不参与发布。
EXPOSE 7777/tcp

# 入口脚本最后一行是 exec，PID 1 就是 luwu 自己：SIGTERM 直接送到服务手上。
STOPSIGNAL SIGTERM

# 健康检查打 /api/v1/health。用 GET 而不是 --spider：那一路由只声明了 GET。
# 端口跟着 LUWU_LISTEN 走，compose 改了监听端口，健康检查自动跟过去。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null "http://${LUWU_LISTEN}/api/v1/health" || exit 1

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["serve"]
