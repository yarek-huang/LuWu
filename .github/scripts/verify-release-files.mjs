#!/usr/bin/env node
// 汇总校验：一次发布的产物必须**精确齐套**，并生成 SHA256SUMS。
//
//   VERSION=0.1.0 node .github/scripts/verify-release-files.mjs --dir build/release
//
// 判定标准是「应该有哪些」而不是「报上来哪些」：预期清单来自 release-manifest.mjs，
// 少一件、多一件、名字不对（比如少了 -x64）、文件是空的、或者根本不是那个格式，都算失败。
//
// 除存在性之外还看三件事：
//   1. 文件头/尾的格式签名（gzip、zip、dmg 的 koly 尾、PE、ELF、ar）——确认不是空壳或错格式；
//   2. 归档里的成员与权限：tar.gz 里必须有带可执行位的 luwu，zip 里要有 luwu.exe 或 LuWu.app，
//      通用说明包必须收齐 docs/installation、docs/usage、docs/operations 三个目录且带入口
//      docs/installation/README.md，节点工具归档里必须正好是平铺的 luwu-node（带可执行位）
//      与 LICENSE；归档成员不许是绝对路径、不许带 .. ——解包不会写到目录外面去；
//   3. SHA256SUMS 写完立刻按它自己再核一遍。

import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import {
  CHECKSUM_FILE,
  NODE_BINARY_NAME,
  isGuideArchive,
  isNodeArchive,
  releaseFileNames,
} from './release-manifest.mjs';
import { assertGuideArchive } from './pack-guide.mjs';

// 每个后缀应有的格式签名（size 是小于这个字节数就算可疑的下限）。
const FORMATS = {
  '.tar.gz': { magic: [0x1f, 0x8b], label: 'gzip' },
  '.zip': { magic: [0x50, 0x4b, 0x03, 0x04], label: 'zip' },
  '.exe': { magic: [0x4d, 0x5a], label: 'PE（MZ）' },
  '.AppImage': { magic: [0x7f, 0x45, 0x4c, 0x46], label: 'ELF' },
  '.deb': { magic: [0x21, 0x3c, 0x61, 0x72, 0x63, 0x68, 0x3e], label: 'ar（deb）' },
  '.dmg': { magic: null, label: 'dmg（koly 尾）' },
};

const MIN_SIZE = 1024;
// 说明包只有几篇 .md 加一张 HTML 泳道图，压完就是几百字节到几十 KB，不能按二进制的
// 下限要求它；它的真正门槛是内容：三个目录、只收 .md / .html、入口在位（见 assertArchiveMembers）。
const MIN_GUIDE_SIZE = 64;

function run(command, args) {
  const result = spawnSync(command, args, { encoding: 'utf8' });
  if (result.error) {
    throw new Error(`${command} 无法执行：${result.error.message}`);
  }
  if (result.status !== 0) {
    throw new Error(`${command} ${args.join(' ')} 失败：${result.stderr.trim() || result.stdout.trim()}`);
  }
  return result.stdout;
}

function extensionOf(name) {
  for (const extension of ['.tar.gz', ...Object.keys(FORMATS).filter((item) => item !== '.tar.gz')]) {
    if (name.endsWith(extension)) {
      return extension;
    }
  }
  throw new Error(`认不出 ${name} 的格式`);
}

export function assertFormat(dir, name) {
  const file = path.join(dir, name);
  const size = fs.statSync(file).size;
  const minimum = isGuideArchive(name) ? MIN_GUIDE_SIZE : MIN_SIZE;
  if (size < minimum) {
    throw new Error(`${name} 只有 ${size} 字节，不像一个可用的产物`);
  }
  const extension = extensionOf(name);
  const format = FORMATS[extension];
  if (format.magic === null) {
    // dmg 的签名在文件尾：最后 512 字节里有 "koly"。
    const tail = Buffer.alloc(512);
    const handle = fs.openSync(file, 'r');
    fs.readSync(handle, tail, 0, 512, size - 512);
    fs.closeSync(handle);
    if (!tail.includes(Buffer.from('koly'))) {
      throw new Error(`${name} 尾部没有 dmg 的 koly 签名，不是可用的磁盘映像`);
    }
    return format.label;
  }
  const head = Buffer.alloc(format.magic.length);
  const handle = fs.openSync(file, 'r');
  fs.readSync(handle, head, 0, format.magic.length, 0);
  fs.closeSync(handle);
  const actual = [...head];
  if (actual.join(',') !== format.magic.join(',')) {
    throw new Error(`${name} 的文件头是 ${actual.join(',')}，不是 ${format.label} 应有的 ${format.magic.join(',')}`);
  }
  return format.label;
}

// 归档成员名必须是「解包后就地落下」的相对名：不许绝对路径、不许 .. 往上跳、不许反斜杠，
// 也不许出现重名（重名会让先后两份内容互相覆盖，谁留下说不清）。包是平铺的，所以任何层级
// 的子目录都直接判失败——服务包与节点工具归档都只装两个顶层文件。
export function assertFlatMemberNames(name, members) {
  const seen = new Set();
  for (const member of members) {
    if (member.startsWith('/') || /^[A-Za-z]:/.test(member) || member.includes('\\')) {
      throw new Error(`${name} 里有绝对路径或缺分隔符不对的成员：${member}`);
    }
    if (member.split('/').includes('..')) {
      throw new Error(`${name} 里有往上跳的路径（路径穿越）：${member}`);
    }
    if (member.includes('/')) {
      throw new Error(`${name} 里出现了子目录成员（应当平铺）：${member}`);
    }
    if (seen.has(member)) {
      throw new Error(`${name} 里同名成员出现了不止一次：${member}`);
    }
    seen.add(member);
  }
}

// tar 归档的成员清单（名字与权限行）。两行都来自同一个 tar -tvzf。
function tarListing(file) {
  const lines = run('tar', ['-tvzf', file])
    .split('\n')
    .filter((line) => line.trim() !== '');
  const names = run('tar', ['-tzf', file])
    .split('\n')
    .filter((line) => line.trim() !== '');
  return { lines, names };
}

// tar -tvzf 每一行的字段：权限、所有者/组、大小、日期、成员名。日期在 GNU tar 是
// `2026-01-01`、在 bsdtar 是 `Jan  5`——用它当锚点，前一个字段就是大小。认不出就返回 null，
// 由调用方决定还要不要比大小（权限位那一条才是硬要求）。
function memberSize(verboseLine) {
  const tokens = verboseLine.trim().split(/\s+/);
  const date = tokens.findIndex((token) => /^(\d{4}-\d{2}-\d{2}|[A-Z][a-z]{2})$/.test(token));
  if (date <= 0) {
    return null;
  }
  const size = Number.parseInt(tokens[date - 1], 10);
  return Number.isFinite(size) ? size : null;
}

// 节点工具归档：成员必须**正好**是平铺的 luwu-node 与 LICENSE——多一件、少一件、子目录、
// 绝对路径、路径穿越都失败；luwu-node 必须带可执行位（解包即用），两件都不能是空文件。
export function assertNodeArchiveMembers(file, name) {
  const { lines, names } = tarListing(file);
  assertFlatMemberNames(name, names);
  const expected = [NODE_BINARY_NAME, 'LICENSE'].sort();
  const actual = [...names].sort();
  if (actual.join('\n') !== expected.join('\n')) {
    throw new Error(
      `${name} 的成员不对：应有 [${expected.join('、')}]，实际 [${actual.join('、') || '（空包）'}]`,
    );
  }
  const binaryLine = lines.find((line) => line.trimEnd().endsWith(` ${NODE_BINARY_NAME}`));
  if (!binaryLine || !/^-rwx/.test(binaryLine)) {
    throw new Error(`${name} 里的 ${NODE_BINARY_NAME} 没有可执行位：${binaryLine ?? '（没有这一行）'}`);
  }
  if (memberSize(binaryLine) === 0) {
    throw new Error(`${name} 里的 ${NODE_BINARY_NAME} 是空文件：${binaryLine}`);
  }
  const licenseLine = lines.find((line) => line.trimEnd().endsWith(' LICENSE'));
  if (!licenseLine || !/^-rw/.test(licenseLine)) {
    throw new Error(`${name} 里的 LICENSE 不是普通文件：${licenseLine ?? '（没有这一行）'}`);
  }
  if (memberSize(licenseLine) === 0) {
    throw new Error(`${name} 里的 LICENSE 是空文件：${licenseLine}`);
  }
}

// 归档里的成员：服务包必须有可执行的 luwu（tar 要保住可执行位），桌面 zip 必须装得下 app，
// 通用说明包必须收齐三个 docs 目录、只收 .md / .html、入口在位，节点工具归档必须是平铺的
// luwu-node + LICENSE。
export function assertArchiveMembers(dir, name) {
  const file = path.join(dir, name);
  if (isGuideArchive(name)) {
    assertGuideArchive(fs.readFileSync(file), name);
    return;
  }
  if (isNodeArchive(name)) {
    assertNodeArchiveMembers(file, name);
    return;
  }
  if (name.endsWith('.tar.gz')) {
    const { lines, names } = tarListing(file);
    assertFlatMemberNames(name, names);
    if (!names.includes('luwu')) {
      throw new Error(`${name} 里没有 luwu：${names.join('、')}`);
    }
    if (!names.includes('LICENSE')) {
      throw new Error(`${name} 里没有 LICENSE：${names.join('、')}`);
    }
    const binaryLine = lines.find((line) => line.trimEnd().endsWith(' luwu'));
    if (!binaryLine || !/^-rwx/.test(binaryLine)) {
      throw new Error(`${name} 里的 luwu 没有可执行位：${binaryLine ?? '（没有这一行）'}`);
    }
    return;
  }
  if (!name.endsWith('.zip')) {
    return;
  }
  const members = run('unzip', ['-Z1', file]).split('\n').filter((line) => line.trim() !== '');
  if (name.startsWith('luwu-')) {
    for (const required of ['luwu.exe', 'LICENSE']) {
      if (!members.includes(required)) {
        throw new Error(`${name} 里没有 ${required}：${members.join('、')}`);
      }
    }
    return;
  }
  const marker = members.some((member) => member.includes('LuWu.app/') || member.endsWith('LuWu.exe'));
  if (!marker) {
    throw new Error(`${name} 里没有 LuWu.app 或 LuWu.exe：${members.slice(0, 10).join('、')}`);
  }
}

export function sha256(file) {
  const hash = createHash('sha256');
  const handle = fs.openSync(file, 'r');
  const buffer = Buffer.alloc(1 << 20);
  try {
    for (;;) {
      const read = fs.readSync(handle, buffer, 0, buffer.length, null);
      if (read === 0) {
        break;
      }
      hash.update(buffer.subarray(0, read));
    }
  } finally {
    fs.closeSync(handle);
  }
  return hash.digest('hex');
}

export function checksumLines(dir, names) {
  return [...names]
    .sort()
    .map((name) => `${sha256(path.join(dir, name))}  ${name}`);
}

function main() {
  const argv = process.argv.slice(2);
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    if (argv[index] !== '--dir' || argv[index + 1] === undefined) {
      throw new Error('用法：verify-release-files.mjs --dir <下载目录>');
    }
    options.dir = argv[index + 1];
  }
  const dir = path.resolve(options.dir ?? '');
  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const expected = releaseFileNames(version);

  const present = fs
    .readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name)
    .filter((name) => name !== CHECKSUM_FILE)
    .sort();

  const missing = expected.filter((name) => !present.includes(name));
  const unexpected = present.filter((name) => !expected.includes(name));
  if (missing.length > 0 || unexpected.length > 0) {
    throw new Error(
      `产物不齐套：缺少 [${missing.join('、')}]，多出 [${unexpected.join('、')}]；` +
        `预期 ${expected.length} 件，实际 ${present.length} 件`,
    );
  }

  for (const name of expected) {
    const label = assertFormat(dir, name);
    assertArchiveMembers(dir, name);
    console.log(`  ✓ ${name}（${label}，${fs.statSync(path.join(dir, name)).size} 字节）`);
  }

  const lines = checksumLines(dir, expected);
  const checksumFile = path.join(dir, CHECKSUM_FILE);
  fs.writeFileSync(checksumFile, `${lines.join('\n')}\n`);

  // 写完按它自己再核一遍：行数、文件名集合、每一条摘要都要对得上。
  const written = fs
    .readFileSync(checksumFile, 'utf8')
    .split('\n')
    .filter((line) => line.trim() !== '');
  if (written.length !== expected.length) {
    throw new Error(`${CHECKSUM_FILE} 有 ${written.length} 行，应为 ${expected.length} 行`);
  }
  for (const line of written) {
    const [digest, name] = line.split('  ');
    if (!/^[0-9a-f]{64}$/.test(digest ?? '') || !expected.includes(name ?? '')) {
      throw new Error(`${CHECKSUM_FILE} 里的行不对：${line}`);
    }
    if (sha256(path.join(dir, name)) !== digest) {
      throw new Error(`${name} 的摘要与 ${CHECKSUM_FILE} 里写的不一致`);
    }
  }

  console.log(`齐套校验通过：${expected.length} 件产物 + ${CHECKSUM_FILE}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
