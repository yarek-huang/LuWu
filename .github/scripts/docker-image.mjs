// 镜像的只读校验：只用 docker image inspect（与 docker load / save），**绝不运行镜像**。
//
// 这里没有任何启动容器的调用：CI 与发布流程都不启动产品，镜像里是什么样只从元数据上
// 核对——架构、非 root 用户、健康检查、OCI 标注、入口。真正跑起来是人的事
// （docs/installation/docker.md）。

import fs from 'node:fs';
import { spawnSync } from 'node:child_process';

import {
  IMAGE_UID,
  OCI_LABEL_REVISION,
  OCI_LABEL_SOURCE,
  OCI_LABEL_VERSION,
  OCI_SOURCE_URL,
} from './docker-manifest.mjs';

export function docker(args, options = {}) {
  const result = spawnSync('docker', args, { encoding: 'utf8', ...options });
  if (result.error) {
    throw new Error(`docker 无法执行：${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = (result.stderr || '').trim() || (result.stdout || '').trim();
    throw new Error(`docker ${args.join(' ')} 失败：${detail}`);
  }
  return result.stdout ?? '';
}

// docker image inspect 一次只查一个标签，返回的就是那一个对象。
export function inspectImage(ref) {
  const parsed = JSON.parse(docker(['image', 'inspect', ref]));
  if (!Array.isArray(parsed) || parsed.length !== 1) {
    throw new Error(`docker image inspect ${ref} 返回了 ${Array.isArray(parsed) ? parsed.length : '非数组'} 个对象，应为 1 个`);
  }
  return parsed[0];
}

// docker load 只把归档解回本地镜像库，不执行里面的任何东西。
export function loadArchive(file) {
  return docker(['load', '--input', file]);
}

// docker save 只把本地镜像导出成归档，同样不启动任何容器。
// 写进临时文件再压缩：不经过 shell 管道，也就没有 `docker save | gzip` 那一串引号与
// 退出码（管道只看最后一节的返回码）的麻烦。
export function saveImage(ref, target) {
  fs.rmSync(target, { force: true });
  docker(['save', '--output', target, ref]);
  if (!fs.existsSync(target)) {
    throw new Error(`docker save ${ref} 没有写出 ${target}`);
  }
  return target;
}

// 归档里的成员与权限。只读 tar 的清单，不解包、不执行。
export function listTarMembers(file) {
  const verbose = run('tar', ['-tvzf', file]);
  const names = run('tar', ['-tzf', file]).split('\n').filter((line) => line.trim() !== '');
  const lines = verbose.split('\n').filter((line) => line.trim() !== '');
  if (names.length !== lines.length) {
    throw new Error(`${file} 的 tar 清单两次读出来不一样（${names.length} 与 ${lines.length} 行）`);
  }
  return names.map((name, index) => ({ name, mode: lines[index].trim().split(/\s+/)[0] }));
}

// docker save 出来的归档：gzip 头、大小、以及里面确实是镜像归档（docker 格式有
// manifest.json，OCI 格式有 oci-layout / index.json）。
export const MIN_ARCHIVE_SIZE = 1024;
export function assertSavedImageArchive(file, label = '镜像归档') {
  const size = fs.statSync(file).size;
  if (size < MIN_ARCHIVE_SIZE) {
    throw new Error(`${label} ${file} 只有 ${size} 字节，不像一个可用的镜像归档`);
  }
  const head = Buffer.alloc(2);
  const handle = fs.openSync(file, 'r');
  fs.readSync(handle, head, 0, 2, 0);
  fs.closeSync(handle);
  if (head[0] !== 0x1f || head[1] !== 0x8b) {
    throw new Error(`${label} ${file} 的文件头不是 gzip（${[...head].join(',')}）`);
  }
  const names = run('tar', ['-tzf', file]).split('\n').filter((line) => line.trim() !== '');
  const markers = ['manifest.json', 'oci-layout', 'index.json'];
  if (!names.some((name) => markers.includes(name))) {
    throw new Error(`${label} ${file} 里没有 ${markers.join(' / ')}：不像 docker save 出来的镜像归档`);
  }
  return size;
}

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { encoding: 'utf8', ...options });
  if (result.error) {
    throw new Error(`${command} 无法执行：${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = (result.stderr || '').trim() || (result.stdout || '').trim();
    throw new Error(`${command} ${args.join(' ')} 失败：${detail}`);
  }
  return result.stdout ?? '';
}

export { run as runCommand };

function asArray(value) {
  if (Array.isArray(value)) {
    return value.map((item) => String(item));
  }
  return value === null || value === undefined || value === '' ? [] : [String(value)];
}

// 镜像元数据的硬约束。全部只读元数据，不启动容器。
//
//   - 架构：必须是这个作业原生构建的那个（linux/amd64 或 linux/arm64）；
//   - 用户：10001，不许空、不许 root（0）；
//   - 健康检查：必须有，且不是 NONE（有 Healthcheck 却没 Test 等于没有）；
//   - OCI 标注：source / revision / version 三个都要对得上；
//   - 入口：entrypoint.sh 必须真的被用起来（Entrypoint 或 Cmd 里能看到它）。
export function assertImageMetadata(config, { version, revision, arch, label = '镜像' }) {
  const fail = (message) => {
    throw new Error(`${label}：${message}`);
  };
  if (config.Os !== 'linux') {
    fail(`Os 是 ${JSON.stringify(config.Os)}，应为 linux`);
  }
  if (config.Architecture !== arch) {
    fail(`Architecture 是 ${JSON.stringify(config.Architecture)}，应为 ${arch}`);
  }

  const runtime = config.Config ?? {};

  const user = String(runtime.User ?? '');
  const uid = user.split(':')[0];
  if (uid !== IMAGE_UID) {
    fail(`User 是 ${JSON.stringify(user)}，应为非 root 的 ${IMAGE_UID}`);
  }

  const healthcheck = asArray(runtime.Healthcheck?.Test);
  if (healthcheck.length === 0 || healthcheck[0] === 'NONE') {
    fail(`没有健康检查（Healthcheck.Test 是 ${JSON.stringify(healthcheck)}）`);
  }

  const labels = runtime.Labels ?? {};
  if (labels[OCI_LABEL_SOURCE] !== OCI_SOURCE_URL) {
    fail(`${OCI_LABEL_SOURCE} 是 ${JSON.stringify(labels[OCI_LABEL_SOURCE])}，应为 ${OCI_SOURCE_URL}`);
  }
  if (labels[OCI_LABEL_REVISION] !== revision) {
    fail(`${OCI_LABEL_REVISION} 是 ${JSON.stringify(labels[OCI_LABEL_REVISION])}，应为 ${revision}`);
  }
  if (labels[OCI_LABEL_VERSION] !== version) {
    fail(`${OCI_LABEL_VERSION} 是 ${JSON.stringify(labels[OCI_LABEL_VERSION])}，应为 ${version}`);
  }

  const entry = [...asArray(runtime.Entrypoint), ...asArray(runtime.Cmd)].join(' ');
  if (!entry.includes('entrypoint.sh')) {
    fail(`入口里看不到 entrypoint.sh：${JSON.stringify(entry)}`);
  }

  return { user, healthcheck: healthcheck.join(' ') };
}
