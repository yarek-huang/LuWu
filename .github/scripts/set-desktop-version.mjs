#!/usr/bin/env node
// 把发布版本写进桌面端清单与锁文件（只改工作区里的副本，不提交）。
//
// electron-builder 的版本来自 package.json 的 version，产物名里的 ${version} 也一样，
// 所以发布标签 v0.1.0 必须先落到清单上，否则打出来的包还叫 0.1.0。
// 锁文件里同名版本一并对齐，保证 npm ci 不会因为清单与锁文件版本不一致而报错。
//
// 版本号经环境变量 VERSION 进来，取值已经过 resolve-version.mjs 的严格校验；
// 这里再校验一次，绝不把没有验证过的字符串写进文件。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const desktop = path.join(root, 'desktop');

export function stampManifest(manifest, version) {
  return { ...manifest, version };
}

export function stampLockfile(lock, version) {
  const packages = { ...(lock.packages ?? {}) };
  const own = packages[''];
  if (own === undefined) {
    throw new Error('锁文件缺少 packages[""] 条目');
  }
  packages[''] = { ...own, version };
  return { ...lock, version, packages };
}

function readJson(file) {
  return JSON.parse(fs.readFileSync(file, 'utf8'));
}

function writeJson(file, value) {
  fs.writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`);
}

function main() {
  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');

  const manifestFile = path.join(desktop, 'package.json');
  const lockFile = path.join(desktop, 'package-lock.json');
  const manifestBefore = readJson(manifestFile);
  const lockBefore = readJson(lockFile);

  const pinnedElectron = manifestBefore.devDependencies?.electron;
  const pinnedBuilder = manifestBefore.devDependencies?.['electron-builder'];
  if (!/^\d+\.\d+\.\d+$/.test(pinnedElectron ?? '') || !/^\d+\.\d+\.\d+$/.test(pinnedBuilder ?? '')) {
    throw new Error('electron 与 electron-builder 必须精确锁版本（不带 ^ ~ 之类的范围）');
  }

  writeJson(manifestFile, stampManifest(manifestBefore, version));
  writeJson(lockFile, stampLockfile(lockBefore, version));

  // 写完立刻读回来核对：清单与锁文件的版本、锁死的工具链版本都必须如预期。
  const manifestAfter = readJson(manifestFile);
  const lockAfter = readJson(lockFile);
  if (manifestAfter.version !== version || lockAfter.version !== version || lockAfter.packages[''].version !== version) {
    throw new Error(`版本号写入失败：清单 ${manifestAfter.version}，锁文件 ${lockAfter.version}/${lockAfter.packages[''].version}`);
  }
  if (
    manifestAfter.devDependencies.electron !== pinnedElectron ||
    manifestAfter.devDependencies['electron-builder'] !== pinnedBuilder
  ) {
    throw new Error('写入版本号时工具链版本被改动，拒绝继续');
  }
  console.log(`desktop 版本已写成 ${version}（electron ${pinnedElectron}，electron-builder ${pinnedBuilder}）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
