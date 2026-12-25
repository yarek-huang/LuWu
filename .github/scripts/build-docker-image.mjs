#!/usr/bin/env node
// 构建 linux/<架构> 的运行镜像，只做 inspect / save 校验，**不运行镜像**。
//
//   VERSION=0.1.0 TARGET_ARCH=amd64 REVISION=<github.sha> \
//     node .github/scripts/build-docker-image.mjs --context build/docker/context --dir build/docker
//
// 三件事，顺序写死：
//   1. docker build —— 上下文只有四件平铺（luwu、LICENSE、entrypoint.sh、Dockerfile）；
//      OCI 标注用 --label 写在命令行上（来源仓库、提交、版本），不依赖 Dockerfile 的 ARG；
//      真实版本同时用 --build-arg LUWU_VERSION 传进 Dockerfile（#41 的约定），
//      所以镜像自己声明的 version 标注与命令行上的 --label 是同一个值；
//   2. docker image inspect —— 核对架构、非 root 10001、健康检查、OCI 标注与入口；
//      这一步只看元数据，绝不启动容器；
//   3. docker save | gzip —— 导出成 luwu-<版本>-docker-<架构>.tar.gz，并核对它确实是
//      一个 gzip 包起来的镜像归档。
//
// 整个脚本里没有任何启动容器或执行镜像内容的调用。

import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import {
  assertImageMetadata,
  assertSavedImageArchive,
  docker,
  inspectImage,
  saveImage,
} from './docker-image.mjs';
import {
  CONTEXT_FILES,
  DOCKERFILE_VERSION_ARG,
  OCI_LABEL_REVISION,
  OCI_LABEL_SOURCE,
  OCI_LABEL_VERSION,
  OCI_SOURCE_URL,
  dockerArchiveName,
  dockerImageTag,
  dockerTarget,
} from './docker-manifest.mjs';

// 提交必须是完整的对象 ID：sha1 是 40 位、sha256 是 64 位，只认小写十六进制。
export function assertRevision(value) {
  const text = String(value ?? '');
  if (!/^([0-9a-f]{40}|[0-9a-f]{64})$/.test(text)) {
    throw new Error(`提交号不是完整的对象 ID：${JSON.stringify(text)}（应为 40 位或 64 位小写十六进制）`);
  }
  return text;
}

// docker build 的参数：一处拼好，测试可以直接对着它断言。
export function buildArgs({ context, version, arch, revision }) {
  return [
    'build',
    '--platform',
    `linux/${arch}`,
    '--file',
    path.join(context, 'Dockerfile'),
    // 版本号按 #41 的约定用 --build-arg 传进 Dockerfile，不靠里面的默认值。
    '--build-arg',
    `${DOCKERFILE_VERSION_ARG}=${version}`,
    '--tag',
    dockerImageTag(version, arch),
    '--label',
    `${OCI_LABEL_SOURCE}=${OCI_SOURCE_URL}`,
    '--label',
    `${OCI_LABEL_REVISION}=${revision}`,
    '--label',
    `${OCI_LABEL_VERSION}=${version}`,
    context,
  ];
}

export function assertContext(dir) {
  if (!fs.existsSync(dir) || !fs.statSync(dir).isDirectory()) {
    throw new Error(`构建上下文 ${dir} 不存在：先跑 prepare-docker-context.mjs`);
  }
  const present = fs.readdirSync(dir, { withFileTypes: true });
  const names = present.map((entry) => entry.name).sort();
  const notFiles = present.filter((entry) => !entry.isFile()).map((entry) => entry.name);
  if (notFiles.length > 0 || names.join('、') !== CONTEXT_FILES.join('、')) {
    throw new Error(`构建上下文必须是四件平铺 ${CONTEXT_FILES.join('、')}，实际是 ${names.join('、') || '空'}`);
  }
  return names;
}

export function buildImage({ context, dir, version, arch, revision }) {
  dockerTarget(arch);
  assertContext(context);

  console.log(`docker ${buildArgs({ context, version, arch, revision }).join(' ')}`);
  docker(buildArgs({ context, version, arch, revision }));

  const tag = dockerImageTag(version, arch);
  const config = inspectImage(tag);
  const checked = assertImageMetadata(config, { version, revision, arch, label: tag });
  console.log(
    `  ✓ ${tag}：linux/${config.Architecture}，User=${checked.user}，` +
      `健康检查 ${checked.healthcheck}，OCI 标注齐（source / revision / version）`,
  );

  const archive = path.join(dir, dockerArchiveName(version, arch));
  fs.mkdirSync(dir, { recursive: true });
  const tarPath = path.join(dir, `.${arch}.tar`);
  try {
    saveImage(tag, tarPath);
    fs.writeFileSync(archive, zlib.gzipSync(fs.readFileSync(tarPath)));
  } finally {
    fs.rmSync(tarPath, { force: true });
  }
  const size = assertSavedImageArchive(archive, '镜像归档');
  console.log(`  ✓ ${path.basename(archive)}（${size} 字节，gzip 包起来的镜像归档）`);
  return { archive, tag, size };
}

function main() {
  const argv = process.argv.slice(2);
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    const key = argv[index];
    const value = argv[index + 1];
    if ((key !== '--context' && key !== '--dir') || value === undefined) {
      throw new Error('用法：build-docker-image.mjs --context <构建上下文目录> --dir <归档输出目录>');
    }
    options[key.slice(2)] = value;
  }
  if (!options.context || !options.dir) {
    throw new Error('用法：build-docker-image.mjs --context <构建上下文目录> --dir <归档输出目录>');
  }

  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const revision = assertRevision(process.env.REVISION ?? '');
  const arch = process.env.TARGET_ARCH ?? '';

  buildImage({
    context: path.resolve(options.context),
    dir: path.resolve(options.dir),
    version,
    arch,
    revision,
  });
  console.log(`linux/${arch} 镜像归档完成（只做了 build / inspect / save，没有运行镜像）`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
