#!/usr/bin/env node
// 离线说明文档包：把 docs/installation、docs/usage、docs/operations 三个目录下的全部 .md
// 与 .html（交互流程泳道图这类离线页面）打成**一个通用**的 tar.gz，归档里保持仓库中的
// 相对路径，入口固定为 docs/installation/README.md。
//
//   VERSION=0.1.0 node .github/scripts/pack-guide.mjs
//
// 为什么自己写 tar 与 gzip，而不是调系统 tar：
//   - 五个平台（含 Windows 运行器）用同一份 Node 代码，不依赖 tar / 7z / PowerShell；
//   - 输出是确定的：成员按路径排序、mtime 归零、权限统一 0644、gzip 头写死字面量。
//     同一个提交在任何机器上打出来的字节都一样，汇总时五份同名包才好直接核对去重。
//
// 名字里只有版本号、没有平台与架构：说明包是通用的（docs/ 与平台无关），所以每个平台的
// artifact 都带一份同名包，汇总脚本 collect-release-files.mjs 按内容核对后只留一份。

import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import { guideArchiveName } from './release-manifest.mjs';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

export const ARTIFACT_DIR = path.join('build', 'release');

// 说明包收这三个目录下的全部 .md 与 .html（递归），三个目录一个都不能少。
export const GUIDE_DIRECTORIES = ['docs/installation', 'docs/usage', 'docs/operations'];
// 收的文件类型：Markdown 正文，加上可离线打开的 HTML 页面（泳道图）。两类之外一律不收。
export const GUIDE_EXTENSIONS = ['.md', '.html'];
// 入口：离线安装说明的第一页，必须在包里。
export const GUIDE_ENTRY = 'docs/installation/README.md';

export function isGuideFile(name) {
  const lower = name.toLowerCase();
  return GUIDE_EXTENSIONS.some((ext) => lower.endsWith(ext));
}

const BLOCK = 512;
// tar 的惯用记录长度：收尾补零到 10240 的整数倍，老一点的解包工具也认。
const RECORD = 10240;
const FILE_MODE = 0o644;
const MTIME = 0;

// gzip 头写死：ID1 ID2 CM FLG | MTIME(4) | XFL | OS。
// 只有 deflateRawSync 的原始压缩流交给 zlib 算，头与尾自己拼：zlib 自己的 gzip 封装会把
// OS 字节写成编译期常量（Windows 构建是 0x0b、Unix 是 0x03），五个运行器打出来的字节就
// 不一样了。OS 写 0xff（未知）而不是谎称 Unix。
const GZIP_HEADER = Buffer.from([0x1f, 0x8b, 0x08, 0x00, 0, 0, 0, 0, 0x00, 0xff]);

const CRC_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let index = 0; index < 256; index += 1) {
    let value = index;
    for (let bit = 0; bit < 8; bit += 1) {
      value = value & 1 ? 0xedb88320 ^ (value >>> 1) : value >>> 1;
    }
    table[index] = value >>> 0;
  }
  return table;
})();

export function crc32(buffer) {
  let crc = 0xffffffff;
  for (const byte of buffer) {
    crc = CRC_TABLE[(crc ^ byte) & 0xff] ^ (crc >>> 8);
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function writeText(header, offset, length, text) {
  const bytes = Buffer.from(text, 'utf8');
  if (bytes.length > length) {
    throw new Error(`tar 头部的字段装不下 ${JSON.stringify(text)}（${bytes.length} > ${length} 字节）`);
  }
  bytes.copy(header, offset);
}

function writeOctal(header, offset, length, value) {
  const digits = length - 1;
  const text = value.toString(8).padStart(digits, '0');
  if (text.length > digits) {
    throw new Error(`数值 ${value} 装不进 ${length} 字节的八进制字段`);
  }
  header.write(text, offset, digits, 'ascii');
  header[offset + length - 1] = 0;
}

function readText(buffer, offset, length) {
  return buffer
    .subarray(offset, offset + length)
    .toString('utf8')
    .replace(/\0.*$/s, '');
}

function readOctal(buffer, offset, length) {
  const text = buffer
    .subarray(offset, offset + length)
    .toString('ascii')
    .replace(/[\0 ]+$/g, '')
    .replace(/^[\0 ]+/g, '');
  if (text === '') {
    return 0;
  }
  if (!/^[0-7]+$/.test(text)) {
    throw new Error(`tar 头部字段不是八进制：${JSON.stringify(text)}`);
  }
  return parseInt(text, 8);
}

// ustar 的 name 只有 100 字节。更长的路径按 '/' 拆成 prefix + name（这是 ustar 的标准做法，
// tar / bsdtar 都会自己拼回去），拆不开就直接失败，不悄悄把名字截短。
function splitName(entryPath) {
  if (Buffer.byteLength(entryPath) <= 100) {
    return { prefix: '', name: entryPath };
  }
  for (let index = entryPath.lastIndexOf('/'); index > 0; index = entryPath.lastIndexOf('/', index - 1)) {
    const prefix = entryPath.slice(0, index);
    const rest = entryPath.slice(index + 1);
    if (Buffer.byteLength(prefix) <= 155 && Buffer.byteLength(rest) <= 100) {
      return { prefix, name: rest };
    }
  }
  throw new Error(`归档内路径太长（ustar 装不下）：${entryPath}`);
}

function checksumOf(header) {
  let sum = 0;
  for (let index = 0; index < BLOCK; index += 1) {
    // 校验和字段（148–155）按 8 个空格参与计算。
    sum += index >= 148 && index < 156 ? 0x20 : header[index];
  }
  return sum;
}

// 由 { path, content } 列表拼出一个确定的 tar：按路径排序、0644、mtime 归零、两个零块收尾。
export function createTar(entries) {
  const seen = new Set();
  const ordered = [...entries].sort((left, right) =>
    left.path < right.path ? -1 : left.path > right.path ? 1 : 0,
  );
  const chunks = [];
  for (const entry of ordered) {
    if (seen.has(entry.path)) {
      throw new Error(`归档里有重复的路径：${entry.path}`);
    }
    seen.add(entry.path);
    const data = Buffer.isBuffer(entry.content) ? entry.content : Buffer.from(entry.content ?? '', 'utf8');
    const { prefix, name } = splitName(entry.path);

    const header = Buffer.alloc(BLOCK, 0);
    writeText(header, 0, 100, name);
    writeOctal(header, 100, 8, FILE_MODE);
    writeOctal(header, 108, 8, 0); // uid
    writeOctal(header, 116, 8, 0); // gid
    writeOctal(header, 124, 12, data.length);
    writeOctal(header, 136, 12, MTIME);
    header[156] = 0x30; // typeflag '0'：普通文件
    writeText(header, 257, 6, 'ustar\0');
    writeText(header, 263, 2, '00');
    writeText(header, 345, 155, prefix);
    header.fill(0x20, 148, 156);
    header.write(checksumOf(header).toString(8).padStart(6, '0'), 148, 6, 'ascii');
    header[154] = 0;
    header[155] = 0x20;

    chunks.push(header);
    if (data.length > 0) {
      chunks.push(data);
      const padding = (BLOCK - (data.length % BLOCK)) % BLOCK;
      if (padding > 0) {
        chunks.push(Buffer.alloc(padding, 0));
      }
    }
  }
  chunks.push(Buffer.alloc(BLOCK * 2, 0));
  const tar = Buffer.concat(chunks);
  const remainder = tar.length % RECORD;
  return remainder === 0 ? tar : Buffer.concat([tar, Buffer.alloc(RECORD - remainder, 0)]);
}

// 读回 tar：只认普通文件，头部校验和对不上、条目被截断、出现别的条目类型都直接失败。
export function readTar(tar) {
  const entries = new Map();
  let offset = 0;
  while (offset + BLOCK <= tar.length) {
    const header = tar.subarray(offset, offset + BLOCK);
    if (header.every((byte) => byte === 0)) {
      break;
    }
    if (readOctal(header, 148, 8) !== checksumOf(header)) {
      throw new Error(`tar 头部的校验和对不上（偏移 ${offset}）`);
    }
    const size = readOctal(header, 124, 12);
    const name = readText(header, 0, 100);
    const prefix = readText(header, 345, 155);
    const entryPath = prefix === '' ? name : `${prefix}/${name}`;
    const body = offset + BLOCK;
    if (body + size > tar.length) {
      throw new Error(`tar 里的 ${entryPath} 被截断`);
    }
    if (header[156] !== 0x30 && header[156] !== 0x00) {
      throw new Error(`归档里出现了普通文件以外的条目：${entryPath}`);
    }
    entries.set(entryPath, Buffer.from(tar.subarray(body, body + size)));
    offset = body + Math.ceil(size / BLOCK) * BLOCK;
  }
  return entries;
}

export function gzipBytes(data) {
  const deflated = zlib.deflateRawSync(data, { level: 9 });
  const trailer = Buffer.alloc(8);
  trailer.writeUInt32LE(crc32(data), 0);
  trailer.writeUInt32LE(data.length >>> 0, 4);
  return Buffer.concat([GZIP_HEADER, deflated, trailer]);
}

export function createGuideArchive(entries) {
  return gzipBytes(createTar(entries));
}

export function readGuideArchive(buffer) {
  return readTar(zlib.gunzipSync(buffer));
}

function guideFiles(dir, relative) {
  const found = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    // 隐藏文件（.gitkeep 之类）不进说明包。
    if (entry.name.startsWith('.')) {
      continue;
    }
    const rel = relative === '' ? entry.name : `${relative}/${entry.name}`;
    if (entry.isDirectory()) {
      found.push(...guideFiles(path.join(dir, entry.name), rel));
    } else if (entry.isFile() && isGuideFile(entry.name)) {
      found.push(rel);
    }
  }
  return found;
}

// 收齐三个目录下的全部 .md 与 .html，返回仓库相对路径（posix 分隔符），排序后稳定。
export function collectGuideFiles(root) {
  const files = [];
  for (const directory of GUIDE_DIRECTORIES) {
    const abs = path.join(root, ...directory.split('/'));
    if (!fs.existsSync(abs) || !fs.statSync(abs).isDirectory()) {
      throw new Error(
        `缺少离线说明目录 ${directory}：说明包必须收齐 ${GUIDE_DIRECTORIES.join('、')} 三个目录下的全部 .md 与 .html`,
      );
    }
    const found = guideFiles(abs, '').sort();
    if (found.length === 0) {
      throw new Error(`${directory} 里没有任何 .md 或 .html 文件：离线说明不能留下空目录`);
    }
    for (const rel of found) {
      files.push(`${directory}/${rel}`);
    }
  }
  if (!files.includes(GUIDE_ENTRY)) {
    throw new Error(`离线说明缺少入口 ${GUIDE_ENTRY}`);
  }
  return files;
}

// 说明包的内容契约：只在三个目录之下、只收 .md 与 .html、入口在位且不是空文件、三个目录都有内容。
export function assertGuideArchive(buffer, label = '离线说明包') {
  const entries = readGuideArchive(buffer);
  const names = [...entries.keys()].sort();
  for (const directory of GUIDE_DIRECTORIES) {
    if (!names.some((name) => name.startsWith(`${directory}/`))) {
      throw new Error(`${label} 里没有 ${directory}/ 下的任何说明：${names.join('、') || '（空包）'}`);
    }
  }
  for (const name of names) {
    if (!GUIDE_DIRECTORIES.some((directory) => name.startsWith(`${directory}/`))) {
      throw new Error(`${label} 里出现了 ${GUIDE_DIRECTORIES.join('、')} 之外的条目：${name}`);
    }
    if (!isGuideFile(name)) {
      throw new Error(`${label} 里出现了非 .md / .html 条目：${name}`);
    }
  }
  const entry = entries.get(GUIDE_ENTRY);
  if (!entry) {
    throw new Error(`${label} 里没有入口 ${GUIDE_ENTRY}：${names.join('、') || '（空包）'}`);
  }
  if (entry.length === 0) {
    throw new Error(`${label} 的入口 ${GUIDE_ENTRY} 是空文件`);
  }
  return names;
}

// 两份说明包是不是同一份内容。压缩字节不同没关系（zlib 版本可能不同），解密后的条目必须一样。
export function sameGuideContent(left, right) {
  if (left.equals(right)) {
    return true;
  }
  const a = readGuideArchive(left);
  const b = readGuideArchive(right);
  const names = [...a.keys()].sort();
  const otherNames = [...b.keys()].sort();
  if (names.join('\n') !== otherNames.join('\n')) {
    return false;
  }
  return names.every((name) => a.get(name).equals(b.get(name)));
}

// 打包并自核：写完立刻把它读回来，路径与件数都要对得上。
export function buildGuide(root, version) {
  const files = collectGuideFiles(root);
  const entries = files.map((rel) => ({
    path: rel,
    content: fs.readFileSync(path.join(root, ...rel.split('/'))),
  }));
  const buffer = createGuideArchive(entries);
  const name = guideArchiveName(version);
  const names = assertGuideArchive(buffer, name);
  if (names.length !== files.length) {
    throw new Error(`${name} 里有 ${names.length} 件文档，应为 ${files.length} 件`);
  }
  return { name, buffer, files: names };
}

function main() {
  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const { name, buffer, files } = buildGuide(ROOT, version);

  const artifactDir = path.join(ROOT, ARTIFACT_DIR);
  fs.mkdirSync(artifactDir, { recursive: true });
  const target = path.join(artifactDir, name);
  fs.writeFileSync(target, buffer);

  // 落盘后再读一遍：写出去的东西就是校验过的那一份，而不是内存里的那一份。
  const written = fs.readFileSync(target);
  const names = assertGuideArchive(written, `${ARTIFACT_DIR}/${name}`);
  if (names.join('\n') !== files.join('\n')) {
    throw new Error(`${ARTIFACT_DIR}/${name} 读回来的条目与要打包的不一致`);
  }
  console.log(`已生成 ${ARTIFACT_DIR}/${name}（${names.length} 件文档，${written.length} 字节），入口 ${GUIDE_ENTRY}`);
  for (const entry of names) {
    console.log(`  - ${entry}`);
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
