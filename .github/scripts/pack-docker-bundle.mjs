#!/usr/bin/env node
// 合并镜像产物包：两架构镜像归档 + compose.yaml + docker.md + DOCKER-SHA256SUMS。
//
//   VERSION=0.1.0 node .github/scripts/pack-docker-bundle.mjs \
//     --from build/docker/platforms --dir build/docker/bundle
//
// 这是**单独一个** artifact（docker-luwu-<版本>），原生那 17 件产物一个字节都不动：
// 镜像的东西只在这个包里，原生产物的齐套校验照旧按 16 件 + SHA256SUMS 精确比对。
//
// 合并仍然是「一个架构一个架构地核对」：每个架构 artifact 必须正好带着自己那一份归档，
// 多一件少一件都失败；compose.yaml 与 docker.md 从仓库里取，平铺进来，不带上层目录。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { sha256 } from './verify-release-files.mjs';
import { assertSavedImageArchive } from './docker-image.mjs';
import {
  COMPOSE_FILE,
  COMPOSE_SOURCE,
  DOCKER_CHECKSUM_FILE,
  DOCKER_DOC_FILE,
  DOCKER_DOC_SOURCE,
  DOCKER_TARGETS,
  dockerArchiveName,
  dockerBundleAllNames,
  dockerBundleFileNames,
  dockerPlatformArtifactName,
} from './docker-manifest.mjs';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

function listFiles(dir) {
  return fs
    .readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name)
    .sort();
}

// 从仓库里取一件固定文件（compose.yaml / docs/installation/docker.md），平铺进包里。
function copyFromRepo(relative, targetName, dir) {
  const source = path.join(ROOT, relative);
  if (!fs.existsSync(source)) {
    throw new Error(`找不到 ${relative}：镜像产物包约定它由 #41 提供`);
  }
  const text = fs.readFileSync(source, 'utf8');
  if (text.trim() === '') {
    throw new Error(`${relative} 是空的`);
  }
  fs.writeFileSync(path.join(dir, targetName), text);
  return text;
}

// DOCKER-SHA256SUMS：按文件名排序，写完立刻按它自己再核一遍（行数、文件名集合、摘要）。
export function writeChecksums(dir, names) {
  const lines = [...names].sort().map((name) => `${sha256(path.join(dir, name))}  ${name}`);
  const checksumFile = path.join(dir, DOCKER_CHECKSUM_FILE);
  fs.writeFileSync(checksumFile, `${lines.join('\n')}\n`);

  const written = fs
    .readFileSync(checksumFile, 'utf8')
    .split('\n')
    .filter((line) => line.trim() !== '');
  if (written.length !== names.length) {
    throw new Error(`${DOCKER_CHECKSUM_FILE} 有 ${written.length} 行，应为 ${names.length} 行`);
  }
  for (const line of written) {
    const [digest, name] = line.split('  ');
    if (!/^[0-9a-f]{64}$/.test(digest ?? '') || !names.includes(name ?? '')) {
      throw new Error(`${DOCKER_CHECKSUM_FILE} 里的行不对：${line}`);
    }
    if (sha256(path.join(dir, name)) !== digest) {
      throw new Error(`${name} 的摘要与 ${DOCKER_CHECKSUM_FILE} 里写的不一致`);
    }
  }
  return written;
}

export function packBundle({ from, dir, version }) {
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });

  // 一个架构一个架构地核对：artifact 里只许有它自己那一份归档。
  for (const target of DOCKER_TARGETS) {
    const artifact = dockerPlatformArtifactName(version, target.arch);
    const source = path.join(from, artifact);
    if (!fs.existsSync(source) || !fs.statSync(source).isDirectory()) {
      const present = fs.existsSync(from) ? fs.readdirSync(from).sort() : [];
      throw new Error(`缺少镜像产物 ${artifact}：${from} 下应有各架构的 artifact（现有 ${present.join('、') || '空'}）`);
    }
    const expected = dockerArchiveName(version, target.arch);
    const present = listFiles(source);
    if (present.join('、') !== expected) {
      throw new Error(`镜像产物 ${artifact} 里应当只有 ${expected}，实际是 ${present.join('、') || '空'}`);
    }
    const archive = path.join(dir, expected);
    fs.copyFileSync(path.join(source, expected), archive);
    assertSavedImageArchive(archive, `linux/${target.arch} 镜像归档`);
  }

  const compose = copyFromRepo(COMPOSE_SOURCE, COMPOSE_FILE, dir);
  if (!compose.includes('luwu')) {
    throw new Error(`${COMPOSE_SOURCE} 里看不到 luwu：这不是给本服务的 Compose 文件`);
  }
  copyFromRepo(DOCKER_DOC_SOURCE, DOCKER_DOC_FILE, dir);

  const expectedFiles = dockerBundleFileNames(version);
  const presentFiles = listFiles(dir);
  if (presentFiles.join('、') !== expectedFiles.join('、')) {
    throw new Error(
      `镜像产物包应当是 ${expectedFiles.join('、')}，实际是 ${presentFiles.join('、') || '空'}`,
    );
  }

  const lines = writeChecksums(dir, expectedFiles);

  const all = listFiles(dir);
  const expectedAll = dockerBundleAllNames(version);
  if (all.join('、') !== expectedAll.join('、')) {
    throw new Error(`镜像产物包应当是 ${expectedAll.join('、')}，实际是 ${all.join('、') || '空'}`);
  }

  return { files: all, checksumLines: lines };
}

function main() {
  const argv = process.argv.slice(2);
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    const key = argv[index];
    const value = argv[index + 1];
    if ((key !== '--from' && key !== '--dir') || value === undefined) {
      throw new Error('用法：pack-docker-bundle.mjs --from <按架构分目录的下载目录> --dir <镜像产物包目录>');
    }
    options[key.slice(2)] = value;
  }
  if (!options.from || !options.dir) {
    throw new Error('用法：pack-docker-bundle.mjs --from <按架构分目录的下载目录> --dir <镜像产物包目录>');
  }

  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const report = packBundle({
    from: path.resolve(options.from),
    dir: path.resolve(options.dir),
    version,
  });

  for (const name of report.files) {
    console.log(`  + ${name}`);
  }
  console.log(`镜像产物包 ${dockerBundleAllNames(version).length} 件齐套，${DOCKER_CHECKSUM_FILE} 已生成并自核`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
