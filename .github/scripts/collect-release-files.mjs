#!/usr/bin/env node
// 汇总并入：把每个平台 artifact 的产物并入一个平铺目录，同名说明包安全去重。
//
//   VERSION=0.1.0 node .github/scripts/collect-release-files.mjs \
//     --from build/platforms --dir build/release
//
// 为什么不用 download-artifact 的 merge-multiple 一步到位：那样五个平台的同名说明包会在
// 解包时互相覆盖——谁最后解出来就留谁，内容一致不一致没人看。这里先按平台分开下载，然后
// 一个平台一个平台地核对：
//   - 每个平台都必须带着自己那几件产物（服务包 + 安装器；Linux 还多一件节点工具归档
//     luwu-node-<版本>-linux-<架构>.tar.gz）和一份说明包；
//   - 平台产物（服务包、安装器、节点工具归档）名字撞了 → 失败，产物名必须唯一；
//   - 通用说明包同名 → 内容一致就只留一份（安全去重），内容不一致就失败，绝不悄悄挑一份。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertSemver } from './semver.mjs';
import {
  RELEASE_TARGETS,
  guideArchiveName,
  isGuideArchive,
  platformArtifactName,
  platformFileNames,
} from './release-manifest.mjs';
import { sameGuideContent } from './pack-guide.mjs';

// 每个平台 artifact 里应当有哪几件：该平台的全部平台产物（Linux 多一件节点工具归档）
// + 一份通用说明包。
export function expectedPlatforms(version) {
  const guide = guideArchiveName(version);
  return RELEASE_TARGETS.map((target) => ({
    artifact: platformArtifactName(target),
    files: [...platformFileNames(target, version), guide].sort(),
  }));
}

function listFiles(dir) {
  return fs
    .readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name)
    .sort();
}

export function collectReleaseFiles({ from, dir, version }) {
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });

  const platforms = expectedPlatforms(version);
  const placed = new Map(); // 文件名 → 来自哪个平台
  const report = { files: [], deduped: [], platforms: [] };

  for (const platform of platforms) {
    const source = path.join(from, platform.artifact);
    if (!fs.existsSync(source) || !fs.statSync(source).isDirectory()) {
      const present = fs.existsSync(from) ? fs.readdirSync(from).sort() : [];
      throw new Error(
        `缺少平台产物 ${platform.artifact}：${from} 下应有 ${platforms
          .map((item) => item.artifact)
          .join('、')}（现有 ${present.join('、') || '空'}）`,
      );
    }
    const present = listFiles(source);
    const missing = platform.files.filter((name) => !present.includes(name));
    const unexpected = present.filter((name) => !platform.files.includes(name));
    if (missing.length > 0 || unexpected.length > 0) {
      throw new Error(
        `平台 ${platform.artifact} 的产物不对：缺少 [${missing.join('、')}]，` +
          `多出 [${unexpected.join('、')}]；应有 ${platform.files.length} 件，实际 ${present.length} 件`,
      );
    }

    for (const name of platform.files) {
      const sourcePath = path.join(source, name);
      const targetPath = path.join(dir, name);
      const previous = placed.get(name);
      if (previous === undefined) {
        fs.copyFileSync(sourcePath, targetPath);
        placed.set(name, platform.artifact);
        report.files.push(name);
        continue;
      }
      if (!isGuideArchive(name)) {
        throw new Error(`产物名撞车：${name} 同时来自 ${previous} 与 ${platform.artifact}`);
      }
      if (!sameGuideContent(fs.readFileSync(targetPath), fs.readFileSync(sourcePath))) {
        throw new Error(
          `同名说明包 ${name} 的内容在两个平台不一样（${previous} 与 ${platform.artifact}）：拒绝去重`,
        );
      }
      report.deduped.push(`${platform.artifact}/${name}`);
    }
    report.platforms.push(platform.artifact);
  }

  report.files.sort();
  return report;
}

function main() {
  const argv = process.argv.slice(2);
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    const key = argv[index];
    const value = argv[index + 1];
    if ((key !== '--from' && key !== '--dir') || value === undefined) {
      throw new Error('用法：collect-release-files.mjs --from <按平台分目录的下载目录> --dir <汇总目录>');
    }
    options[key.slice(2)] = value;
  }
  if (!options.from || !options.dir) {
    throw new Error('用法：collect-release-files.mjs --from <按平台分目录的下载目录> --dir <汇总目录>');
  }
  const version = assertSemver(process.env.VERSION ?? '', '环境变量 VERSION');
  const report = collectReleaseFiles({
    from: path.resolve(options.from),
    dir: path.resolve(options.dir),
    version,
  });

  for (const name of report.files) {
    console.log(`  + ${name}`);
  }
  console.log(
    `已并入 ${report.platforms.length} 个平台的 ${report.files.length} 件产物；` +
      `同名说明包安全去重 ${report.deduped.length} 份（${report.deduped.join('、') || '无'}）`,
  );
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
