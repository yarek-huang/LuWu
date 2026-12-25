#!/usr/bin/env node
// 核对一个目录里的两架构镜像资产：build.yml 的 docker_bundle 作业（合并完就核）与
// publish-image.yml（正式发布后、推送之前）各跑一次，同一份脚本。
//
//   VERSION=0.1.0 REVISION=<这次构建的提交> \
//     node .github/scripts/verify-docker-assets.mjs --dir build/docker/bundle
//   VERSION=0.1.0 REVISION=<标签指向的提交> \
//     node .github/scripts/verify-docker-assets.mjs --dir dist
//
// 核对四件事，缺一不可：
//   1. 清单：目录里正好是镜像产物包那五件（多一件少一件都失败），DOCKER-SHA256SUMS
//      每一行都对得上；
//   2. 架构：每份归档 load 回来是 linux/amd64 或 linux/arm64，且与文件名一致；
//   3. 版本：OCI version 标注就是这个版本；
//   4. 提交：OCI revision 标注就是这个提交（不是别的提交构建出来的镜像）。
//
// 顺带把非 root 10001 与健康检查再核一遍——推送的镜像必须是能用的那一个。
// 全程只用 docker load 与 docker image inspect：不运行镜像里的任何东西，不启动产品。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { sha256 } from './verify-release-files.mjs';
import {
  assertImageMetadata,
  assertSavedImageArchive,
  inspectImage,
  loadArchive,
} from './docker-image.mjs';
import {
  DOCKER_CHECKSUM_FILE,
  DOCKER_TARGETS,
  dockerArchiveName,
  dockerBundleAllNames,
  dockerBundleFileNames,
  dockerImageTag,
} from './docker-manifest.mjs';
import { assertRevision } from './build-docker-image.mjs';

function listFiles(dir) {
  return fs
    .readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name)
    .sort();
}

// 清单：文件集合精确、行数精确、每一条摘要重新算。
export function assertChecksums(dir, version) {
  const expected = dockerBundleFileNames(version);
  const lines = fs
    .readFileSync(path.join(dir, DOCKER_CHECKSUM_FILE), 'utf8')
    .split('\n')
    .filter((line) => line.trim() !== '');
  if (lines.length !== expected.length) {
    throw new Error(`${DOCKER_CHECKSUM_FILE} 有 ${lines.length} 行，应为 ${expected.length} 行`);
  }
  const seen = [];
  for (const line of lines) {
    const [digest, name] = line.split('  ');
    if (!/^[0-9a-f]{64}$/.test(digest ?? '')) {
      throw new Error(`${DOCKER_CHECKSUM_FILE} 里的摘要格式不对：${line}`);
    }
    if (!expected.includes(name ?? '')) {
      throw new Error(`${DOCKER_CHECKSUM_FILE} 里出现了预期之外的文件：${name}`);
    }
    if (sha256(path.join(dir, name)) !== digest) {
      throw new Error(`${name} 的摘要与 ${DOCKER_CHECKSUM_FILE} 里写的不一致`);
    }
    seen.push(name);
  }
  if ([...seen].sort().join('、') !== expected.join('、')) {
    throw new Error(`${DOCKER_CHECKSUM_FILE} 里的文件集合不对：${seen.join('、')}`);
  }
  return expected;
}

export function verifyAssets({ dir, version, revision }) {
  assertRevision(revision);
  const expected = dockerBundleAllNames(version);
  const present = listFiles(dir);
  if (present.join('、') !== expected.join('、')) {
    throw new Error(
      `镜像资产应当是 ${expected.join('、')}，实际是 ${present.join('、') || '空'}`,
      );
  }
  assertChecksums(dir, version);

  const report = [];
  for (const target of DOCKER_TARGETS) {
    const name = dockerArchiveName(version, target.arch);
    const file = path.join(dir, name);
    const size = assertSavedImageArchive(file, `linux/${target.arch} 镜像归档`);
    loadArchive(file);
    const tag = dockerImageTag(version, target.arch);
    const checked = assertImageMetadata(inspectImage(tag), {
      version,
      revision,
      arch: target.arch,
      label: `${name} 里的 ${tag}`,
    });
    report.push({ arch: target.arch, name, size, user: checked.user });
    console.log(
      `  ✓ ${name}：linux/${target.arch}，User=${checked.user}，` +
        `version=${version}，revision=${revision}，${size} 字节`,
    );
  }
  return report;
}

function main() {
  const argv = process.argv.slice(2);
  let dir = '';
  for (let index = 0; index < argv.length; index += 2) {
    if (argv[index] !== '--dir' || argv[index + 1] === undefined) {
      throw new Error('用法：verify-docker-assets.mjs --dir <下载目录>');
    }
    dir = argv[index + 1];
  }
  if (dir === '') {
    throw new Error('用法：verify-docker-assets.mjs --dir <下载目录>');
  }

  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const revision = assertRevision(process.env.REVISION ?? '');
  const report = verifyAssets({ dir: path.resolve(dir), version, revision });
  console.log(`镜像资产核对通过：${report.length} 个架构，清单、架构、版本、提交全部对得上（没有运行镜像）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
