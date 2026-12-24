'use strict';

// 用 Node mock 替换 electron 模块后 require 真实入口 src/main.js，
// 逐条驱动 Electron 会调用的回调：这样测的是入口本身，而不是一份复制品。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const helper = require('./helpers/electron-mock');
const { buildMenuTemplate } = require('../src/menu');
const { PROBE_TIMEOUT_MS, RETRY_MIN_MS, partitionFor } = require('../src/app');
const { resolveTarget } = require('../src/target');

const OFFLINE_PAGE = path.join(__dirname, '..', 'src', 'offline.html');
const DEFAULT_URL = 'http://127.0.0.1:7777/';
const DEFAULT_PARTITION = 'persist:luwu-127.0.0.1-7777';

helper.installElectronMock(helper.createElectronMock());

// boot 以真实入口启动一次桌面壳，并在测试结束时清掉重试定时器。
function boot(t, mockOptions = {}) {
  const mock = helper.createElectronMock(mockOptions);
  helper.setElectronMock(mock);
  const before = helper.modulesRequested().length;
  const entry = helper.loadEntry();
  t.after(() => {
    if (entry && typeof entry.dispose === 'function') entry.dispose();
  });
  return { mock, entry, newModules: () => helper.modulesRequested().slice(before) };
}

function withEnv(t, patch) {
  const saved = new Map();
  for (const [key, value] of Object.entries(patch)) {
    saved.set(key, process.env[key]);
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
  }
  t.after(() => {
    for (const [key, value] of saved) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  });
}

function withArgv(t, args) {
  const added = args.length;
  process.argv.push(...args);
  t.after(() => {
    process.argv.splice(process.argv.length - added, added);
  });
}

async function flush() {
  for (let i = 0; i < 8; i += 1) await Promise.resolve();
}

// 一次「服务在线」的首屏：探测 200 HTML → 窗口加载目标根页面 → 主文档 200 提交。
async function bootOnline(t, mockOptions = {}) {
  const started = boot(t, mockOptions);
  await started.entry.ready;
  const win = started.mock.windows[0];
  win.webContents.didNavigate(DEFAULT_URL, 200);
  win.webContents.finishLoad(DEFAULT_URL);
  return { ...started, win, wc: win.webContents };
}

test('入口只开一个窗口：先探测目标根页面 200 HTML，再加载它', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  assert.equal(entry.status, 'started');
  assert.equal(mock.windows.length, 1);
  const win = mock.windows[0];
  assert.deepEqual(win.loads[0], { kind: 'url', url: DEFAULT_URL });
  assert.equal(entry.state.window, win);
  assert.equal(entry.state.offline, false);
  // 窗口先隐藏，等 ready-to-show 再显示，避免白屏闪烁。
  assert.equal(win.shown, false);
  win.emit('ready-to-show');
  assert.equal(win.shown, true);
  assert.equal(mock.calls.quit, 0);
  assert.deepEqual(mock.calls.exit, []);
  // 首屏也只对目标根页面做一次 GET 探测：只有 200 的 HTML 才算在线。
  assert.equal(mock.calls.fetches.length, 1);
  assert.equal(mock.calls.fetches[0].url, DEFAULT_URL);
  assert.equal(mock.calls.fetches[0].init.method, 'GET');
  assert.equal(mock.calls.fetches[0].init.redirect, 'error', '探测禁止重定向');
  assert.ok(mock.calls.fetches[0].init.signal, '探测带超时信号');
});

test('窗口不暴露 Node 与 IPC：无 preload、开启沙箱与上下文隔离', async (t) => {
  const { mock, entry, newModules } = boot(t);
  await entry.ready;
  const prefs = mock.windows[0].options.webPreferences;
  assert.equal(prefs.nodeIntegration, false);
  assert.equal(prefs.nodeIntegrationInWorker, false);
  assert.equal(prefs.nodeIntegrationInSubFrames, false);
  assert.equal(prefs.contextIsolation, true);
  assert.equal(prefs.sandbox, true);
  assert.equal(prefs.webviewTag, false);
  assert.equal(prefs.webSecurity, true);
  assert.equal(prefs.allowRunningInsecureContent, false);
  assert.equal(prefs.experimentalFeatures, false);
  assert.equal(prefs.navigateOnDragDrop, false);
  assert.equal(prefs.spellcheck, false, '拼写检查会去远端取词典，关掉');
  assert.equal(prefs.devTools, false);
  assert.equal('preload' in prefs, false, '没有 preload，就没有 IPC 桥');
  assert.equal('preloadURL' in prefs, false);
  assert.equal('enableRemoteModule' in prefs, false);

  // 入口既没有用 ipcMain，也没有用 contextBridge 或 dialog。
  assert.deepEqual(mock.calls.ipc, []);
  // 也没有任何原生进程能力：桌面端不启动、不停止服务。
  const modules = helper.modulesRequested();
  for (const forbidden of ['child_process', 'node:child_process', 'worker_threads', 'node:worker_threads']) {
    assert.equal(modules.includes(forbidden), false, `不应加载 ${forbidden}`);
  }
  assert.deepEqual(mock.calls.spawn, []);
  // 甚至没有碰过 shell：桌面端一次都不打开系统浏览器。
  assert.deepEqual(mock.calls.openExternal, []);
  // 入口只依赖 electron 和本地模块：没有第三个外部依赖，也没有原生桥。
  const external = newModules().filter(
    (name) => !name.startsWith('.') && !name.startsWith('node:') && !path.isAbsolute(name),
  );
  assert.deepEqual([...new Set(external)], ['electron']);
});

test('同一回环地址的不同端口用各自的 session partition，不共用 Cookie', async (t) => {
  const { mock, entry, win } = await bootOnline(t);
  // 窗口被钉在目标专属的 partition 上，而不是 defaultSession。
  assert.equal(mock.windows[0].options.webPreferences.partition, DEFAULT_PARTITION);
  assert.equal(entry.partition, DEFAULT_PARTITION);
  assert.equal(partitionFor(resolveTarget()), DEFAULT_PARTITION);
  assert.equal(partitionFor(resolveTarget({ argv: ['--port', '7778'] })), 'persist:luwu-127.0.0.1-7778');
  assert.equal(partitionFor(resolveTarget({ argv: ['--host', '::1'] })), 'persist:luwu-ipv6-7777');
  assert.equal(partitionFor(resolveTarget({ argv: ['--host', 'localhost'] })), 'persist:luwu-localhost-7777');

  // 权限 / 下载 / 资源白名单钉在目标自己的 session 上。
  const ses = mock.sessions.get(DEFAULT_PARTITION);
  assert.ok(ses, '入口应为目标建出专属 session');
  assert.equal(ses, win.webContents.session);
  assert.equal(typeof ses.permissionRequestHandler, 'function');
  assert.equal(typeof ses.requestFilter, 'function');
  assert.equal(ses.allowRequest(`${DEFAULT_URL}assets/index.js`), true);
  assert.equal(ses.allowRequest('http://127.0.0.1:7778/assets/index.js'), false);

  // 同一个回环地址上的另一个端口是另一个 session：Cookie 不共享。
  const otherPort = mock.electron.session.fromPartition('persist:luwu-127.0.0.1-7778');
  assert.notEqual(otherPort, ses);
  ses.cookies.set('luwu_session', 'abc');
  assert.equal(otherPort.cookies.get('luwu_session'), undefined, '7778 读不到 7777 的会话 Cookie');
  assert.notEqual(otherPort, mock.electron.session.defaultSession);
});

test('端口可以明确指定：参数优先于环境变量，partition 跟着端口走', async (t) => {
  withEnv(t, { LUWU_DESKTOP_PORT: '8899' });
  const first = boot(t);
  await first.entry.ready;
  assert.deepEqual(first.mock.windows[0].loads[0], { kind: 'url', url: 'http://127.0.0.1:8899/' });
  assert.equal(first.mock.windows[0].options.webPreferences.partition, 'persist:luwu-127.0.0.1-8899');

  withArgv(t, ['--port', '8900']);
  const second = boot(t);
  await second.entry.ready;
  assert.deepEqual(second.mock.windows[0].loads[0], { kind: 'url', url: 'http://127.0.0.1:8900/' });
  assert.equal(second.mock.windows[0].options.webPreferences.partition, 'persist:luwu-127.0.0.1-8900');
});

test('目标非法时不开窗口，直接以退出码 2 结束', async (t) => {
  withEnv(t, { LUWU_DESKTOP_PORT: '70000' });
  const { mock, entry } = boot(t);
  await entry.ready;
  assert.equal(entry.status, 'invalid-target');
  assert.deepEqual(mock.calls.exit, [2]);
  assert.equal(mock.windows.length, 0);
  assert.equal(mock.calls.quit, 0);
});

test('目标主机不是回环也拒绝启动', async (t) => {
  withEnv(t, { LUWU_DESKTOP_HOST: '0.0.0.0' });
  const { mock, entry } = boot(t);
  await entry.ready;
  assert.equal(entry.status, 'invalid-target');
  assert.deepEqual(mock.calls.exit, [2]);
  assert.equal(mock.windows.length, 0);
});

test('单实例：第二个进程立刻退出，不建窗口', async (t) => {
  const { mock, entry } = boot(t, { singleInstance: false });
  await entry.ready;
  assert.equal(entry.status, 'already-running');
  assert.equal(mock.calls.quit, 1);
  assert.equal(mock.windows.length, 0);
});

test('已有实例被唤起时把焦点交回窗口', async (t) => {
  const { mock, entry, win } = await bootOnline(t);
  win.shown = false;
  win.focused = false;
  win.minimized = true;
  mock.app.events.emit('second-instance');
  assert.equal(win.shown, true);
  assert.equal(win.focused, true);
  assert.equal(win.minimized, false);
  assert.equal(mock.windows.length, 1, '不新建窗口');
});

test('页面发起的跳转：只有目标同源放行，其它一律阻止且不交给系统', async (t) => {
  const { mock, wc } = await bootOnline(t);

  const sameOrigin = wc.navigate(`${DEFAULT_URL}tasks/18`);
  assert.equal(sameOrigin.prevented, false);

  // 换回环端口也不是白名单的一部分：阻止，而且不打开任何外部窗口或浏览器。
  const otherPort = wc.navigate('http://127.0.0.1:7778/');
  assert.equal(otherPort.prevented, true);
  assert.deepEqual(mock.calls.openExternal, [], '桌面端不做任何自动 openExternal');

  // 危险跳转与其他外部地址同样直接丢掉。
  for (const url of [
    'file:///etc/passwd',
    'javascript:alert(1)',
    'data:text/html,<h1>x</h1>',
    'smb://127.0.0.1/share',
    'https://example.com/',
    'mailto:a@b.c',
  ]) {
    const details = wc.navigate(url);
    assert.equal(details.prevented, true, `应阻止 ${url}`);
  }
  assert.deepEqual(mock.calls.openExternal, [], '拒绝的跳转不交给系统浏览器');
  assert.equal(mock.windows.length, 1);

  // 服务端重定向到外部同样阻止，不交给系统浏览器。
  const redirect = wc.redirect('https://example.com/');
  assert.equal(redirect.prevented, true);
  assert.deepEqual(mock.calls.openExternal, []);

  const redirectSameOrigin = wc.redirect(`${DEFAULT_URL}index.html`);
  assert.equal(redirectSameOrigin.prevented, false);
});

test('跳转判断兼容 Electron 45 的 details 参数与更早的 (event, url) 形状', async (t) => {
  const { mock, wc } = await bootOnline(t);

  // Electron 45：(details, url?, isSameDocument?, isMainFrame?, ...)，details 带 url。
  const blocked45 = wc.navigate('https://example.com/', { isMainFrame: true });
  assert.equal(blocked45.prevented, true);
  assert.equal(blocked45.url, 'https://example.com/', 'details 上带 url');
  const allowed45 = wc.navigate(`${DEFAULT_URL}settings`);
  assert.equal(allowed45.prevented, false);

  // 更早的 Electron：(event, url)。
  const blockedLegacy = wc.navigateLegacy('https://example.com/');
  assert.equal(blockedLegacy.prevented, true);
  const allowedLegacy = wc.navigateLegacy(`${DEFAULT_URL}tasks`);
  assert.equal(allowedLegacy.prevented, false);

  // 地址取不到时按拒绝处理，不能因为参数形状不对就放行。
  const empty = helper.createNavigationDetails('', true);
  wc.emit('will-navigate', empty, '', false, true, 1, 2);
  assert.equal(empty.prevented, true, '空地址一律拒绝');

  assert.deepEqual(mock.calls.openExternal, []);
});

test('window.open 与 target=_blank 一律拒绝，不打开外部程序', async (t) => {
  const { mock, wc } = await bootOnline(t);

  for (const url of ['https://example.com/docs', 'file:///etc/passwd', 'javascript:alert(1)', 'mailto:a@b.c']) {
    assert.deepEqual(wc.requestOpenWindow(url), { action: 'deny' }, `应拒绝 ${url}`);
  }
  assert.deepEqual(mock.calls.openExternal, [], '没有一次 shell.openExternal');
  assert.equal(mock.windows.length, 1, '没有新窗口');
});

test('禁止附加 webview', async (t) => {
  const { wc } = await bootOnline(t);
  const event = helper.createEvent();
  wc.emit('will-attach-webview', event, {}, {});
  assert.equal(event.prevented, true);
});

test('权限一律拒绝：摄像头、麦克风、定位、通知、屏幕捕获都不给', async (t) => {
  const { wc } = await bootOnline(t);
  const ses = wc.session;
  for (const permission of ['media', 'geolocation', 'notifications', 'clipboard-read', 'midi', 'display-capture', 'fullscreen']) {
    assert.equal(ses.askPermission(permission), false, `应拒绝 ${permission}`);
  }
  assert.equal(ses.permissionCheckHandler({}, 'notifications', 'http://127.0.0.1:7777'), false);
  assert.equal(ses.devicePermissionHandler({}, 'usb'), false);
  let media = null;
  ses.displayMediaHandler({}, (streams) => {
    media = streams;
  });
  assert.deepEqual(media, {}, '不给任何音视频流');
});

test('下载一律阻止，不落盘', async (t) => {
  const { entry, wc } = await bootOnline(t);
  assert.equal(wc.session.startDownload('backup.zip'), true, '下载事件被阻止');
  assert.deepEqual(entry.state.blockedDownloads, ['backup.zip']);
});

test('资源白名单拦截远端与白名单外的端口', async (t) => {
  const { entry, wc } = await bootOnline(t);
  const ses = wc.session;

  assert.equal(ses.allowRequest(`${DEFAULT_URL}assets/index.js`), true);
  assert.equal(ses.allowRequest('ws://127.0.0.1:7777/api/v1/events/ws'), true);
  assert.equal(ses.allowRequest(`${DEFAULT_URL}api/v1/health`), true);

  assert.equal(ses.allowRequest('https://cdn.example.com/xterm.css'), false);
  assert.equal(ses.allowRequest('http://127.0.0.1:7778/api/v1/health'), false);
  assert.equal(ses.allowRequest('ws://127.0.0.1:7780/api/v1/events/ws'), false);
  assert.equal(ses.allowRequest('file:///etc/passwd'), false);
  assert.equal(ses.allowRequest('devtools://devtools/bundled/inspector.html'), false);
  assert.deepEqual(entry.state.blockedRequests, [
    'https://cdn.example.com/xterm.css',
    'http://127.0.0.1:7778/api/v1/health',
    'ws://127.0.0.1:7780/api/v1/events/ws',
    'file:///etc/passwd',
    'devtools://devtools/bundled/inspector.html',
  ]);
});

test('首屏探测到 404/503（服务在跑但没带 webui）时提示构建方法并保持退避重试', async (t) => {
  for (const status of [404, 503]) {
    const { mock, entry } = boot(t, { fetchStatus: status, fetchContentType: 'text/plain; charset=utf-8' });
    await entry.ready;
    const win = mock.windows[0];
    assert.equal(entry.state.offline, true, `HTTP ${status} 不算在线`);
    assert.equal(win.loads.length, 1, '不回落到根页面，直接展示离线页');
    const offline = win.loads[0];
    assert.equal(offline.kind, 'file');
    assert.equal(offline.file, OFFLINE_PAGE);
    assert.equal(offline.query.url, DEFAULT_URL);
    assert.equal(offline.query.code, String(status));
    assert.equal(offline.query.hint, 'webui', '提示用 -tags webui 重新构建');
    assert.match(offline.query.reason, /Web UI/);
  }

  // 200 但不是 HTML 同样不算 Web UI。
  const notHtml = boot(t, { fetchStatus: 200, fetchContentType: 'application/json' });
  await notHtml.entry.ready;
  const win = notHtml.mock.windows[0];
  assert.equal(notHtml.entry.state.offline, true);
  assert.equal(win.loads[0].kind, 'file');
  assert.match(win.loads[0].query.reason, /application\/json/);
});

test('自动重试保持退避：404 一直重试、一直提示构建方法', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { mock, entry } = boot(t, { fetchStatus: 404 });
  await entry.ready;
  const win = mock.windows[0];
  assert.equal(entry.state.offline, true);
  assert.equal(entry.state.retries, 0);

  t.mock.timers.tick(RETRY_MIN_MS - 1);
  await flush();
  assert.equal(entry.state.retries, 0, '退避还没到时间');

  t.mock.timers.tick(1);
  await flush();
  assert.equal(entry.state.retries, 1, '首次退避 1.5 秒后重试');
  assert.equal(entry.state.offline, true, '仍然 404，不算在线');
  assert.equal(win.loads.length, 1, '没有把 404 页面当根页面加载');
  assert.equal(win.loads[0].query.hint, 'webui');

  // 退避翻倍：第二次要等 3 秒。
  t.mock.timers.tick(RETRY_MIN_MS * 2 - 1);
  await flush();
  assert.equal(entry.state.retries, 1, '第二次退避是 1.5 s × 2');
  t.mock.timers.tick(1);
  await flush();
  assert.equal(entry.state.retries, 2);
  assert.equal(mock.calls.fetches.length, 3, '首屏一次 + 两次自动重试探测');
});

test('服务不可达时展示本机离线页，写明目标与失败原因', async (t) => {
  const { entry, win, wc } = await bootOnline(t);

  // 子框架失败与被打断的跳转（ERR_ABORTED=-3）不进入离线态。
  wc.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, false);
  assert.equal(entry.state.offline, false);
  wc.failLoad(-3, 'ERR_ABORTED', DEFAULT_URL, true);
  assert.equal(entry.state.offline, false);

  wc.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  assert.equal(entry.state.offline, true);
  assert.equal(win.loads.length, 2);
  const offline = win.loads[1];
  assert.equal(offline.kind, 'file');
  assert.equal(offline.file, OFFLINE_PAGE);
  assert.equal(offline.query.url, DEFAULT_URL);
  assert.equal(offline.query.code, '-102');
  assert.equal(offline.query.reason, 'ERR_CONNECTION_REFUSED');
  assert.equal(offline.query.hint, '', '连不上服务时不提示构建方法，而是提示启动服务');
  assert.equal(fs.existsSync(OFFLINE_PAGE), true);
});

test('离线页加载完成不清掉退避定时器', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { mock, entry } = boot(t, { fetchStatus: 404 });
  await entry.ready;
  const win = mock.windows[0];
  const wc = win.webContents;
  assert.equal(entry.state.offline, true);
  const loadsAfterOffline = win.loads.length;

  // 离线页自己加载完成（URL 是 file://）：绝不能被当成「服务回来了」。
  wc.finishLoad();
  assert.equal(wc.getURL().startsWith('file://'), true, '当前确实是本机离线页');
  assert.equal(entry.state.offline, true);

  t.mock.timers.tick(RETRY_MIN_MS);
  await flush();
  assert.equal(entry.state.retries, 1, '定时器没有被离线页的 did-finish-load 清掉');
  assert.equal(win.loads.length, loadsAfterOffline, '仍然只显示离线页');
});

test('只有目标根页面 200 才算在线：404 页面加载完成也不退出离线态', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { mock, entry } = boot(t, { fetchStatus: 200 });
  await entry.ready;
  const win = mock.windows[0];
  const wc = win.webContents;
  wc.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  assert.equal(entry.state.offline, true);

  // 服务回来了：探测到 200 HTML，重新加载目标根页面。
  t.mock.timers.tick(RETRY_MIN_MS);
  await flush();
  assert.equal(entry.state.retries, 1);
  assert.deepEqual(win.loads.at(-1), { kind: 'url', url: DEFAULT_URL });
  assert.equal(entry.state.offline, true, '页面重新加载成功前仍在离线态');

  // 主文档以 404 提交：仍然不算在线。
  wc.didNavigate(DEFAULT_URL, 404);
  wc.finishLoad(DEFAULT_URL);
  assert.equal(entry.state.offline, true, '404 不是 Web UI');

  // 目标同源的 200 才算在线。
  wc.didNavigate(DEFAULT_URL, 200);
  wc.finishLoad(DEFAULT_URL);
  assert.equal(entry.state.offline, false);
});

test('重试只探测目标根页面：服务回来才加载，5xx/不可达继续等', async (t) => {
  const failing = boot(t, { fetchThrows: true });
  await failing.entry.ready;
  const failingWin = failing.mock.windows[0];
  failingWin.webContents.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  const loadsBefore = failingWin.loads.length;

  assert.equal(await failing.entry.retry(), false);
  assert.equal(failing.entry.state.retries, 1);
  assert.equal(failingWin.loads.length, loadsBefore, '服务没回来不重复加载');
  assert.equal(failing.mock.calls.fetches.length, 2, '首屏一次 + 重试一次，且都只探测根页面');
  for (const fetch of failing.mock.calls.fetches) {
    assert.equal(fetch.url, DEFAULT_URL);
    assert.equal(fetch.init.method, 'GET');
    assert.equal(fetch.init.redirect, 'error');
  }
  assert.equal(failing.entry.state.offline, true);
  assert.match(failing.entry.state.window.loads[0].query.reason, /ERR_CONNECTION_REFUSED/);

  const healthy = boot(t, { fetchStatus: 200, fetchContentType: 'text/html; charset=utf-8' });
  await healthy.entry.ready;
  const healthyWin = healthy.mock.windows[0];
  healthyWin.webContents.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);

  assert.equal(await healthy.entry.retry(), true);
  assert.equal(healthy.entry.state.retries, 1);
  assert.deepEqual(healthyWin.loads.at(-1), { kind: 'url', url: DEFAULT_URL });
  // 5xx 仍然算不可达。
  for (const status of [500, 503]) {
    const broken = boot(t, { fetchStatus: status, fetchContentType: 'text/html; charset=utf-8' });
    await broken.entry.ready;
    assert.equal(await broken.entry.retry(), false, `HTTP ${status} 不算在线`);
  }
});

test('探测失败路径：拒绝、超时与非 HTML 都留在离线态', async (t) => {
  // 连接被拒。
  const refused = boot(t, { fetchThrows: true });
  await refused.entry.ready;
  assert.equal(refused.entry.state.offline, true);
  assert.match(refused.mock.windows[0].loads[0].query.reason, /ERR_CONNECTION_REFUSED/);

  // 探测挂住：超时后走离线页，不会永远卡住。
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const hanging = boot(t, { fetchHang: true });
  await flush();
  assert.equal(hanging.entry.state.offline, false, '探测还没结束');
  t.mock.timers.tick(PROBE_TIMEOUT_MS);
  await flush();
  assert.equal(hanging.entry.state.offline, true);
  const hangingWin = hanging.mock.windows[0];
  assert.equal(hangingWin.loads[0].kind, 'file');
  assert.match(hangingWin.loads[0].query.reason, /探测超时/);
  assert.equal(hanging.mock.calls.fetches[0].init.redirect, 'error');
  assert.ok(hanging.mock.calls.fetches[0].init.signal, '超时靠 AbortSignal 掐掉探测');
});

test('加载被拒绝时进入离线态并继续退避，ERR_ABORTED 不算失败', async (t) => {
  const rejected = boot(t, {
    loadRejects: Object.assign(new Error('net::ERR_CONNECTION_REFUSED'), { code: 'ERR_CONNECTION_REFUSED' }),
  });
  await rejected.entry.ready;
  await flush();
  assert.equal(rejected.entry.state.offline, true);

  const aborted = boot(t, { loadRejects: Object.assign(new Error('ERR_ABORTED'), { code: -3 }) });
  await aborted.entry.ready;
  await flush();
  assert.equal(aborted.entry.state.offline, false, 'ERR_ABORTED 是被打断，不是服务不可达');
});

test('探测期间关闭窗口不会有任何后续加载或定时器', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let release = null;
  const gate = new Promise((resolve) => {
    release = resolve;
  });
  const { mock, entry } = boot(t, {
    fetchHandler: async () => {
      await gate;
      return { status: 200, headers: { get: () => 'text/html; charset=utf-8' } };
    },
  });
  await flush();
  const win = mock.windows[0];
  assert.equal(win.loads.length, 0, '探测还没回来');

  win.close();
  assert.equal(mock.calls.quit, 1);
  release();
  await flush();

  assert.equal(win.loads.length, 0, '窗口已销毁，不再加载任何东西');
  assert.equal(entry.state.window, null);
  // 探测回来的失败路径也不能再排定时器。
  t.mock.timers.tick(RETRY_MIN_MS * 4);
  await flush();
  assert.equal(entry.state.retries, 0);
});

test('关闭窗口即退出桌面壳：不启动、不停止任何服务', async (t) => {
  const { mock, entry, win } = await bootOnline(t);
  win.close();
  assert.equal(mock.calls.quit, 1);
  assert.equal(entry.state.window, null);
  assert.deepEqual(mock.calls.openExternal, []);
  // 整个流程里没有产生过任何子进程，也就没有东西会因为关闭窗口而被停掉。
  const modules = helper.modulesRequested();
  assert.equal(modules.includes('child_process') || modules.includes('node:child_process'), false);
  assert.deepEqual(mock.calls.spawn, []);
});

test('应用菜单提供标准编辑快捷键与重试连接', async (t) => {
  const { mock, entry } = await bootOnline(t);
  assert.equal(mock.calls.menus.length, 1);
  const template = mock.calls.menus[0];
  const mod = process.platform === 'darwin' ? 'Command' : 'Control';

  const edit = template.find((item) => item.label === '编辑');
  const roles = edit.submenu.filter((item) => item.role).map((item) => item.role);
  assert.deepEqual(roles, ['undo', 'redo', 'cut', 'copy', 'paste', 'selectAll']);
  const accelerators = Object.fromEntries(edit.submenu.filter((item) => item.role).map((item) => [item.role, item.accelerator]));
  assert.equal(accelerators.undo, `${mod}+Z`);
  assert.equal(accelerators.cut, `${mod}+X`);
  assert.equal(accelerators.copy, `${mod}+C`);
  assert.equal(accelerators.paste, `${mod}+V`);
  assert.equal(accelerators.selectAll, `${mod}+A`);

  const view = template.find((item) => item.label === '视图');
  const retry = view.submenu.find((item) => item.label === '重试连接');
  assert.equal(retry.accelerator, `${mod}+R`);
  assert.equal(view.submenu.some((item) => item.role === 'toggleDevTools'), false, '默认不给开发者工具');
  retry.click();
  await flush();
  assert.equal(entry.state.retries, 1, '菜单里的重试与自动重试是同一条路径');

  const windowMenu = template.find((item) => item.label === '窗口');
  assert.deepEqual(
    windowMenu.submenu.map((item) => item.role),
    ['minimize', 'zoom', 'close'],
  );
});

test('离线时自动重试走同一条路径', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { mock, entry } = boot(t, { fetchStatus: 200 });
  await entry.ready;
  const win = mock.windows[0];
  const wc = win.webContents;
  wc.failLoad(-102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  assert.equal(entry.state.retries, 0);

  t.mock.timers.tick(RETRY_MIN_MS - 1);
  await flush();
  assert.equal(entry.state.retries, 0, '退避还没到时间');

  t.mock.timers.tick(1);
  await flush();
  assert.equal(entry.state.retries, 1, '首次退避 1.5 秒后重试');
  assert.deepEqual(win.loads.at(-1), { kind: 'url', url: DEFAULT_URL });
  assert.equal(entry.state.offline, true, '页面重新加载成功前仍在离线态');

  // 页面真的从目标源以 200 加载完成，才退出离线态。
  wc.didNavigate(DEFAULT_URL, 200);
  wc.finishLoad(DEFAULT_URL);
  assert.equal(entry.state.offline, false);
});

test('菜单模板在 macOS 与非 macOS 上都提供标准编辑快捷键', () => {
  const mac = buildMenuTemplate({ isMac: true, onRetry: () => {} });
  assert.equal(mac[0].role === undefined && mac[0].label, 'LuWu');
  const macEdit = mac.find((item) => item.label === '编辑');
  const macAcc = Object.fromEntries(macEdit.submenu.filter((i) => i.role).map((i) => [i.role, i.accelerator]));
  assert.deepEqual(macAcc, {
    undo: 'Command+Z',
    redo: 'Shift+Command+Z',
    cut: 'Command+X',
    copy: 'Command+C',
    paste: 'Command+V',
    selectAll: 'Command+A',
  });

  const other = buildMenuTemplate({ isMac: false, onRetry: () => {} });
  assert.equal(other.some((item) => item.label === 'LuWu'), false, '非 macOS 没有应用菜单');
  const otherEdit = other.find((item) => item.label === '编辑');
  const otherAcc = Object.fromEntries(otherEdit.submenu.filter((i) => i.role).map((i) => [i.role, i.accelerator]));
  assert.deepEqual(otherAcc, {
    undo: 'Control+Z',
    redo: 'Control+Y',
    cut: 'Control+X',
    copy: 'Control+C',
    paste: 'Control+V',
    selectAll: 'Control+A',
  });

  // 菜单里没有任何会启动外部进程或打开新窗口的入口。
  const labels = other.flatMap((item) => item.submenu.map((sub) => sub.label || sub.role));
  for (const dangerous of ['openExternal', 'toggleDevTools']) {
    assert.equal(labels.includes(dangerous), false);
  }
});

test('开发者工具只在显式开启时出现', async (t) => {
  withEnv(t, { LUWU_DESKTOP_DEVTOOLS: '1' });
  const { mock, entry } = boot(t);
  await entry.ready;
  assert.equal(mock.windows[0].options.webPreferences.devTools, true);
  const template = mock.calls.menus[0];
  const view = template.find((item) => item.label === '视图');
  assert.equal(view.submenu.some((item) => item.role === 'toggleDevTools'), true);
  // 即便打开开发者工具，跳转与资源白名单也不放宽。
  assert.equal(entry.policy.isAllowedNavigation('http://example.com/'), false);
  assert.equal(entry.policy.isAllowedRequest('https://cdn.example.com/a.js'), false);
});
