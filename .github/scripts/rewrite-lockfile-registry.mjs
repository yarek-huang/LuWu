#!/usr/bin/env node
// 把锁文件里的国内镜像地址换成 npmjs 官方源。
//
// 两份 package-lock.json 的 resolved 都指向 registry.npmmirror.com——美区运行器上那个域名
// 不可用（或极慢）。npm ci 只认锁文件里的 resolved 地址，改 registry 配置没用，所以这里
// 在安装前就地替换主机名。替换只发生在工作区里，入库的锁文件保持原样。
//
// 只改主机名，路径与完整性摘要不动：镜像站的 tarball 路径与 npmjs 完全一致，
// sha512 也不变，替换后 npm ci 仍会按摘要校验内容。
//
//   node .github/scripts/rewrite-lockfile-registry.mjs web/package-lock.json desktop/package-lock.json

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

// 需要替换掉的镜像主机。只列已知的国内镜像，其他主机一律不动。
const MIRROR_HOSTS = [
  'registry.npmmirror.com',
  'registry.npm.taobao.org',
  'npmreg.proxy.ustclug.org',
  'mirrors.cloud.tencent.com',
];

const OFFICIAL_HOST = 'registry.npmjs.org';

export function rewriteLockfileText(text) {
  let rewritten = text;
  let replaced = 0;
  for (const host of MIRROR_HOSTS) {
    // 只替换 "resolved" 里的主机名，避免误伤包名、说明文字或其他字段。
    const pattern = new RegExp(`("resolved":\\s*"https?://)${host.replace(/\./g, '\\.')}/`, 'g');
    rewritten = rewritten.replace(pattern, (_match, prefix) => {
      replaced += 1;
      return `${prefix}${OFFICIAL_HOST}/`;
    });
  }
  return { text: rewritten, replaced };
}

export function assertNoMirrorLeft(file, text) {
  for (const host of MIRROR_HOSTS) {
    if (text.includes(host)) {
      throw new Error(`${file} 里仍有镜像地址 ${host}，替换不完整`);
    }
  }
}

function main() {
  const files = process.argv.slice(2);
  if (files.length === 0) {
    throw new Error('用法：rewrite-lockfile-registry.mjs <lockfile> [...]');
  }
  for (const relative of files) {
    const file = path.resolve(root, relative);
    const original = fs.readFileSync(file, 'utf8');
    const { text, replaced } = rewriteLockfileText(original);
    if (replaced === 0) {
      throw new Error(`${relative} 里没有找到需要替换的镜像地址——锁文件的来源变了，请核对本脚本`);
    }
    assertNoMirrorLeft(relative, text);
    // 锁文件必须仍是合法 JSON，且条目数量不变。
    const before = Object.keys(JSON.parse(original).packages ?? {}).length;
    const after = Object.keys(JSON.parse(text).packages ?? {}).length;
    if (before !== after) {
      throw new Error(`${relative} 替换后条目数从 ${before} 变成 ${after}`);
    }
    fs.writeFileSync(file, text);
    console.log(`${relative}：替换了 ${replaced} 条镜像地址，全部指向 ${OFFICIAL_HOST}`);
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
