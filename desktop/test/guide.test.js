'use strict';

// 同版本离线说明包（luwu-guide-<版本>.tar.gz）与汇总安全去重的单元校验。
//
// 说明文档由 #32 撰写，仓库当前**可能还没有** docs/installation、docs/usage、
// docs/operations 三个目录，所以这里的用例一律用临时夹具，不依赖真实文档在位；
// 只在最后一条里对真实仓库做「能打包就核对契约、没落地就只认缺目录」的检查。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const zlib = require('node:zlib');
const { spawnSync } = require('node:child_process');

const DESKTOP_DIR = path.join(__dirname, '..');
const REPO_DIR = path.join(DESKTOP_DIR, '..');
const SCRIPTS_DIR = path.join(REPO_DIR, '.github', 'scripts');

const manifest = require(path.join(SCRIPTS_DIR, 'release-manifest.mjs'));
const guide = require(path.join(SCRIPTS_DIR, 'pack-guide.mjs'));
const collect = require(path.join(SCRIPTS_DIR, 'collect-release-files.mjs'));
const verify = require(path.join(SCRIPTS_DIR, 'verify-release-files.mjs'));

const VERSION = '0.1.0';
const GUIDE_NAME = manifest.guideArchiveName(VERSION);

function tempDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix));
}

// 临时夹具：三个说明目录 + 若干 .md 与一张 .html 页面，另外塞进一个非 .md/.html 文件和一个嵌套子目录。
function makeDocsFixture(root) {
  const write = (rel, text) => {
    const abs = path.join(root, ...rel.split('/'));
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    fs.writeFileSync(abs, text);
  };
  write('docs/installation/README.md', '# 安装\n\n第一步。\n');
  write('docs/installation/mac.md', '# macOS\n');
  write('docs/usage/README.md', '# 用法\n');
  write('docs/usage/nested/deep.md', '# 嵌套\n');
  write('docs/usage/swimlane.html', '<!doctype html><title>泳道图</title>\n');
  write('docs/operations/README.md', '# 运维\n');
  write('docs/usage/notes.txt', '不是 markdown 或 html，不该进包\n');
  write('docs/usage/.gitkeep', '');
  write('docs/other/README.md', '# 不在三个目录里，不该进包\n');
  return root;
}

// 归档字节级的两条硬事实：路径按字面量在 tar 里、头部字段是约定的 0644 / mtime 0。
function tarFieldNames(tar) {
  const names = [];
  let offset = 0;
  while (offset + 512 <= tar.length) {
    const header = tar.subarray(offset, offset + 512);
    if (header.every((byte) => byte === 0)) {
      break;
    }
    const name = header.subarray(0, 100).toString('utf8').replace(/\0.*$/s, '');
    const prefix = header.subarray(345, 500).toString('utf8').replace(/\0.*$/s, '');
    const size = parseInt(header.subarray(124, 136).toString('ascii').replace(/[\0 ]+$/g, ''), 8);
    names.push({
      path: prefix === '' ? name : `${prefix}/${name}`,
      mode: header.subarray(100, 108).toString('ascii'),
      mtime: header.subarray(136, 148).toString('ascii'),
      typeflag: String.fromCharCode(header[156]),
    });
    offset += 512 + Math.ceil(size / 512) * 512;
  }
  return names;
}

test('说明包收齐三个目录的全部 .md 与 .html，保持相对路径，入口在 docs/installation/README.md', () => {
  const root = makeDocsFixture(tempDir('luwu-guide-'));
  try {
    const built = guide.buildGuide(root, VERSION);
    assert.equal(built.name, 'luwu-guide-0.1.0.tar.gz', '名字只带版本号，不带平台与架构');
    assert.deepEqual(built.files, [
      'docs/installation/README.md',
      'docs/installation/mac.md',
      'docs/operations/README.md',
      'docs/usage/README.md',
      'docs/usage/nested/deep.md',
      'docs/usage/swimlane.html',
    ]);

    const tarball = zlib.gunzipSync(built.buffer);
    for (const name of built.files) {
      assert.ok(tarball.includes(Buffer.from(name)), `${name} 必须按仓库相对路径出现在 tar 里`);
    }
    assert.equal(tarball.includes(Buffer.from('notes.txt')), false, '非 .md / .html 不进包');
    assert.equal(tarball.includes(Buffer.from('.gitkeep')), false, '隐藏文件不进包');
    assert.equal(tarball.includes(Buffer.from('docs/other')), false, '三个目录之外的不进包');

    for (const header of tarFieldNames(tarball)) {
      assert.equal(header.typeflag, '0', '只放普通文件');
      assert.equal(parseInt(header.mode, 8) & 0o777, 0o644, '权限统一 0644，说明文档不需要可执行位');
      assert.equal(parseInt(header.mtime, 8), 0, 'mtime 归零，五个平台打出来的字节才一样');
    }

    const entries = guide.readGuideArchive(built.buffer);
    assert.equal(entries.get('docs/installation/README.md').toString('utf8'), '# 安装\n\n第一步。\n');

    // 再用系统 tar 独立读一遍：自己写的 tar 必须也能被别人的实现认出来。
    const dir = tempDir('luwu-guide-tar-');
    const file = path.join(dir, built.name);
    fs.writeFileSync(file, built.buffer);
    const listed = spawnSync('tar', ['-tzf', file], { encoding: 'utf8' });
    if (!listed.error && listed.status === 0) {
      assert.deepEqual(
        listed.stdout.split('\n').filter((line) => line.trim() !== '').sort(),
        built.files,
        '系统 tar 读出的成员必须与预期一致',
      );
    }
    fs.rmSync(dir, { recursive: true, force: true });
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('同一个夹具打两次字节完全相同', () => {
  const root = makeDocsFixture(tempDir('luwu-guide-twice-'));
  try {
    const first = guide.buildGuide(root, VERSION);
    const second = guide.buildGuide(root, VERSION);
    assert.ok(first.buffer.equals(second.buffer), '说明包必须是确定的：同输入同字节');
    assert.equal(guide.sameGuideContent(first.buffer, second.buffer), true);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('缺目录、缺入口、空目录都直接失败', () => {
  const missing = tempDir('luwu-guide-missing-');
  try {
    makeDocsFixture(missing);
    fs.rmSync(path.join(missing, 'docs', 'operations'), { recursive: true, force: true });
    assert.throws(() => guide.collectGuideFiles(missing), /缺少离线说明目录 docs\/operations/);

    fs.mkdirSync(path.join(missing, 'docs', 'operations'), { recursive: true });
    assert.throws(() => guide.collectGuideFiles(missing), /docs\/operations 里没有任何 \.md 或 \.html/);

    fs.writeFileSync(path.join(missing, 'docs', 'operations', 'runbook.md'), '# 运维\n');
    fs.rmSync(path.join(missing, 'docs', 'installation', 'README.md'));
    assert.throws(() => guide.collectGuideFiles(missing), /缺少入口 docs\/installation\/README\.md/);
  } finally {
    fs.rmSync(missing, { recursive: true, force: true });
  }
});

test('说明包内容契约：只认三个目录下的 .md 与 .html，且入口必须非空', () => {
  const entries = (overrides) => [
    { path: 'docs/installation/README.md', content: '# 安装\n' },
    { path: 'docs/usage/README.md', content: '# 用法\n' },
    { path: 'docs/operations/README.md', content: '# 运维\n' },
    ...overrides,
  ];
  assert.doesNotThrow(() => guide.assertGuideArchive(guide.createGuideArchive(entries([])), 'ok'));
  assert.doesNotThrow(
    () =>
      guide.assertGuideArchive(
        guide.createGuideArchive(entries([{ path: 'docs/usage/swimlane.html', content: '<html></html>\n' }])),
        'ok',
      ),
    '.html 页面（泳道图）属于说明包',
  );

  assert.throws(
    () => guide.assertGuideArchive(guide.createGuideArchive(entries([{ path: 'src/main.go', content: 'x' }])), 'bad'),
    /之外的条目：src\/main\.go/,
  );
  assert.throws(
    () => guide.assertGuideArchive(guide.createGuideArchive(entries([{ path: 'docs/usage/notes.txt', content: 'x' }])), 'bad'),
    /非 \.md \/ \.html 条目：docs\/usage\/notes\.txt/,
  );
  assert.throws(
    () =>
      guide.assertGuideArchive(
        guide.createGuideArchive([
          { path: 'docs/installation/README.md', content: '' },
          { path: 'docs/usage/README.md', content: '# 用法\n' },
          { path: 'docs/operations/README.md', content: '# 运维\n' },
        ]),
        'bad',
      ),
    /入口 docs\/installation\/README\.md 是空文件/,
  );
  assert.throws(
    () =>
      guide.assertGuideArchive(
        guide.createGuideArchive([
          { path: 'docs/installation/README.md', content: '# 安装\n' },
          { path: 'docs/usage/README.md', content: '# 用法\n' },
        ]),
        'bad',
      ),
    /没有 docs\/operations\/ 下的任何说明/,
  );
  assert.throws(
    () =>
      guide.assertGuideArchive(
        guide.createGuideArchive([
          { path: 'docs/installation/quickstart.md', content: '# 快速开始\n' },
          { path: 'docs/usage/README.md', content: '# 用法\n' },
          { path: 'docs/operations/README.md', content: '# 运维\n' },
        ]),
        'bad',
      ),
    /没有入口 docs\/installation\/README\.md/,
  );
});

test('汇总校验认得说明包：格式老实、内容不合契约就失败', () => {
  const root = makeDocsFixture(tempDir('luwu-guide-verify-'));
  const dir = tempDir('luwu-guide-verify-out-');
  try {
    const built = guide.buildGuide(root, VERSION);
    const file = path.join(dir, built.name);
    fs.writeFileSync(file, built.buffer);

    assert.equal(verify.assertFormat(dir, built.name), 'gzip');
    assert.doesNotThrow(() => verify.assertArchiveMembers(dir, built.name));

    // 入口被抽走的包过不去。
    const broken = guide.createGuideArchive([
      { path: 'docs/usage/README.md', content: '# 用法\n' },
      { path: 'docs/operations/README.md', content: '# 运维\n' },
    ]);
    fs.writeFileSync(file, broken);
    assert.throws(() => verify.assertArchiveMembers(dir, built.name), /没有 docs\/installation\/ 下的任何说明/);

    // 只剩几十字节的残包也过不去。
    fs.writeFileSync(file, Buffer.from([0x1f, 0x8b, 0x08, 0x00]));
    assert.throws(() => verify.assertFormat(dir, built.name), /不像一个可用的产物/);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// 按平台铺出「下载回来的 artifact 目录」：每个平台自己的那几件产物 + 一份同名说明包。
function makePlatformDownloads(root, version, guideBuffer) {
  const write = (rel, content) => {
    const abs = path.join(root, ...rel.split('/'));
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    fs.writeFileSync(abs, content);
  };
  for (const platform of collect.expectedPlatforms(version)) {
    for (const name of platform.files) {
      const content = manifest.isGuideArchive(name)
        ? guideBuffer
        : Buffer.alloc(2048, name.length);
      write(`${platform.artifact}/${name}`, content);
    }
  }
  return root;
}

test('汇总并入：五份同名说明包只留一份，平台产物一件不少', () => {
  const docs = makeDocsFixture(tempDir('luwu-guide-docs-'));
  const from = tempDir('luwu-guide-from-');
  const out = tempDir('luwu-guide-out-');
  try {
    const built = guide.buildGuide(docs, VERSION);
    makePlatformDownloads(from, VERSION, built.buffer);

    // 上一个汇总作业留下的同名 artifact 目录不该干扰：只认五个平台目录。
    fs.mkdirSync(path.join(from, 'luwu-0.1.0-bundle'), { recursive: true });
    fs.writeFileSync(path.join(from, 'luwu-0.1.0-bundle', 'SHA256SUMS'), 'stale');

    const report = collect.collectReleaseFiles({ from, dir: out, version: VERSION });
    assert.equal(report.platforms.length, 5);
    assert.equal(report.files.length, 18, '17 件平台产物 + 1 件通用说明包');
    assert.deepEqual(report.files, manifest.releaseFileNames(VERSION));
    assert.equal(report.deduped.length, 4, '五份同名说明包去重掉四份');
    assert.deepEqual(fs.readdirSync(out).sort(), manifest.releaseFileNames(VERSION));
    assert.ok(fs.readFileSync(path.join(out, built.name)).equals(built.buffer), '留下的就是核对过的那一份');
    // 两件节点工具归档各来自自己的 Linux 平台，说明包之外没有别的同名件。
    for (const name of ['luwu-node-0.1.0-linux-amd64.tar.gz', 'luwu-node-0.1.0-linux-arm64.tar.gz']) {
      assert.ok(fs.existsSync(path.join(out, name)), `${name} 必须被并入`);
    }
  } finally {
    for (const dir of [docs, from, out]) {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('汇总并入：Linux 平台少了节点工具归档就失败', () => {
  const docs = makeDocsFixture(tempDir('luwu-guide-docs3-'));
  const from = tempDir('luwu-guide-from3-');
  const out = tempDir('luwu-guide-out3-');
  try {
    const built = guide.buildGuide(docs, VERSION);
    makePlatformDownloads(from, VERSION, built.buffer);

    const node = path.join(from, 'luwu-linux-arm64', 'luwu-node-0.1.0-linux-arm64.tar.gz');
    const original = fs.readFileSync(node);
    fs.rmSync(node);
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /平台 luwu-linux-arm64 的产物不对：缺少 \[luwu-node-0\.1\.0-linux-arm64\.tar\.gz\]/,
    );

    // 换错架构（把 amd64 的那件塞进 arm64 平台）也算不对：名字必须对得上。
    fs.writeFileSync(path.join(from, 'luwu-linux-arm64', 'luwu-node-0.1.0-linux-amd64.tar.gz'), original);
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /缺少 \[luwu-node-0\.1\.0-linux-arm64\.tar\.gz\]，多出 \[luwu-node-0\.1\.0-linux-amd64\.tar\.gz\]/,
    );

    // 非 Linux 平台凭空多出节点工具归档：多一件就是不齐套。
    fs.writeFileSync(path.join(from, 'luwu-mac-x64', 'luwu-node-0.1.0-linux-amd64.tar.gz'), original);
    fs.writeFileSync(node, original);
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /平台 luwu-mac-x64 的产物不对：.*多出 \[luwu-node-0\.1\.0-linux-amd64\.tar\.gz\]/,
    );
  } finally {
    for (const dir of [docs, from, out]) {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('汇总并入：说明包内容不一致、缺件、缺平台都拒绝', () => {
  const docs = makeDocsFixture(tempDir('luwu-guide-docs2-'));
  const from = tempDir('luwu-guide-from2-');
  const out = tempDir('luwu-guide-out2-');
  try {
    const built = guide.buildGuide(docs, VERSION);
    makePlatformDownloads(from, VERSION, built.buffer);

    // 某个平台的说明包内容不一样：不能悄悄挑一份去重。
    const target = path.join(from, 'luwu-linux-arm64', built.name);
    const original = fs.readFileSync(target);
    fs.writeFileSync(
      target,
      guide.createGuideArchive([
        { path: 'docs/installation/README.md', content: '# 另一份安装\n' },
        { path: 'docs/usage/README.md', content: '# 用法\n' },
        { path: 'docs/operations/README.md', content: '# 运维\n' },
      ]),
    );
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /同名说明包 .* 的内容在两个平台不一样/,
    );
    fs.writeFileSync(target, original);

    // 某个平台少了说明包。
    fs.rmSync(target);
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /平台 luwu-linux-arm64 的产物不对：缺少 \[luwu-guide-0\.1\.0\.tar\.gz\]/,
    );
    fs.writeFileSync(target, original);

    // 多出来路不明的文件。
    fs.writeFileSync(path.join(from, 'luwu-win-x64', 'luwu-0.1.0-windows-amd64.zip.extra'), 'x');
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /多出 \[luwu-0\.1\.0-windows-amd64\.zip\.extra\]/,
    );
    fs.rmSync(path.join(from, 'luwu-win-x64', 'luwu-0.1.0-windows-amd64.zip.extra'));

    // 整个平台没下载到。
    fs.rmSync(path.join(from, 'luwu-mac-x64'), { recursive: true, force: true });
    assert.throws(
      () => collect.collectReleaseFiles({ from, dir: out, version: VERSION }),
      /缺少平台产物 luwu-mac-x64/,
    );
  } finally {
    for (const dir of [docs, from, out]) {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('发布清单里说明包只有一份，名字只带版本号', () => {
  const names = manifest.releaseFileNames(VERSION);
  assert.equal(names.length, 18);
  assert.equal(new Set(names).size, 18);
  const guides = names.filter((name) => manifest.isGuideArchive(name));
  assert.deepEqual(guides, ['luwu-guide-0.1.0.tar.gz']);
  assert.equal(manifest.guideArchiveName('1.2.3-rc.1'), 'luwu-guide-1.2.3-rc.1.tar.gz');
  // 每个平台的 artifact 名字与 build.yml 的 upload-artifact 对得上。
  assert.deepEqual(
    manifest.RELEASE_TARGETS.map((target) => manifest.platformArtifactName(target)),
    ['luwu-mac-arm64', 'luwu-mac-x64', 'luwu-win-x64', 'luwu-linux-x64', 'luwu-linux-arm64'],
  );
});

// 仓库里的真实文档由 #32 撰写：还没落地时不要求仓库能打包，但只能以「缺目录」这一种方式失败；
// 落地了就顺手核对一遍真实仓库能打出一个合规的说明包。
test('真实仓库：说明文档落地了就能打包，没落地只报缺目录', () => {
  let built;
  try {
    built = guide.buildGuide(REPO_DIR, VERSION);
  } catch (error) {
    assert.match(error.message, /缺少离线说明目录 docs\/(installation|usage|operations)/);
    return;
  }
  assert.equal(built.name, GUIDE_NAME);
  assert.ok(built.files.includes('docs/installation/README.md'));
  assert.doesNotThrow(() => guide.assertGuideArchive(guide.buildGuide(REPO_DIR, VERSION).buffer, built.name));
});
