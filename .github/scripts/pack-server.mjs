#!/usr/bin/env node
// 构建独立 Web 服务：Go 二进制内嵌 web/dist（-tags webui），再按平台打成 tar.gz / zip。
//
// 跨平台的脏活（go 的环境变量、tar 与 PowerShell 的差别）都收在这个脚本里，
// 工作流里只留一行 `node .github/scripts/pack-server.mjs --os mac --arch arm64`，
// 三种运行器的 shell 才不用各写一套。
//
// 产物落在 build/release/，文件名由 release-manifest.mjs 决定：
//   luwu-<version>-<goos>-<goarch>.tar.gz（Unix）/ .zip（Windows）
// tar 会保住可执行位，解包即用；zip 不需要权限位，Windows 上直接是可执行文件。

import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { requestedTarget, serverArchiveName, serverBinaryName } from './release-manifest.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

export const ARTIFACT_DIR = path.join('build', 'release');

// 内嵌构建：-tags webui 会让 web/webui.go 生效，把 web/dist 编进二进制。
export function goBuildArgs(binary) {
  return ['build', '-tags', 'webui', '-trimpath', '-o', binary, './cmd/luwu'];
}

export function goBuildEnv(target) {
  return {
    // 纯 Go 构建：modernc.org/sqlite 不需要 cgo，交叉编译因此不受宿主限制。
    CGO_ENABLED: '0',
    GOOS: target.goos,
    GOARCH: target.goarch,
  };
}

function run(command, args, options) {
  const result = spawnSync(command, args, { stdio: 'inherit', ...options });
  if (result.error) {
    throw new Error(`${command} 无法执行：${result.error.message}`);
  }
  if (result.status !== 0) {
    throw new Error(`${command} ${args.join(' ')} 失败，退出码 ${result.status}`);
  }
}

function createArchive(target, archivePath, stagingDir, entries) {
  if (target.goos === 'windows') {
    // Windows 运行器自带 PowerShell 的 Compress-Archive，不额外依赖 7z。
    const paths = entries.map((entry) => `'${path.join(stagingDir, entry)}'`).join(',');
    run('powershell.exe', [
      '-NoProfile',
      '-NonInteractive',
      '-Command',
      `Compress-Archive -Path ${paths} -DestinationPath '${archivePath}' -Force`,
    ]);
    return;
  }
  // -C 让归档里的路径是平铺的相对名，解包后就在当前目录。
  run('tar', ['-czf', archivePath, '-C', stagingDir, ...entries]);
}

export function main() {
  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const target = requestedTarget(process.argv.slice(2), process.env);

  // 内嵌构建的前提：前端产物必须已经构建出来，否则 go:embed 会直接失败。
  if (!fs.existsSync(path.join(root, 'web', 'dist', 'index.html'))) {
    throw new Error('web/dist 里没有前端产物：请先执行 npm --prefix web run build');
  }

  const stagingDir = path.join(root, 'build', 'server');
  const artifactDir = path.join(root, ARTIFACT_DIR);
  fs.rmSync(stagingDir, { recursive: true, force: true });
  fs.mkdirSync(stagingDir, { recursive: true });
  fs.mkdirSync(artifactDir, { recursive: true });

  const binary = serverBinaryName(target);
  console.log(`go build ${goBuildArgs(path.join(stagingDir, binary)).join(' ')}（${target.goos}/${target.goarch}）`);
  run('go', goBuildArgs(path.join(stagingDir, binary)), {
    cwd: root,
    env: { ...process.env, ...goBuildEnv(target) },
  });
  fs.copyFileSync(path.join(root, 'LICENSE'), path.join(stagingDir, 'LICENSE'));

  const archivePath = path.join(artifactDir, serverArchiveName(target, version));
  createArchive(target, archivePath, stagingDir, [binary, 'LICENSE']);

  const size = fs.statSync(archivePath).size;
  if (size === 0) {
    throw new Error(`${archivePath} 是空文件`);
  }
  console.log(`已生成 ${ARTIFACT_DIR}/${serverArchiveName(target, version)}（${size} 字节）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
