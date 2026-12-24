#!/usr/bin/env node
// 解析并校验本次构建使用的版本号，结果写进 $GITHUB_OUTPUT 的 version 输出。
//
// 三个入口共用一个脚本，因此版本号的校验规则只有一份：
//   - 发布：TAG=v0.1.0 —— 必须是 v 加严格语义化版本；
//   - 手动/被复用调用：REQUESTED_VERSION=0.1.0 —— 严格语义化版本；
//   - 普通构建分支：都不给 —— 用 desktop/package.json 里已经定死的版本。
//
// 任何外部输入都只经环境变量进来，绝不拼进命令行。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver, parseReleaseTag } from './semver.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

export function resolveVersion({ tag = '', requested = '', packageVersion }) {
  const fromTag = tag === '' ? null : parseReleaseTag(tag);
  const fromInput = requested === '' ? null : assertSemver(requested, '输入的版本号');
  if (fromTag !== null && fromInput !== null && fromTag !== fromInput) {
    throw new Error(`标签解析出的版本 ${fromTag} 与输入的版本 ${fromInput} 不一致`);
  }
  const version = fromTag ?? fromInput ?? assertSemver(packageVersion, 'desktop/package.json 的版本号');
  return { version, source: fromTag !== null ? 'tag' : fromInput !== null ? 'input' : 'package.json' };
}

function main() {
  const manifest = JSON.parse(fs.readFileSync(path.join(root, 'desktop', 'package.json'), 'utf8'));
  const { version, source } = resolveVersion({
    tag: process.env.TAG ?? '',
    requested: process.env.REQUESTED_VERSION ?? '',
    packageVersion: manifest.version,
  });

  console.log(`版本号 ${version}（来自 ${source}）`);
  const output = process.env.GITHUB_OUTPUT;
  if (output) {
    fs.appendFileSync(output, `version=${version}\n`);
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
