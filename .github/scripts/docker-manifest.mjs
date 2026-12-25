// 镜像归档与 GHCR 推送的清单：一处定义。
//
// 名字在三个地方用到——build.yml 的 docker 作业（逐架构构建并 docker save）、
// build.yml 的 docker_bundle 作业（合并成镜像产物包）、publish-image.yml（正式发布后
// 合成多架构清单并推送）。工作流里的名字只是这里的影子，internal/ci 逐条核对两边一致。
//
// 两个架构各用**原生**的公开标准运行器：amd64 在 ubuntu-24.04、arm64 在 ubuntu-24.04-arm。
// 不做跨架构模拟，也不用自托管或大包运行器。

import { findTarget, serverArchiveName } from './release-manifest.mjs';

// OCI 标注：来源仓库、提交、版本。
//
// 三个都用 docker build 的 --label 写在命令行上，不依赖 Dockerfile 里的 ARG——#41 的
// Dockerfile 怎么传参都不会让标注空着或写错，集成时也不用为了标注改它。
export const OCI_SOURCE_URL = 'https://github.com/yarek-huang/LuWu';
export const OCI_LABEL_SOURCE = 'org.opencontainers.image.source';
export const OCI_LABEL_REVISION = 'org.opencontainers.image.revision';
export const OCI_LABEL_VERSION = 'org.opencontainers.image.version';

// 容器里跑的用户必须是 10001：不是 root，也不是随便什么非 root 账号。
export const IMAGE_UID = '10001';

// 本地镜像标签与 GHCR 仓库名分开写：前者只活在运行器上，后者才推到注册表。
export const LOCAL_IMAGE_REPOSITORY = 'luwu';
export const GHCR_IMAGE_REPOSITORY = 'ghcr.io/yarek-huang/luwu';

// 两个架构：docker 的叫法（amd64 / arm64）↔ 发布清单里的架构叫法（x64 / arm64）。
export const DOCKER_TARGETS = [
  { arch: 'amd64', runner: 'ubuntu-24.04', target: 'x64' },
  { arch: 'arm64', runner: 'ubuntu-24.04-arm', target: 'arm64' },
];

// 镜像产物包里的固定两件：Compose 文件与离线安装说明，都从仓库里取、平铺进去。
export const COMPOSE_SOURCE = 'deploy/docker/compose.yaml';
export const COMPOSE_FILE = 'compose.yaml';
export const DOCKER_DOC_SOURCE = 'docs/installation/docker.md';
export const DOCKER_DOC_FILE = 'docker.md';
export const DOCKER_CHECKSUM_FILE = 'DOCKER-SHA256SUMS';

// 最小构建上下文的四件：从服务包解出的 luwu 与 LICENSE，加上 #41 的入口脚本与 Dockerfile。
// 四件平铺，没有子目录，也没有仓库里的其他任何东西。
export const DOCKERFILE_SOURCE = 'deploy/docker/Dockerfile';
export const DOCKERFILE_FILE = 'Dockerfile';
export const ENTRYPOINT_SOURCE = 'deploy/docker/entrypoint.sh';
export const ENTRYPOINT_FILE = 'entrypoint.sh';
export const CONTEXT_FILES = ['Dockerfile', 'LICENSE', 'entrypoint.sh', 'luwu'];

// #41 的 Dockerfile 里写着 ARG LUWU_VERSION=0.1.0，约定「#42 按发布版本传进来」。
// 所以构建时把真实版本用 --build-arg 传进去，不靠 Dockerfile 里的默认值：镜像自己
// 声明的 org.opencontainers.image.version 与命令行上的 --label 因此是同一个值。
export const DOCKERFILE_VERSION_ARG = 'LUWU_VERSION';

export function dockerTarget(arch) {
  const target = DOCKER_TARGETS.find((candidate) => candidate.arch === arch);
  if (!target) {
    const known = DOCKER_TARGETS.map((candidate) => candidate.arch).join('、');
    throw new Error(`不支持的镜像架构 ${JSON.stringify(arch)}；只支持 ${known}`);
  }
  return target;
}

// 镜像里的 luwu 来自**这一次构建**的 Linux 服务包（已经过汇总校验），不另编一次二进制：
// 镜像与原生产物是同一个提交、同一次构建、同一个二进制。
export function sourceServerArchiveName(version, arch) {
  const target = dockerTarget(arch);
  return serverArchiveName(findTarget('linux', target.target), version);
}

// 本地镜像标签：luwu:<版本>-amd64 / luwu:<版本>-arm64。docker save 出来的归档里就是它。
export function dockerImageTag(version, arch) {
  dockerTarget(arch);
  return `${LOCAL_IMAGE_REPOSITORY}:${version}-${arch}`;
}

export function dockerArchiveName(version, arch) {
  dockerTarget(arch);
  return `luwu-${version}-docker-${arch}.tar.gz`;
}

// 每个架构作业上传的中间 artifact。前缀是 docker- 而不是 luwu-：汇总作业按 luwu-* 下载
// 原生 17 件，两者绝不能撞在一起（撞上就是「多出预期之外的产物」而失败）。
export function dockerPlatformArtifactName(version, arch) {
  dockerTarget(arch);
  return `docker-luwu-${version}-${arch}`;
}

// 合并后的镜像产物包：两架构归档 + compose.yaml + docker.md + DOCKER-SHA256SUMS。
export function dockerBundleArtifactName(version) {
  return `docker-luwu-${version}`;
}

// 镜像产物包里应当有的四件（不含 DOCKER-SHA256SUMS），按名字排序。
export function dockerBundleFileNames(version) {
  return [COMPOSE_FILE, DOCKER_DOC_FILE, ...DOCKER_TARGETS.map((target) => dockerArchiveName(version, target.arch))].sort();
}

// 镜像产物包里应当有的全部五件（含 DOCKER-SHA256SUMS），按名字排序。
export function dockerBundleAllNames(version) {
  return [...dockerBundleFileNames(version), DOCKER_CHECKSUM_FILE].sort();
}

// GHCR 上的名字：精确版本的多架构清单，以及推送时的逐架构中间标签。
export function ghcrPerArchTag(version, arch) {
  dockerTarget(arch);
  return `${GHCR_IMAGE_REPOSITORY}:${version}-${arch}`;
}

export function ghcrVersionTag(version) {
  return `${GHCR_IMAGE_REPOSITORY}:${version}`;
}

// 浮动标签：latest / <major>.<minor> / <major>。
//
// 只有**当前正式最新发布**才允许打（由 publish-image.yml 判定后经 FLOATING 传进来）。
// 预发布一律不许：否则 0.2.0-rc.1 一旦发布就把 stable 抢走了，而它并不是正式版。
export function floatingTags(version) {
  if (String(version).includes('-')) {
    throw new Error(`预发布版本 ${version} 不许打浮动标签：stable 只能由正式发布占用`);
  }
  const [major, minor] = String(version).split('.');
  return ['latest', `${major}.${minor}`, major];
}
