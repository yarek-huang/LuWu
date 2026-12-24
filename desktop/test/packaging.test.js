'use strict';

// 锁文件、打包配置与文档的静态校验。这些检查不需要安装依赖，也不需要运行 Electron。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const DESKTOP_DIR = path.join(__dirname, '..');
const REPO_DIR = path.join(DESKTOP_DIR, '..');

const pkg = JSON.parse(fs.readFileSync(path.join(DESKTOP_DIR, 'package.json'), 'utf8'));
const lock = JSON.parse(fs.readFileSync(path.join(DESKTOP_DIR, 'package-lock.json'), 'utf8'));
const readme = fs.readFileSync(path.join(DESKTOP_DIR, 'README.md'), 'utf8');

// Electron 只为最新的三个稳定大版本提供安全更新（截至 2026-12 是 43/44/45）。
// 固定版本必须落在这条支持线上，且不能是 beta / nightly。
const MIN_SUPPORTED_MAJOR = 43;

test('入口与脚本指向存在的文件', () => {
  assert.equal(pkg.main, 'src/main.js');
  for (const file of ['src/main.js', 'src/app.js', 'src/target.js', 'src/policy.js', 'src/menu.js', 'src/offline.html']) {
    assert.equal(fs.existsSync(path.join(DESKTOP_DIR, file)), true, `${file} 应存在`);
  }
  assert.equal(pkg.scripts.dev, 'node scripts/dev.mjs');
  assert.equal(pkg.scripts.pack, 'node scripts/pack-unsigned.mjs');
  assert.equal(pkg.scripts.start, 'electron .');
  assert.equal(pkg.scripts.test, 'node --test "test/**/*.test.js"');
  for (const file of ['scripts/dev.mjs', 'scripts/pack-unsigned.mjs']) {
    assert.equal(fs.existsSync(path.join(DESKTOP_DIR, file)), true, `${file} 应存在`);
  }
});

test('Electron 固定到受支持的稳定版本，没有范围符号', () => {
  const version = pkg.devDependencies.electron;
  assert.match(version, /^\d+\.\d+\.\d+$/, 'electron 必须精确固定，不能带 ^ ~ > * 之类的范围');
  assert.equal(/beta|nightly|alpha|rc/i.test(version), false, '不能用预览版本');
  const major = Number(version.split('.')[0]);
  assert.ok(major >= MIN_SUPPORTED_MAJOR, `Electron ${version} 已不在支持线上（需要 >= ${MIN_SUPPORTED_MAJOR}.x）`);
  assert.match(pkg.devDependencies['electron-builder'], /^\d+\.\d+\.\d+$/);
});

test('锁文件与清单一致，且包含完整性摘要', () => {
  assert.ok(Number(lock.lockfileVersion) >= 3, '使用 npm 的 lockfileVersion 3');
  assert.equal(lock.name, pkg.name);
  assert.equal(lock.packages[''].devDependencies.electron, pkg.devDependencies.electron);
  assert.equal(lock.packages[''].devDependencies['electron-builder'], pkg.devDependencies['electron-builder']);
  assert.equal(lock.packages[''].name, pkg.name);
  assert.equal(lock.packages[''].version, pkg.version);

  const electron = lock.packages['node_modules/electron'];
  assert.ok(electron, '锁文件里必须有 electron');
  assert.equal(electron.version, pkg.devDependencies.electron, '锁定的 electron 版本必须与清单一致');
  assert.match(electron.integrity, /^sha512-/, 'electron 必须有 sha512 完整性摘要');
  assert.match(electron.resolved, /^https:\/\//, 'resolved 必须是明确的可下载地址');
  assert.equal(electron.dev, true);
  assert.ok(lock.packages['node_modules/electron-builder'], '锁文件里必须有 electron-builder');

  // 运行时没有第三方依赖：桌面端只用 Electron 与本地模块。
  assert.equal(pkg.dependencies, undefined);
  assert.equal(lock.packages[''].dependencies, undefined);
});

test('打包配置只产未签名的目录产物，不发布', () => {
  const build = pkg.build;
  assert.equal(build.appId, 'dev.luwu.desktop');
  assert.equal(build.productName, 'LuWu');
  assert.equal(build.asar, true, '打进 asar，避免裸文件树');
  assert.equal(build.npmRebuild, false, '没有原生模块要重建');
  assert.equal(build.publish, null, '绝不自动发布');
  assert.equal(build.directories.output, 'dist');
  assert.equal(build.afterSign, undefined);
  assert.equal(build.afterPack, undefined);
  assert.equal(build.artifactBuildCompleted, undefined);

  // 进包的文件是白名单：只有运行时源码与清单，测试与脚本不进包。
  assert.deepEqual(build.files, ['src/**/*', 'package.json']);

  // 签名显式关闭：mac 不找身份、不做公证；Windows 不签也不改可执行文件。
  assert.equal(build.mac.identity, null);
  assert.equal(build.mac.hardenedRuntime, false);
  assert.equal(build.mac.gatekeeperAssess, false);
  assert.equal(build.win.signAndEditExecutable, false);

  // Linux deb 的必需元数据：homepage 指向仓库，maintainer 用贡献者名义加 noreply 邮箱，
  // 不放任何个人真实邮箱——缺这两项 electron-builder 直接拒绝出 deb。
  assert.equal(pkg.homepage, 'https://github.com/yarek-huang/LuWu');
  assert.equal(build.linux.maintainer, 'LuWu contributors <yarek-huang@users.noreply.github.com>');
  for (const key of ['certificateFile', 'certificateSubjectName', 'signingHashAlgorithms', 'notarize']) {
    assert.equal(build.mac[key], undefined, `不应配置签名相关字段 ${key}`);
  }

  // 三平台都只出目录目标：不生成安装器，也不产出需要签名的分发格式。
  for (const platform of ['mac', 'win', 'linux']) {
    const targets = build[platform].target;
    assert.ok(Array.isArray(targets) && targets.length > 0, `${platform} 需要明确的目标`);
    for (const target of targets) {
      assert.equal(target.target, 'dir', `${platform} 只做未签名目录`);
      assert.ok(Array.isArray(target.arch) && target.arch.length > 0);
    }
  }
  assert.deepEqual(build.mac.target[0].arch, ['x64', 'arm64']);
  assert.deepEqual(build.win.target[0].arch, ['x64']);
  assert.deepEqual(build.linux.target[0].arch, ['x64']);
});

test('未签名打包脚本强制关闭签名与公证，并调用 --dir', () => {
  const script = fs.readFileSync(path.join(DESKTOP_DIR, 'scripts', 'pack-unsigned.mjs'), 'utf8');
  assert.match(script, /--dir/);
  assert.match(script, /--publish/);
  assert.match(script, /'never'/);
  assert.match(script, /CSC_IDENTITY_AUTO_DISCOVERY:\s*'false'/);
  assert.match(script, /CSC_LINK:\s*''/);
  assert.match(script, /APPLE_ID:\s*''/);
  assert.match(script, /GH_TOKEN:\s*''/);
  // 脚本只做打包，不运行产物、不启动服务。
  assert.equal(/electron\s+\./.test(script), false);
  assert.equal(/"electron Path"/.test(script), false);
});

test('开发启动脚本把目标解析交给同一套回环校验', () => {
  const script = fs.readFileSync(path.join(DESKTOP_DIR, 'scripts', 'dev.mjs'), 'utf8');
  assert.match(script, /from '\.\.\/src\/target\.js'/, '复用同一套目标解析');
  assert.match(script, /resolveTarget/);
  assert.match(script, /桌面端不启动/);
});

test('Go 服务与桌面端的分工写在文档里：-tags webui、回环 7777、独立启动', () => {
  assert.match(readme, /-tags webui/, '说明 Web 组提供的 webui 构建');
  assert.match(readme, /127\.0\.0\.1:7777/);
  assert.match(readme, /LUWU_DESKTOP_PORT/);
  for (const platformName of ['macOS', 'Windows', 'Linux']) {
    assert.match(readme, new RegExp(platformName), `README 需要覆盖 ${platformName}`);
  }
  // 桌面端不接管服务生命周期。
  assert.match(readme, /不启动/);
  assert.match(readme, /不签名|未签名/);
});

test('验收记录 docs/acceptance/30.md 存在', () => {
  const doc = path.join(REPO_DIR, 'docs', 'acceptance', '30.md');
  assert.equal(fs.existsSync(doc), true, '需要 docs/acceptance/30.md');
  const content = fs.readFileSync(doc, 'utf8');
  assert.match(content, /#30/);
  assert.match(content, /L1/);
});

test('离线提示页可以独立渲染：CSP 收紧且不加载任何远端资源', () => {
  const html = fs.readFileSync(path.join(DESKTOP_DIR, 'src', 'offline.html'), 'utf8');
  assert.match(html, /Content-Security-Policy/);
  assert.match(html, /default-src 'none'/);
  assert.equal(/<script[^>]+src=/.test(html), false, '不带外部脚本');
  assert.equal(/<link[^>]+href="http/.test(html), false, '不带外部样式或字体');
  assert.equal(/<img[^>]+src="http/.test(html), false, '不带外部图片');
  // 唯一的 http 链接是重试链接本身，由主进程写入查询串后替换。
  const httpRefs = html.match(/href="http[^"]*"/g) || [];
  assert.deepEqual(httpRefs, ['href="http://127.0.0.1:7777/"']);
  assert.match(html, /服务没有响应/);
  assert.match(html, /重试/);
});

test('运行时源码不使用任何被禁止的原生能力', () => {
  const sources = fs
    .readdirSync(path.join(DESKTOP_DIR, 'src'))
    .filter((name) => name.endsWith('.js'))
    .map((name) => ({
      name,
      text: fs.readFileSync(path.join(DESKTOP_DIR, 'src', name), 'utf8'),
    }));
  assert.ok(sources.length >= 5);
  for (const { name, text } of sources) {
    for (const forbidden of [
      'child_process',
      'ipcMain',
      'ipcRenderer',
      'contextBridge',
      'webContents.send',
      'executeJavaScript',
      'shell.openPath',
      // 一次自动 openExternal 都不许有：窗口与外链直接拒绝。
      'openExternal',
      'nodeIntegration: true',
      'sandbox: false',
      'contextIsolation: false',
      'webSecurity: false',
      'enableRemoteModule',
    ]) {
      assert.equal(text.includes(forbidden), false, `${name} 不应出现 ${forbidden}`);
    }
  }
});

test('在线判定与探测的硬性要求写在实现里', () => {
  const app = fs.readFileSync(path.join(DESKTOP_DIR, 'src', 'app.js'), 'utf8');
  // 探测禁重定向、有超时上限。
  assert.match(app, /redirect:\s*'error'/, '探测必须禁止重定向');
  assert.match(app, /PROBE_TIMEOUT_MS/);
  assert.match(app, /AbortController/, '超时靠 AbortSignal 掐断探测');
  // 只有 200 的 HTML 才算在线（判定在 policy 里）。
  assert.match(app, /isWebuiRootResponse/);
  assert.match(app, /isOnlineNavigation/);
  // Cookie 按目标隔离：窗口显式挂到目标专属 partition。
  assert.match(app, /partition,/, 'webPreferences 必须带 partition');
  assert.match(app, /fromPartition/);
  // loadURL 的 Promise 必须被接住，离线页的 loadFile 也一样。
  assert.match(app, /\.catch\(/, 'loadURL / loadFile 的拒绝必须处理');
  // 离线页加载完成不能清掉退避定时器。
  assert.match(app, /isOfflinePage\(current\)/, 'did-finish-load 必须排除离线页');
});

test('Electron 45 的导航事件参数形状被记录并兼容', () => {
  const app = fs.readFileSync(path.join(DESKTOP_DIR, 'src', 'app.js'), 'utf8');
  const readmeText = fs.readFileSync(path.join(DESKTOP_DIR, 'README.md'), 'utf8');
  assert.match(app, /readNavigation/, '导航事件参数要走兼容读取');
  assert.match(app, /details/, '使用 Electron 45 的 details 参数');
  assert.match(readmeText, /Electron 45/, 'README 需要写明核对过的 Electron 45 参数形状');
  assert.match(readmeText, /details/, 'README 说明 details 参数');
});

test('离线页在服务没带 webui 时给出 -tags webui 构建方法', () => {
  const html = fs.readFileSync(path.join(DESKTOP_DIR, 'src', 'offline.html'), 'utf8');
  assert.match(html, /id="build"/);
  assert.match(html, /go build -tags webui/);
  assert.match(html, /hint.*webui|webui.*hint/s, '构建说明只由主进程写入的 hint 触发');
});
