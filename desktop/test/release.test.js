'use strict';

// CI 脚本的单元校验：发布清单、版本规则、electron-builder 命令行、汇总校验。
// 这些检查不需要安装任何依赖，也不跑 electron-builder、不启动产品。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');
const { spawnSync } = require('node:child_process');

const DESKTOP_DIR = path.join(__dirname, '..');
const REPO_DIR = path.join(DESKTOP_DIR, '..');
const SCRIPTS_DIR = path.join(REPO_DIR, '.github', 'scripts');

const manifest = require(path.join(SCRIPTS_DIR, 'release-manifest.mjs'));
const semver = require(path.join(SCRIPTS_DIR, 'semver.mjs'));
const registry = require(path.join(SCRIPTS_DIR, 'rewrite-lockfile-registry.mjs'));
const packRelease = require(path.join(DESKTOP_DIR, 'scripts', 'pack-release.mjs'));
const verify = require(path.join(SCRIPTS_DIR, 'verify-release-files.mjs'));

const desktopPkg = JSON.parse(fs.readFileSync(path.join(DESKTOP_DIR, 'package.json'), 'utf8'));

test('发布矩阵只有五个平台组合，全部是公开标准运行器', () => {
  const runners = new Set(manifest.RELEASE_TARGETS.map((target) => target.runner));
  assert.deepEqual([...runners].sort(), ['macos-26-intel', 'ubuntu-24.04', 'windows-2025'], '只用约定的三个运行器');
  const combos = manifest.RELEASE_TARGETS.map((target) => `${target.os}-${target.arch}`);
  assert.deepEqual(combos, ['mac-arm64', 'mac-x64', 'win-x64', 'linux-x64', 'linux-arm64']);
  for (const target of manifest.RELEASE_TARGETS) {
    assert.ok(target.installers.length >= 2, `${target.os}-${target.arch} 需要两个以上的安装器目标`);
  }
});

test('17 件平台产物名字互不重复，且每件都带架构；外加一份通用说明包', () => {
  const names = manifest.releaseFileNames('0.1.0');
  assert.equal(names.length, 18, '17 件平台产物 + 1 件同版本离线说明包');
  assert.equal(new Set(names).size, 18, '产物名必须唯一，否则汇总时会互相覆盖');
  const platformFiles = names.filter((name) => !manifest.isGuideArchive(name));
  assert.equal(platformFiles.length, 17, '15 件 + 两件 Linux 节点工具归档');
  for (const name of platformFiles) {
    assert.match(name, /0\.1\.0/, `${name} 必须带版本号`);
    assert.match(name, /-(arm64|x64|amd64)\./, `${name} 必须带架构：electron-builder 默认会对 x64 省略它`);
  }
  // 说明包是通用的：只有版本号，不带平台与架构，五个平台同名同内容，汇总时只留一份。
  assert.deepEqual(names.filter((name) => manifest.isGuideArchive(name)), ['luwu-guide-0.1.0.tar.gz']);
  // 节点工具归档只有两件：Linux amd64 与 arm64，前缀 luwu-node-，与服务包一眼可分。
  assert.deepEqual(names.filter((name) => manifest.isNodeArchive(name)), [
    'luwu-node-0.1.0-linux-amd64.tar.gz',
    'luwu-node-0.1.0-linux-arm64.tar.gz',
  ]);
  assert.deepEqual(manifest.platformFileNames(manifest.findTarget('mac', 'x64'), '0.1.0'), [
    'LuWu-0.1.0-mac-x64.dmg',
    'LuWu-0.1.0-mac-x64.zip',
    'luwu-0.1.0-darwin-amd64.tar.gz',
  ]);
  // Linux 平台多一件节点工具归档，名字跟架构走：x64 平台出 amd64、arm64 平台出 arm64。
  assert.deepEqual(manifest.platformFileNames(manifest.findTarget('linux', 'x64'), '0.1.0'), [
    'LuWu-0.1.0-linux-x64.AppImage',
    'LuWu-0.1.0-linux-x64.deb',
    'luwu-0.1.0-linux-amd64.tar.gz',
    'luwu-node-0.1.0-linux-amd64.tar.gz',
  ]);
  assert.deepEqual(manifest.platformFileNames(manifest.findTarget('linux', 'arm64'), '0.1.0'), [
    'LuWu-0.1.0-linux-arm64.AppImage',
    'LuWu-0.1.0-linux-arm64.deb',
    'luwu-0.1.0-linux-arm64.tar.gz',
    'luwu-node-0.1.0-linux-arm64.tar.gz',
  ]);
  assert.deepEqual(manifest.platformFileNames(manifest.findTarget('win', 'x64'), '0.1.0'), [
    'LuWu-0.1.0-win-x64.exe',
    'LuWu-0.1.0-win-x64.zip',
    'luwu-0.1.0-windows-amd64.zip',
  ]);
  // 桌面端安装器与独立服务各自齐套。
  assert.deepEqual(manifest.desktopArtifactNames(manifest.findTarget('mac', 'x64'), '1.0.0'), [
    'LuWu-1.0.0-mac-x64.dmg',
    'LuWu-1.0.0-mac-x64.zip',
  ]);
  assert.deepEqual(manifest.desktopArtifactNames(manifest.findTarget('win', 'x64'), '1.0.0'), [
    'LuWu-1.0.0-win-x64.exe',
    'LuWu-1.0.0-win-x64.zip',
  ]);
  assert.deepEqual(manifest.desktopArtifactNames(manifest.findTarget('linux', 'arm64'), '1.0.0'), [
    'LuWu-1.0.0-linux-arm64.AppImage',
    'LuWu-1.0.0-linux-arm64.deb',
  ]);
  assert.equal(manifest.serverArchiveName(manifest.findTarget('win', 'x64'), '1.0.0'), 'luwu-1.0.0-windows-amd64.zip');
  assert.equal(manifest.serverArchiveName(manifest.findTarget('linux', 'arm64'), '1.0.0'), 'luwu-1.0.0-linux-arm64.tar.gz');
});

test('节点工具归档只有 Linux 两个架构，名字用 goos/goarch 且与服务包分得开', () => {
  const linux = manifest.RELEASE_TARGETS.filter((target) => manifest.hasNodeArchive(target));
  assert.deepEqual(
    linux.map((target) => manifest.nodeArchiveName(target, '0.2.0')),
    ['luwu-node-0.2.0-linux-amd64.tar.gz', 'luwu-node-0.2.0-linux-arm64.tar.gz'],
  );
  assert.deepEqual(
    linux.map((target) => `${target.os}-${target.arch}`),
    ['linux-x64', 'linux-arm64'],
    '只有 Linux 的 amd64 / arm64 有节点工具归档',
  );
  // 非 Linux 目标不产出节点工具归档：名字要不到，平台产物里也不许出现。
  for (const target of manifest.RELEASE_TARGETS.filter((item) => !manifest.hasNodeArchive(item))) {
    assert.throws(
      () => manifest.nodeArchiveName(target, '0.2.0'),
      /不发布节点工具归档/,
      `${target.os}-${target.arch} 不该有节点工具归档`,
    );
    const names = manifest.platformFileNames(target, '0.2.0');
    assert.equal(
      names.some((name) => manifest.isNodeArchive(name)),
      false,
      `${target.os}-${target.arch} 的平台产物里不该出现 luwu-node-`,
    );
  }
  // 两种前缀分得开：服务包是 luwu-<版本>-…，节点工具是 luwu-node-<版本>-…。
  assert.equal(manifest.isNodeArchive('luwu-0.2.0-linux-amd64.tar.gz'), false);
  assert.equal(manifest.isNodeArchive('luwu-guide-0.2.0.tar.gz'), false);
  assert.equal(manifest.isGuideArchive('luwu-node-0.2.0-linux-amd64.tar.gz'), false);
  assert.equal(manifest.isNodeArchive('luwu-node-0.2.0-linux-amd64.zip'), false, '节点工具只发 tar.gz');
  assert.equal(manifest.nodeArchiveName(manifest.findTarget('linux', 'arm64'), '1.2.3-rc.1'), 'luwu-node-1.2.3-rc.1-linux-arm64.tar.gz');
});

test('不支持的平台组合直接拒绝', () => {
  assert.throws(() => manifest.findTarget('win', 'arm64'), /不支持的平台组合/);
  assert.throws(() => manifest.findTarget('mac', ''), /不支持的平台组合/);
  assert.throws(() => manifest.requestedTarget(['--os', 'plan9'], {}), /未知参数|不支持的平台组合/);
});

test('平台组合可以来自环境变量，命令行参数优先', () => {
  assert.deepEqual(
    { os: manifest.requestedTarget([], { TARGET_OS: 'mac', TARGET_ARCH: 'x64' }).os, arch: 'x64' },
    { os: 'mac', arch: 'x64' },
  );
  const fromArgv = manifest.requestedTarget(['--os', 'linux', '--arch', 'arm64'], { TARGET_OS: 'mac', TARGET_ARCH: 'x64' });
  assert.deepEqual([fromArgv.os, fromArgv.arch], ['linux', 'arm64']);
});

test('版本标签只接受 v 加严格语义化版本', () => {
  assert.equal(semver.parseReleaseTag('v0.1.0'), '0.1.0');
  assert.equal(semver.parseReleaseTag('v1.2.3-rc.1'), '1.2.3-rc.1');
  for (const bad of ['0.1.0', 'V0.1.0', 'v', 'v1.2', 'release-1.2.3', 'v0.1.0+build', 'v01.2.3']) {
    assert.throws(() => semver.parseReleaseTag(bad), /严格|必须以 v 开头/, `${bad} 应被拒绝`);
  }
  for (const bad of ['0.1', '01.2.3', '1.2.3.4', '', '0.1.0-']) {
    assert.throws(() => semver.assertSemver(bad, 'x'), /不是严格的语义化版本/);
  }
});

test('electron-builder 命令行明确 --publish never 并写死产物名', () => {
  const target = manifest.findTarget('mac', 'x64');
  const args = packRelease.electronBuilderArgs('/cli.js', target, '0.1.0');
  assert.deepEqual(args.slice(1), [
    '--mac',
    'dmg',
    'zip',
    '--x64',
    '--publish',
    'never',
    '-c.mac.artifactName=LuWu-0.1.0-mac-x64.${ext}',
  ]);
  assert.equal(args.includes('always'), false);
  assert.equal(args.includes('onTagOrDraft'), false);
});

test('macOS 打包失败最多重试两次（共 3 次尝试），每次重试前清理 dist 并退避', () => {
  assert.equal(packRelease.packAttempts('mac'), 3, 'mac 目标共 3 次尝试');
  assert.equal(packRelease.packAttempts('win'), 1, 'windows 不重试');
  assert.equal(packRelease.packAttempts('linux'), 1, 'linux 不重试');
  assert.equal(packRelease.MAC_PACK_ATTEMPTS, 3);

  const events = [];
  let calls = 0;
  const used = packRelease.packageWithRetry({
    attempts: packRelease.packAttempts('mac'),
    cleanup: () => events.push('cleanup'),
    wait: (ms) => events.push(`wait:${ms}`),
    log: () => {},
    run: () => {
      calls += 1;
      events.push(`run:${calls}`);
      return { status: calls < 3 ? 1 : 0 };
    },
  });
  assert.equal(used, 3, '第 3 次尝试成功');
  assert.deepEqual(events, [
    'cleanup', 'run:1', 'wait:3000',
    'cleanup', 'run:2', 'wait:6000',
    'cleanup', 'run:3',
  ]);
});

test('macOS 打包三次都失败才报错；其他平台第一次失败就报错、不重试', () => {
  let calls = 0;
  assert.throws(
    () => packRelease.packageWithRetry({
      attempts: packRelease.packAttempts('mac'),
      cleanup: () => {},
      wait: () => {},
      log: () => {},
      run: () => {
        calls += 1;
        return { status: 2 };
      },
    }),
    /打包失败，退出码 2/,
  );
  assert.equal(calls, 3, 'mac 目标用满 3 次尝试');

  let once = 0;
  assert.throws(
    () => packRelease.packageWithRetry({
      attempts: packRelease.packAttempts('linux'),
      cleanup: () => {},
      wait: () => {
        throw new Error('非 mac 目标不应退避');
      },
      log: () => {},
      run: () => {
        once += 1;
        return { status: 1 };
      },
    }),
    /打包失败，退出码 1/,
  );
  assert.equal(once, 1, 'linux 目标只尝试一次');
});

test('electron-builder 根本起不来时不重试', () => {
  let calls = 0;
  assert.throws(
    () => packRelease.packageWithRetry({
      attempts: packRelease.packAttempts('mac'),
      cleanup: () => {},
      wait: () => {
        throw new Error('起不来的错误不应重试');
      },
      log: () => {},
      run: () => {
        calls += 1;
        return { error: new Error('spawn ENOENT') };
      },
    }),
    /electron-builder 无法执行：spawn ENOENT/,
  );
  assert.equal(calls, 1);
});

test('打包环境清空签名、公证与发布凭据', () => {
  const env = packRelease.unsignedEnv({ PATH: '/usr/bin', GH_TOKEN: 'secret', APPLE_ID: 'me@example.com', CSC_LINK: 'cert' });
  assert.equal(env.PATH, '/usr/bin', '其他环境变量原样保留');
  assert.equal(env.CSC_IDENTITY_AUTO_DISCOVERY, 'false');
  for (const key of ['CSC_LINK', 'CSC_KEY_PASSWORD', 'APPLE_ID', 'APPLE_APP_SPECIFIC_PASSWORD', 'APPLE_TEAM_ID', 'GH_TOKEN', 'GITHUB_TOKEN', 'WIN_CSC_LINK']) {
    assert.equal(env[key], '', `${key} 必须被清空`);
  }
});

test('清单护栏：发布为 null、不签名、不公证', () => {
  assert.doesNotThrow(() => packRelease.assertUnsignedConfig(desktopPkg, 'mac'));
  const published = { ...desktopPkg, build: { ...desktopPkg.build, publish: 'always' } };
  assert.throws(() => packRelease.assertUnsignedConfig(published, 'mac'), /build.publish 必须是 null/);
  const signed = { ...desktopPkg, build: { ...desktopPkg.build, mac: { ...desktopPkg.build.mac, identity: 'Developer ID' } } };
  assert.throws(() => packRelease.assertUnsignedConfig(signed, 'mac'), /mac.identity 必须是 null/);
  const notarised = { ...desktopPkg, build: { ...desktopPkg.build, mac: { ...desktopPkg.build.mac, notarize: true } } };
  assert.throws(() => packRelease.assertUnsignedConfig(notarised, 'mac'), /不应出现签名\/公证字段/);
  const editable = { ...desktopPkg, build: { ...desktopPkg.build, win: { ...desktopPkg.build.win, signAndEditExecutable: true } } };
  assert.throws(() => packRelease.assertUnsignedConfig(editable, 'win'), /signAndEditExecutable 必须是 false/);
});

test('打包装包核对：缺件与错名都失败，附属文件不算错名', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-pack-'));
  try {
    const expected = ['LuWu-0.1.0-mac-arm64.dmg', 'LuWu-0.1.0-mac-arm64.zip'];
    for (const name of expected) {
      fs.writeFileSync(path.join(dir, name), Buffer.alloc(2048, 1));
    }
    assert.equal(packRelease.collectArtifacts(dir, expected).length, 2);

    fs.writeFileSync(path.join(dir, 'LuWu-0.1.0-mac-arm64.zip.blockmap'), 'x');
    assert.equal(packRelease.collectArtifacts(dir, expected).length, 2, '附属文件不影响核对');

    fs.writeFileSync(path.join(dir, 'LuWu-0.1.0-mac.dmg'), Buffer.alloc(2048, 1));
    assert.throws(() => packRelease.collectArtifacts(dir, expected), /名字不对/);
    fs.rmSync(path.join(dir, 'LuWu-0.1.0-mac.dmg'));

    fs.rmSync(path.join(dir, expected[1]));
    assert.throws(() => packRelease.collectArtifacts(dir, expected), /缺少预期产物/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('汇总校验认格式签名，空壳过不去', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-verify-'));
  try {
    const write = (name, buffer) => {
      fs.writeFileSync(path.join(dir, name), buffer);
      return name;
    };
    const padding = Buffer.alloc(4096, 7);
    const zip = write('LuWu-0.1.0-mac-x64.zip', Buffer.concat([Buffer.from([0x50, 0x4b, 0x03, 0x04]), padding]));
    const exe = write('LuWu-0.1.0-win-x64.exe', Buffer.concat([Buffer.from([0x4d, 0x5a]), padding]));
    const deb = write('LuWu-0.1.0-linux-x64.deb', Buffer.concat([Buffer.from('!<arch>\n'), padding]));
    const appimage = write('LuWu-0.1.0-linux-x64.AppImage', Buffer.concat([Buffer.from([0x7f, 0x45, 0x4c, 0x46]), padding]));
    const tail = Buffer.alloc(512, 0);
    tail.write('koly', 0);
    const dmg = write('LuWu-0.1.0-mac-x64.dmg', Buffer.concat([padding, tail]));
    for (const name of [zip, exe, deb, appimage, dmg]) {
      assert.ok(verify.assertFormat(dir, name), `${name} 应被认出`);
    }

    const empty = write('LuWu-0.1.0-win-x64-empty.exe', Buffer.alloc(2048, 0));
    assert.throws(() => verify.assertFormat(dir, empty), /不是 PE/);
    const tiny = write('luwu-0.1.0-linux-amd64.tar.gz', Buffer.from([0x1f, 0x8b]));
    assert.throws(() => verify.assertFormat(dir, tiny), /不像一个可用的产物/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('汇总校验写出 SHA256SUMS，摘要与文件对得上', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-sums-'));
  try {
    fs.writeFileSync(path.join(dir, 'a.bin'), Buffer.from('a'));
    fs.writeFileSync(path.join(dir, 'b.bin'), Buffer.from('b'));
    const lines = verify.checksumLines(dir, ['b.bin', 'a.bin']);
    assert.equal(lines.length, 2);
    assert.match(lines[0], /^[0-9a-f]{64}  a\.bin$/);
    assert.match(lines[1], /^[0-9a-f]{64}  b\.bin$/);
    // sha256("a") 的已知值，防止摘要函数写错。
    assert.equal(lines[0].split('  ')[0], 'ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('锁文件换源：只改 resolved 的主机名，不动摘要与条目', () => {
  const text = fs.readFileSync(path.join(REPO_DIR, 'web', 'package-lock.json'), 'utf8');
  const { text: rewritten, replaced } = registry.rewriteLockfileText(text);
  assert.ok(replaced > 100, '仓库的锁文件确实指向国内镜像');
  assert.equal(rewritten.includes('registry.npmmirror.com'), false);
  assert.doesNotThrow(() => registry.assertNoMirrorLeft('web/package-lock.json', rewritten));
  assert.deepEqual(
    Object.keys(JSON.parse(rewritten).packages),
    Object.keys(JSON.parse(text).packages),
    '条目与顺序都不变',
  );
  const integrity = (JSON.parse(rewritten).packages['node_modules/react'] || {}).integrity;
  assert.match(integrity, /^sha512-/, '完整性摘要原样保留');
  assert.match(JSON.parse(rewritten).packages['node_modules/react'].resolved, /^https:\/\/registry\.npmjs\.org\//);
});

test('节点工具归档的成员校验：平铺的 luwu-node（可执行）+ LICENSE，出错就失败', () => {
  const packServer = require(path.join(SCRIPTS_DIR, 'pack-server.mjs'));
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-node-verify-'));
  const staging = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-node-stage-'));
  try {
    const binary = path.join(staging, 'luwu-node');
    const license = path.join(staging, 'LICENSE');
    // 节点工具是几 MB 的静态二进制；夹具按同样的形状造一份压不下去的内容（随机字节，
    // gzip 之后仍在 1024 字节下限之上）。
    const fakeBinary = () => Buffer.concat([Buffer.from([0x7f, 0x45, 0x4c, 0x46]), crypto.randomBytes(4096)]);
    fs.writeFileSync(binary, fakeBinary());
    fs.writeFileSync(license, 'MIT License\n');

    // 和 pack-server.mjs 用的是同一个命令：CGO_ENABLED=0 交叉编译、-trimpath、不带 webui 标签。
    const linux = manifest.findTarget('linux', 'arm64');
    assert.deepEqual(packServer.nodeGoBuildArgs('/tmp/luwu-node'), [
      'build',
      '-trimpath',
      '-o',
      '/tmp/luwu-node',
      './cmd/luwu-node',
    ]);
    assert.deepEqual(packServer.goBuildEnv(linux), { CGO_ENABLED: '0', GOOS: 'linux', GOARCH: 'arm64' });
    assert.equal(packServer.nodeGoBuildArgs('/tmp/x').includes('webui'), false, '节点工具没有页面，不带 webui 标签');
    assert.ok(packServer.goBuildArgs('/tmp/x').includes('webui'), '服务包仍然内嵌前端');

    const name = 'luwu-node-0.1.0-linux-amd64.tar.gz';
    const archive = path.join(dir, name);
    const build = (members) => {
      fs.rmSync(archive, { force: true });
      const result = spawnSync('tar', ['-czf', archive, ...members], { encoding: 'utf8' });
      assert.equal(result.status, 0, `tar 打包失败：${result.stderr}`);
      return archive;
    };
    // 正常的一件：正好两件平铺成员，luwu-node 带可执行位。
    fs.chmodSync(binary, 0o755);
    build(['-C', staging, 'luwu-node', 'LICENSE']);
    assert.equal(verify.assertFormat(dir, name), 'gzip');
    assert.doesNotThrow(() => verify.assertArchiveMembers(dir, name));

    // 少了 LICENSE。
    build(['-C', staging, 'luwu-node']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /成员不对：应有 \[LICENSE、luwu-node\]/);

    // 多出来路不明的一件。
    fs.writeFileSync(path.join(staging, 'README.md'), '# 说明书\n');
    build(['-C', staging, 'luwu-node', 'LICENSE', 'README.md']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /成员不对：应有 \[LICENSE、luwu-node\]/);
    fs.rmSync(path.join(staging, 'README.md'));

    // 丢了可执行位：解包即用就无从谈起。
    fs.chmodSync(binary, 0o644);
    build(['-C', staging, 'luwu-node', 'LICENSE']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /luwu-node 没有可执行位/);
    fs.chmodSync(binary, 0o755);

    // 空文件（哪怕有可执行位）。
    fs.writeFileSync(binary, '');
    build(['-C', staging, 'luwu-node', 'LICENSE']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /没有可执行位|luwu-node 是空文件/);
    fs.writeFileSync(binary, fakeBinary());
    fs.chmodSync(binary, 0o755);

    // 成员名往上跳（路径穿越）：解包就会写到当前目录外面去。
    build(['-P', '-C', staging, `../${path.basename(staging)}/luwu-node`, 'LICENSE']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /路径穿越/);

    // 绝对路径成员。两个成员都给绝对路径：这个用例不依赖当前工作目录。
    build(['-P', binary, license]);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /绝对路径/);

    // 成员名逐个核：子目录、反斜杠、重名都过不去。
    assert.doesNotThrow(() => verify.assertFlatMemberNames('x.tar.gz', ['luwu-node', 'LICENSE']));
    assert.throws(() => verify.assertFlatMemberNames('x.tar.gz', ['bin/luwu-node', 'LICENSE']), /子目录成员/);
    assert.throws(() => verify.assertFlatMemberNames('x.tar.gz', ['..\\luwu-node']), /绝对路径|路径穿越/);
    assert.throws(() => verify.assertFlatMemberNames('x.tar.gz', ['luwu-node', 'luwu-node']), /同名成员/);
    assert.throws(() => verify.assertFlatMemberNames('x.tar.gz', ['/etc/luwu-node']), /绝对路径/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
    fs.rmSync(staging, { recursive: true, force: true });
  }
});

test('服务包的成员校验同样不许路径穿越与子目录', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-server-verify-'));
  const staging = fs.mkdtempSync(path.join(os.tmpdir(), 'luwu-server-stage-'));
  try {
    const name = 'luwu-0.1.0-linux-amd64.tar.gz';
    const archive = path.join(dir, name);
    const binary = path.join(staging, 'luwu');
    fs.writeFileSync(binary, Buffer.alloc(4096, 1));
    fs.chmodSync(binary, 0o755);
    fs.writeFileSync(path.join(staging, 'LICENSE'), 'MIT License\n');

    const build = (members) => {
      fs.rmSync(archive, { force: true });
      const result = spawnSync('tar', ['-czf', archive, ...members], { encoding: 'utf8' });
      assert.equal(result.status, 0, `tar 打包失败：${result.stderr}`);
    };

    build(['-C', staging, 'luwu', 'LICENSE']);
    assert.doesNotThrow(() => verify.assertArchiveMembers(dir, name));

    // 少 LICENSE。
    build(['-C', staging, 'luwu']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /里没有 LICENSE/);

    // 路径穿越。
    build(['-P', '-C', staging, `../${path.basename(staging)}/luwu`, 'LICENSE']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /路径穿越/);

    // 塞进子目录（平铺契约被破坏）。
    fs.mkdirSync(path.join(staging, 'nested'), { recursive: true });
    fs.copyFileSync(path.join(staging, 'LICENSE'), path.join(staging, 'nested', 'LICENSE'));
    build(['-C', staging, 'luwu', 'nested/LICENSE']);
    assert.throws(() => verify.assertArchiveMembers(dir, name), /子目录成员/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
    fs.rmSync(staging, { recursive: true, force: true });
  }
});

test('CI 文档与验收记录在位', () => {
  const ci = fs.readFileSync(path.join(REPO_DIR, 'docs', 'ci.md'), 'utf8');
  const record = fs.readFileSync(path.join(REPO_DIR, 'docs', 'acceptance', '31.md'), 'utf8');
  assert.match(ci, /ci\.yml/);
  assert.match(ci, /-tags webui/);
  assert.match(ci, /--publish never/);
  assert.match(record, /#31/);
  assert.match(record, /L1/);
});
