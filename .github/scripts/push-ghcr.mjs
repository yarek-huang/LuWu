#!/usr/bin/env node
// 把两架构镜像归档合成**一个**多架构清单，推到 ghcr.io/yarek-huang/luwu。
//
//   VERSION=0.1.0 REVISION=<标签指向的提交> FLOATING=true \
//     node .github/scripts/push-ghcr.mjs --dir dist
//
// 只在人工把草稿 Release 改成公开之后跑（publish-image.yml），CI、Build 与草稿都不推镜像。
//
// 顺序写死：
//   1. 每份归档 load 回来，再核一遍架构、版本、提交、非 root 与健康检查——推送之前
//      的最后一道核对，核对不过就一个字节都不推；
//   2. 逐架构推到 <仓库>:<版本>-amd64 / <版本>-arm64，拿到各自的 digest；
//   3. docker buildx imagetools create 用两个 digest 合成精确版本的多架构清单
//      <仓库>:<版本>——不是「把两个标签凑一起」，而是一个真正的 manifest list；
//   4. 浮动标签（latest / <major>.<minor> / <major>）**只在当前正式最新发布**才打，
//      由 FLOATING 传进来；预发布一律不许，stable 不能被预发布抢占。
//
// 全程不运行镜像：没有任何启动容器的调用，镜像里的内容一个字节都不执行。

import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { assertImageMetadata, docker, inspectImage, loadArchive } from './docker-image.mjs';
import {
  DOCKER_TARGETS,
  GHCR_IMAGE_REPOSITORY,
  dockerArchiveName,
  dockerImageTag,
  floatingTags,
  ghcrPerArchTag,
  ghcrVersionTag,
} from './docker-manifest.mjs';
import { assertRevision } from './build-docker-image.mjs';

// 推送之后取回 digest：RepoDigests 里挑本仓库那一条。
export function digestOf(ref) {
  const digests = JSON.parse(docker(['image', 'inspect', '--format', '{{json .RepoDigests}}', ref]));
  const match = (Array.isArray(digests) ? digests : []).find((item) => item.startsWith(`${GHCR_IMAGE_REPOSITORY}@sha256:`));
  if (!match) {
    throw new Error(`${ref} 推送后拿不到 digest：${JSON.stringify(digests)}`);
  }
  const digest = match.slice(match.indexOf('@') + 1);
  if (!/^sha256:[0-9a-f]{64}$/.test(digest)) {
    throw new Error(`${ref} 的 digest 形状不对：${digest}`);
  }
  return digest;
}

// 逐架构推送：本地标签 → GHCR 上的 <版本>-<架构> → docker push → digest。
export function pushPerArchitecture({ dir, version, revision }) {
  const pushed = [];
  for (const target of DOCKER_TARGETS) {
    const name = dockerArchiveName(version, target.arch);
    loadArchive(path.join(dir, name));
    const local = dockerImageTag(version, target.arch);
    assertImageMetadata(inspectImage(local), {
      version,
      revision,
      arch: target.arch,
      label: `推送前的 ${local}`,
    });
    const remote = ghcrPerArchTag(version, target.arch);
    docker(['tag', local, remote]);
    docker(['push', remote]);
    const digest = digestOf(remote);
    console.log(`  ✓ ${remote} → ${digest}`);
    pushed.push({ arch: target.arch, ref: remote, digest });
  }
  return pushed;
}

// 合成多架构清单。exact 是精确版本，floating 是当前正式最新发布才有的浮动标签。
export function composeManifest({ pushed, version, floating }) {
  const tags = [ghcrVersionTag(version)];
  if (floating) {
    tags.push(...floatingTags(version).map((tag) => `${GHCR_IMAGE_REPOSITORY}:${tag}`));
  }
  const args = ['buildx', 'imagetools', 'create'];
  for (const tag of tags) {
    args.push('--tag', tag);
  }
  for (const item of pushed) {
    args.push(`${GHCR_IMAGE_REPOSITORY}@${item.digest}`);
  }
  docker(args);
  for (const tag of tags) {
    console.log(`  ✓ 多架构清单 ${tag}`);
  }
  return tags;
}

function main() {
  const argv = process.argv.slice(2);
  let dir = '';
  for (let index = 0; index < argv.length; index += 2) {
    if (argv[index] !== '--dir' || argv[index + 1] === undefined) {
      throw new Error('用法：push-ghcr.mjs --dir <下载目录>');
    }
    dir = argv[index + 1];
  }
  if (dir === '') {
    throw new Error('用法：push-ghcr.mjs --dir <下载目录>');
  }

  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const revision = assertRevision(process.env.REVISION ?? '');
  const floating = (process.env.FLOATING ?? '') === 'true';
  if (!['true', 'false'].includes(process.env.FLOATING ?? '')) {
    throw new Error(`环境变量 FLOATING 只能是 true 或 false，实际是 ${JSON.stringify(process.env.FLOATING)}`);
  }
  // 预发布一律不许浮动：哪怕调用方传错了 FLOATING=true，这里也不放行。
  if (floating) {
    floatingTags(version);
  }

  const pushed = pushPerArchitecture({ dir: path.resolve(dir), version, revision });
  if (pushed.length !== DOCKER_TARGETS.length) {
    throw new Error(`只推了 ${pushed.length} 个架构，应为 ${DOCKER_TARGETS.length} 个`);
  }
  const tags = composeManifest({ pushed, version, floating });
  console.log(`已发布 ${tags.length} 个标签：${tags.join('、')}（全程没有运行镜像）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
