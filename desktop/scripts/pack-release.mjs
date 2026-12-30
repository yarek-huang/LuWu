#!/usr/bin/env node
// 发布用打包：只出安装器（mac dmg/zip、win nsis/zip、linux AppImage/deb），
// 明确不签名、不公证、不发布，也不运行产物。
//
//   VERSION=0.1.0 node scripts/pack-release.mjs --os mac --arch arm64
//
// 与 pack-unsigned.mjs 的分工：那个只出未签名目录（--dir），供本机核对；
// 这个出安装器，供 CI 汇总进草稿 Release。两者都不签名、不发布。
//
// 三件必须由这里钉死的事：
//   1. `--publish never`：electron-builder 绝不自己上传任何东西；
//   2. 关掉证书发现并清空签名/公证/发布相关的环境变量：不签名、不公证；
//   3. artifactName 里的版本号、平台、架构全部写成字面量：electron-builder 的默认命名
//      对 x64 会省略 -x64（macOS 上就是 LuWu-0.1.0.dmg 与 LuWu-0.1.0-arm64.dmg），
//      两个架构会撞名，也分不清谁是谁。

import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from '../../.github/scripts/semver.mjs';
import {
  desktopArtifactNames,
  desktopArtifactPattern,
  requestedTarget,
} from '../../.github/scripts/release-manifest.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const distDir = path.join(root, 'dist');
const stagingDir = path.resolve(root, '..', 'build', 'release');

// 安装器之外，electron-builder 可能顺手写出的附属文件（差分更新用的 .blockmap、
// 更新清单 .yml/.json）。它们不进发布包，也不该让“名字写错”的检查变得含糊。
const SIDECAR_EXTENSIONS = ['.blockmap', '.yml', '.yaml', '.json'];

function builderCLI() {
  const require = createRequire(import.meta.url);
  const pkgPath = require.resolve('electron-builder/package.json');
  const pkg = JSON.parse(fs.readFileSync(pkgPath, 'utf8'));
  const bin = typeof pkg.bin === 'string' ? pkg.bin : pkg.bin['electron-builder'];
  return path.join(path.dirname(pkgPath), bin);
}

// 清单里必须写死「未签名、不发布」。CI 不去改这些值，只核对它们还在。
export function assertUnsignedConfig(manifest, os) {
  const build = manifest.build ?? {};
  if (build.publish !== null) {
    throw new Error('package.json 的 build.publish 必须是 null：构建不许发布');
  }
  if (build.mac?.identity !== null) {
    throw new Error('package.json 的 build.mac.identity 必须是 null：不签名');
  }
  if (build.mac?.hardenedRuntime !== false || build.mac?.gatekeeperAssess !== false) {
    throw new Error('macOS 打包必须关掉 hardenedRuntime 与 gatekeeperAssess');
  }
  for (const key of ['certificateFile', 'certificateSubjectName', 'signingHashAlgorithms', 'notarize']) {
    if (build.mac?.[key] !== undefined) {
      throw new Error(`package.json 里不应出现签名/公证字段 build.mac.${key}`);
    }
  }
  if (build.win?.signAndEditExecutable !== false) {
    throw new Error('package.json 的 build.win.signAndEditExecutable 必须是 false：不签名');
  }
  for (const key of ['certificateFile', 'certificateSubjectName', 'signingHashAlgorithms']) {
    if (build.win?.[key] !== undefined) {
      throw new Error(`package.json 里不应出现签名字段 build.win.${key}`);
    }
  }
  if (os !== 'mac' && os !== 'win' && os !== 'linux') {
    throw new Error(`不支持的平台 ${os}`);
  }
}

// electron-builder 命令行：目标、架构、绝不发布，以及字面量的产物名模板。
export function electronBuilderArgs(cli, target, version) {
  return [
    cli,
    `--${target.os}`,
    ...target.installers,
    `--${target.arch}`,
    '--publish',
    'never',
    `-c.${target.os}.artifactName=${desktopArtifactPattern(target, version)}`,
  ];
}

// macOS 打包重试：GitHub 的 macOS 运行器偶发 hdiutil 卷被占用（dmgbuild 报
// 「Unable to detach device cleanly」），一次环境抖动就会让整条 Release 失败。
// 只在 mac 目标上重试：最多再试 2 次（共 3 次尝试），每次重试前清掉 desktop/dist
// 并短暂退避；其他平台失败就是失败，不重试。
export const MAC_PACK_ATTEMPTS = 3;
export const MAC_RETRY_BACKOFF_MS = 3000;

// packAttempts 是某平台允许的尝试次数：只有 macOS 重试。
export function packAttempts(os) {
  return os === 'mac' ? MAC_PACK_ATTEMPTS : 1;
}

// sleepSync 是同步退避：打包流程本身是同步的，这里不引入异步。
export function sleepSync(ms) {
  if (!(ms > 0)) {
    return;
  }
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

// packageWithRetry 一次一次地跑打包：每次先清理输出目录再调用 run()。
// 退出码非 0 时最多尝试 attempts 次（中间等 wait 退避）；进程根本起不来
// （run() 返回 error）不重试，直接报错。返回实际成功的那次是第几次。
export function packageWithRetry({ attempts, run, cleanup, wait, log = console.log }) {
  let last = null;
  for (let attempt = 1; attempt <= attempts; attempt += 1) {
    cleanup();
    last = run();
    if (last.error) {
      throw new Error(`electron-builder 无法执行：${last.error.message}`);
    }
    if (last.status === 0) {
      return attempt;
    }
    if (attempt < attempts) {
      log(`第 ${attempt} 次打包失败（退出码 ${last.status}），清理 desktop/dist 后重试`);
      wait(MAC_RETRY_BACKOFF_MS * attempt);
    }
  }
  throw new Error(`打包失败，退出码 ${last.status}`);
}

// 关掉所有签名、公证与发布相关的环境变量：即使运行器上有机器的钥匙串身份，也用不上。
export function unsignedEnv(base) {
  return {
    ...base,
    CSC_IDENTITY_AUTO_DISCOVERY: 'false',
    CSC_LINK: '',
    CSC_KEY_PASSWORD: '',
    WIN_CSC_LINK: '',
    WIN_CSC_KEY_PASSWORD: '',
    APPLE_ID: '',
    APPLE_APP_SPECIFIC_PASSWORD: '',
    APPLE_TEAM_ID: '',
    APPLE_API_KEY: '',
    APPLE_API_KEY_ID: '',
    APPLE_API_ISSUER: '',
    GH_TOKEN: '',
    GITHUB_TOKEN: '',
  };
}

// 产出核对：应有的一件不少，一件都不许落在别的名字上。
export function collectArtifacts(dir, expected) {
  const present = fs.readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name);

  const missing = expected.filter((name) => !present.includes(name));
  if (missing.length > 0) {
    throw new Error(`打包缺少预期产物：${missing.join('、')}；目录里现有：${present.sort().join('、')}`);
  }
  const stray = present.filter(
    (name) =>
      name.startsWith('LuWu-') &&
      !expected.includes(name) &&
      !SIDECAR_EXTENSIONS.some((extension) => name.endsWith(extension)),
  );
  if (stray.length > 0) {
    throw new Error(`打包产物名字不对（版本/平台/架构没有落到名字上）：${stray.sort().join('、')}`);
  }
  for (const name of expected) {
    const size = fs.statSync(path.join(dir, name)).size;
    if (size === 0) {
      throw new Error(`${name} 是空文件`);
    }
  }
  return expected.map((name) => ({ name, size: fs.statSync(path.join(dir, name)).size }));
}

function main() {
  const manifest = JSON.parse(fs.readFileSync(path.join(root, 'package.json'), 'utf8'));
  const version = assertSemver(manifest.version, 'desktop/package.json 的版本号');
  const requested = process.env.VERSION ?? '';
  if (requested !== '' && assertSemver(requested, '环境变量 VERSION') !== version) {
    throw new Error(`清单版本 ${version} 与本次构建版本 ${requested} 不一致：请先运行 set-desktop-version.mjs`);
  }

  const target = requestedTarget(process.argv.slice(2), process.env);
  assertUnsignedConfig(manifest, target.os);

  const expected = desktopArtifactNames(target, version);
  console.log(`目标：${target.os}-${target.arch}（${target.installers.join(' / ')}），版本 ${version}`);
  console.log(`预期产物：${expected.join('、')}`);

  let cli;
  try {
    cli = builderCLI();
  } catch (error) {
    console.error(`找不到 electron-builder：请先在 desktop/ 里执行 npm ci（${error.message}）`);
    process.exit(1);
  }

  const args = electronBuilderArgs(cli, target, version);
  console.log(`electron-builder ${args.slice(1).join(' ')}`);
  const used = packageWithRetry({
    attempts: packAttempts(target.os),
    cleanup: () => fs.rmSync(distDir, { recursive: true, force: true }),
    wait: sleepSync,
    run: () =>
      spawnSync(process.execPath, args, {
        cwd: root,
        stdio: 'inherit',
        env: unsignedEnv(process.env),
      }),
  });
  if (used > 1) {
    console.log(`打包在第 ${used} 次尝试成功（macOS 运行器偶发 hdiutil 占用，重试后通过）`);
  }

  const artifacts = collectArtifacts(distDir, expected);
  fs.mkdirSync(stagingDir, { recursive: true });
  for (const { name, size } of artifacts) {
    fs.copyFileSync(path.join(distDir, name), path.join(stagingDir, name));
    console.log(`  - ${name}（${size} 字节）已放入 build/release/`);
  }
  console.log('产物未签名、未公证、未发布；只有草稿 Release 由发布工作流创建。');
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
