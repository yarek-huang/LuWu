#!/usr/bin/env node
// 最小构建上下文：把镜像要装的东西凑成一个**四件平铺**的临时目录。
//
//   VERSION=0.1.0 TARGET_ARCH=amd64 node .github/scripts/prepare-docker-context.mjs \
//     --release build/release --dir build/docker/context
//
// 上下文里只有四件：luwu、LICENSE（从这一次构建里已经校验过的 linux-<架构> 服务包解出来）、
// deploy/docker/entrypoint.sh、deploy/docker/Dockerfile。没有 .git、没有 web/、没有
// desktop/、没有 node_modules——docker build 看不到仓库里的其他任何东西，也就没有
// 「顺手把整个仓库塞进构建上下文」这种事。
//
// 镜像里的 luwu 不另编一次：它就是同一次构建、同一个 bundle 里那一份。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { listTarMembers, runCommand } from './docker-image.mjs';
import {
  CONTEXT_FILES,
  DOCKERFILE_FILE,
  DOCKERFILE_SOURCE,
  ENTRYPOINT_FILE,
  ENTRYPOINT_SOURCE,
  dockerTarget,
  sourceServerArchiveName,
} from './docker-manifest.mjs';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

// 服务包里就这两件，平铺；多一件少一件都说明包不是我们以为的那个。
const SERVER_MEMBERS = ['LICENSE', 'luwu'];

// 从服务包里解出 luwu 与 LICENSE。
//
// 先按清单核对成员与权限（luwu 必须带可执行位），再只解这两件——不 `tar -x` 整个包，
// 也就不存在「包里藏了个 ../ 路径」这种事。
export function extractServerBinary(archive, dir) {
  if (!fs.existsSync(archive)) {
    throw new Error(`找不到服务包 ${archive}：镜像的 luwu 必须来自这一次构建的 Linux 服务包`);
  }
  const members = listTarMembers(archive);
  const names = members.map((member) => member.name).sort();
  if (names.join('、') !== SERVER_MEMBERS.join('、')) {
    throw new Error(
      `服务包 ${path.basename(archive)} 里应当是 ${SERVER_MEMBERS.join('、')}，实际是 ${names.join('、') || '空'}`,
    );
  }
  const binary = members.find((member) => member.name === 'luwu');
  if (!/^-rwx/.test(binary.mode)) {
    throw new Error(`服务包 ${path.basename(archive)} 里的 luwu 没有可执行位（${binary.mode}）`);
  }
  runCommand('tar', ['-xzf', archive, '-C', dir, ...SERVER_MEMBERS]);
  for (const name of SERVER_MEMBERS) {
    if (!fs.existsSync(path.join(dir, name))) {
      throw new Error(`从 ${path.basename(archive)} 解不出 ${name}`);
    }
  }
  fs.chmodSync(path.join(dir, 'luwu'), 0o755);
  fs.chmodSync(path.join(dir, 'LICENSE'), 0o644);
}

// #41 的 Dockerfile 必须还是那个约定：装依赖的 RUN apk 在位，构建上下文就是四件平铺。
export function assertDockerfile(text) {
  if (!/^FROM\s+\S+/m.test(text)) {
    throw new Error('deploy/docker/Dockerfile 里没有 FROM');
  }
  if (!/RUN\s+apk\b/.test(text)) {
    throw new Error('deploy/docker/Dockerfile 里没有 RUN apk：运行镜像的依赖安装步骤不见了');
  }
  return true;
}

export function prepareContext({ releaseDir, dir, version, arch }) {
  dockerTarget(arch);
  const archive = path.join(releaseDir, sourceServerArchiveName(version, arch));

  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });

  extractServerBinary(archive, dir);

  const dockerfile = path.join(ROOT, DOCKERFILE_SOURCE);
  const entrypoint = path.join(ROOT, ENTRYPOINT_SOURCE);
  for (const source of [dockerfile, entrypoint]) {
    if (!fs.existsSync(source)) {
      throw new Error(`找不到 ${source}：最小构建上下文约定它由 #41 提供`);
    }
  }
  assertDockerfile(fs.readFileSync(dockerfile, 'utf8'));

  fs.copyFileSync(dockerfile, path.join(dir, DOCKERFILE_FILE));
  fs.chmodSync(path.join(dir, DOCKERFILE_FILE), 0o644);
  fs.copyFileSync(entrypoint, path.join(dir, ENTRYPOINT_FILE));
  // 入口脚本一律 0755：不管入库时是什么权限，镜像里的入口都得能直接执行。
  fs.chmodSync(path.join(dir, ENTRYPOINT_FILE), 0o755);

  const present = fs.readdirSync(dir, { withFileTypes: true });
  const notFiles = present.filter((entry) => !entry.isFile()).map((entry) => entry.name);
  const names = present.map((entry) => entry.name).sort();
  if (notFiles.length > 0 || names.join('、') !== CONTEXT_FILES.join('、')) {
    throw new Error(
      `构建上下文必须正好是四件平铺 ${CONTEXT_FILES.join('、')}，实际是 ${names.join('、') || '空'}` +
        (notFiles.length > 0 ? `（其中有非文件：${notFiles.join('、')}）` : ''),
    );
  }

  return { dir, archive: path.basename(archive), files: names };
}

function main() {
  const argv = process.argv.slice(2);
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    const key = argv[index];
    const value = argv[index + 1];
    if ((key !== '--release' && key !== '--dir') || value === undefined) {
      throw new Error('用法：prepare-docker-context.mjs --release <汇总产物目录> --dir <构建上下文目录>');
    }
    options[key.slice(2)] = value;
  }
  if (!options.release || !options.dir) {
    throw new Error('用法：prepare-docker-context.mjs --release <汇总产物目录> --dir <构建上下文目录>');
  }

  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const arch = process.env.TARGET_ARCH ?? '';
  const report = prepareContext({
    releaseDir: path.resolve(options.release),
    dir: path.resolve(options.dir),
    version,
    arch,
  });

  console.log(`构建上下文 ${report.dir} 就绪：${report.files.join('、')}（luwu 与 LICENSE 来自 ${report.archive}）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
