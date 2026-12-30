#!/usr/bin/env node
// 判断这次正式发布能不能打浮动标签（latest / <major>.<minor> / <major>）。
//
// 为什么不用 releases/latest：GitHub 的「latest release」只认**时间上最近**公开的
// 那个非预发布 Release。补发旧版本时（比如 0.2.4 公开之后才把 0.2.3 的草稿转公开），
// releases/latest 会指向 0.2.3——直接拿它判断，latest 与 0.x 浮动标签就会倒挂回旧
// 版本。这里改看版本号本身：把仓库里所有已公开的稳定 Release 列出来，按 SemVer 数值
// 比较，只有本次版本 >= 其中最高版本才允许打浮动标签。
//
// 用法（publish-image.yml 的 floating 步骤）：
//   VERSION=0.2.5 PRERELEASE=false \
//     gh api --paginate "repos/$GITHUB_REPOSITORY/releases" \
//     | node .github/scripts/should-tag-floating.mjs
//
// 输出：stdout 打印判定与理由，最后一行是 floating=true 或 floating=false；
// 设了 GITHUB_OUTPUT 时再把 floating=... 追加进去，供工作流后续步骤使用。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';

// 稳定版本标签：vMAJOR.MINOR.PATCH，不带预发布后缀、不带前导零。
// 带 -rc.1 之类后缀的标签、不是 semver 的标签，一律不参与「最高稳定版本」的比较。
const STABLE_TAG = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;

// parseStableTag 把稳定版本标签解析成三段数字；不是稳定 semver 标签就返回 null。
export function parseStableTag(tag) {
  const match = STABLE_TAG.exec(String(tag ?? '').trim());
  if (!match) {
    return null;
  }
  return { major: Number(match[1]), minor: Number(match[2]), patch: Number(match[3]) };
}

// parseVersion 把严格 semver（不带 v 前缀）解析成数字与预发布标记。
// 只接受 semver.mjs 同一套严格规则；带 -rc.1 的版本 prerelease 为 true。
export function parseVersion(version) {
  const text = assertSemver(version, '版本号');
  const dash = text.indexOf('-');
  const core = dash < 0 ? text : text.slice(0, dash);
  const [major, minor, patch] = core.split('.').map(Number);
  return { major, minor, patch, prerelease: dash >= 0, text };
}

// compareParsed 按 SemVer 数值比较两个 {major, minor, patch}：a<b 返回 -1，相等 0，a>b 返回 1。
export function compareParsed(a, b) {
  for (const key of ['major', 'minor', 'patch']) {
    if (a[key] !== b[key]) {
      return a[key] < b[key] ? -1 : 1;
    }
  }
  return 0;
}

// splitJSONDocuments 把 gh api --paginate 可能打印出的多段 JSON 切成一个个文档：
// 不分页时是一个数组；--paginate 会把每页首尾相接（[...][...]）；--slurp 则是一个
// 数组套数组（[[...],[...]]）。三种形状都收。
export function splitJSONDocuments(text) {
  const source = String(text ?? '');
  const docs = [];
  let index = 0;
  while (index < source.length) {
    while (index < source.length && /\s/.test(source[index])) {
      index += 1;
    }
    if (index >= source.length) {
      break;
    }
    const start = index;
    const first = source[index];
    if (first !== '[' && first !== '{') {
      throw new Error(`发布列表不是 JSON 数组：第 ${index + 1} 个字符是 ${JSON.stringify(first)}`);
    }
    let depth = 0;
    let inString = false;
    let escaped = false;
    for (; index < source.length; index += 1) {
      const ch = source[index];
      if (inString) {
        if (escaped) {
          escaped = false;
        } else if (ch === '\\') {
          escaped = true;
        } else if (ch === '"') {
          inString = false;
        }
        continue;
      }
      if (ch === '"') {
        inString = true;
      } else if (ch === '[' || ch === '{') {
        depth += 1;
      } else if (ch === ']' || ch === '}') {
        depth -= 1;
        if (depth === 0) {
          index += 1;
          break;
        }
      }
    }
    if (depth !== 0) {
      throw new Error('发布列表的 JSON 不完整');
    }
    docs.push(JSON.parse(source.slice(start, index)));
  }
  return docs;
}

// parseReleaseList 把上面的任意一种形状摊平成 Release 对象数组。
export function parseReleaseList(text) {
  const out = [];
  const visit = (value) => {
    if (Array.isArray(value)) {
      for (const item of value) {
        visit(item);
      }
      return;
    }
    if (value && typeof value === 'object') {
      out.push(value);
      return;
    }
    throw new Error(`发布列表里出现了既不是数组也不是对象的条目：${JSON.stringify(value)}`);
  };
  for (const doc of splitJSONDocuments(text)) {
    visit(doc);
  }
  return out;
}

// highestPublishedStable 找出已公开稳定 Release 里最高的版本。
// 草稿（draft）、预发布（prerelease）、带预发布后缀的标签、不是稳定 semver 的标签都不算。
export function highestPublishedStable(releases) {
  let highest = null;
  for (const release of Array.isArray(releases) ? releases : []) {
    if (!release || typeof release !== 'object') {
      continue;
    }
    if (release.draft === true || release.prerelease === true) {
      continue;
    }
    const parsed = parseStableTag(release.tag_name);
    if (!parsed) {
      continue;
    }
    if (highest === null || compareParsed(parsed, highest.version) > 0) {
      highest = { tag: String(release.tag_name).trim(), version: parsed };
    }
  }
  return highest;
}

// shouldTagFloating 是唯一判定：只有本次不是预发布、版本号不带预发布后缀，并且
// 按 SemVer 数值 >= 所有已公开稳定 Release 的最高版本时，才允许打浮动标签。
export function shouldTagFloating({ version, prerelease = false, releases = [] }) {
  const parsed = parseVersion(version);
  if (prerelease === true) {
    return { floating: false, highest: null, reason: `GitHub Release 标了 prerelease，${parsed.text} 不打浮动标签` };
  }
  if (parsed.prerelease) {
    return { floating: false, highest: null, reason: `版本 ${parsed.text} 是语义版本预发布，不打浮动标签` };
  }
  const highest = highestPublishedStable(releases);
  if (highest === null) {
    return { floating: true, highest: null, reason: `没有已公开的稳定 Release，${parsed.text} 可以打浮动标签` };
  }
  const order = compareParsed(parsed, highest.version);
  if (order < 0) {
    return {
      floating: false,
      highest: highest.tag,
      reason: `${parsed.text} 低于已公开的最高稳定版本 ${highest.tag}（补发旧版本不打浮动标签）`,
    };
  }
  return {
    floating: true,
    highest: highest.tag,
    reason: `${parsed.text} >= 已公开的最高稳定版本 ${highest.tag}，允许打浮动标签`,
  };
}

function main() {
  const version = String(process.env.VERSION ?? '').trim();
  const prereleaseText = String(process.env.PRERELEASE ?? '').trim().toLowerCase();
  if (!['true', 'false', ''].includes(prereleaseText)) {
    throw new Error(`环境变量 PRERELEASE 只能是 true 或 false，实际是 ${JSON.stringify(process.env.PRERELEASE)}`);
  }
  const prerelease = prereleaseText === 'true';
  const releases = parseReleaseList(fs.readFileSync(0, 'utf8'));
  const result = shouldTagFloating({ version, prerelease, releases });
  console.log(result.reason);
  console.log(`floating=${result.floating}`);
  const output = process.env.GITHUB_OUTPUT;
  if (output) {
    fs.appendFileSync(output, `floating=${result.floating}\n`);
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
