'use strict';

// 用 Node mock 替换 electron 模块后 require 真实入口 src/main.js，
// 逐条驱动 Electron 会调用的回调：这样测的是入口本身，而不是一份复制品。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const helper = require('./helpers/electron-mock');
const { buildMenuTemplate } = require('../src/menu');

const OFFLINE_PAGE = path.join(__dirname, '..', 'src', 'offline.html');
const DEFAULT_URL = 'http://127.0.0.1:7777/';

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
  for (let i = 0; i < 6; i += 1) await Promise.resolve();
}

test('入口只开一个窗口，加载用户自己启动的回环根页面', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  assert.equal(entry.status, 'started');
  assert.equal(mock.windows.length, 1);
  const win = mock.windows[0];
  assert.deepEqual(win.loads[0], { kind: 'url', url: DEFAULT_URL });
  assert.equal(entry.state.window, win);
  // 窗口先隐藏，等 ready-to-show 再显示，避免白屏闪烁。
  assert.equal(win.shown, false);
  win.emit('ready-to-show');
  assert.equal(win.shown, true);
  assert.equal(mock.calls.quit, 0);
  assert.deepEqual(mock.calls.exit, []);
  assert.equal(mock.calls.fetches.length, 0, '首次加载不做任何探测请求');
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
  // 入口只依赖 electron 和本地模块：没有第三个外部依赖，也没有原生桥。
  const external = newModules().filter(
    (name) => !name.startsWith('.') && !name.startsWith('node:') && !path.isAbsolute(name),
  );
  assert.deepEqual([...new Set(external)], ['electron']);
});

test('端口可以明确指定：参数优先于环境变量', async (t) => {
  withEnv(t, { LUWU_DESKTOP_PORT: '8899' });
  const first = boot(t);
  await first.entry.ready;
  assert.deepEqual(first.mock.windows[0].loads[0], { kind: 'url', url: 'http://127.0.0.1:8899/' });

  withArgv(t, ['--port', '8900']);
  const second = boot(t);
  await second.entry.ready;
  assert.deepEqual(second.mock.windows[0].loads[0], { kind: 'url', url: 'http://127.0.0.1:8900/' });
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
  const { mock, entry } = boot(t);
  await entry.ready;
  const win = mock.windows[0];
  win.shown = false;
  win.focused = false;
  win.minimized = true;
  mock.app.events.emit('second-instance');
  assert.equal(win.shown, true);
  assert.equal(win.focused, true);
  assert.equal(win.minimized, false);
  assert.equal(mock.windows.length, 1, '不新建窗口');
});

test('页面发起的跳转：只有目标同源放行，其它一律阻止', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const wc = mock.windows[0].webContents;

  const sameOrigin = mock.createEvent();
  wc.emit('will-navigate', sameOrigin, `${DEFAULT_URL}tasks/18`);
  assert.equal(sameOrigin.prevented, false);

  // 换回环端口也不是白名单的一部分：阻止，并交给系统浏览器，不在应用内打开。
  const otherPort = mock.createEvent();
  wc.emit('will-navigate', otherPort, 'http://127.0.0.1:7778/');
  assert.equal(otherPort.prevented, true);
  assert.deepEqual(mock.calls.openExternal, ['http://127.0.0.1:7778/']);

  // 危险跳转不转发给系统：file:、javascript:、data: 直接丢掉。
  for (const url of ['file:///etc/passwd', 'javascript:alert(1)', 'data:text/html,<h1>x</h1>', 'smb://127.0.0.1/share']) {
    const event = mock.createEvent();
    wc.emit('will-navigate', event, url);
    assert.equal(event.prevented, true, `应阻止 ${url}`);
  }
  assert.deepEqual(mock.calls.openExternal, ['http://127.0.0.1:7778/'], '危险 scheme 不交给系统浏览器');
  assert.equal(mock.windows.length, 1);

  // 服务端重定向到外部同样阻止，但不交给系统浏览器。
  const redirect = mock.createEvent();
  wc.emit('will-redirect', redirect, 'https://example.com/');
  assert.equal(redirect.prevented, true);
  assert.deepEqual(mock.calls.openExternal, ['http://127.0.0.1:7778/']);

  const redirectSameOrigin = mock.createEvent();
  wc.emit('will-redirect', redirectSameOrigin, `${DEFAULT_URL}index.html`);
  assert.equal(redirectSameOrigin.prevented, false);
});

test('window.open 与 target=_blank 一律拒绝，只有 http(s) 交给系统浏览器', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const wc = mock.windows[0].webContents;

  assert.deepEqual(wc.requestOpenWindow('https://example.com/docs'), { action: 'deny' });
  assert.deepEqual(mock.calls.openExternal, ['https://example.com/docs']);

  assert.deepEqual(wc.requestOpenWindow('file:///etc/passwd'), { action: 'deny' });
  assert.deepEqual(wc.requestOpenWindow('javascript:alert(1)'), { action: 'deny' });
  assert.deepEqual(wc.requestOpenWindow('mailto:a@b.c'), { action: 'deny' });
  assert.deepEqual(mock.calls.openExternal, ['https://example.com/docs']);
  assert.equal(mock.windows.length, 1, '没有新窗口');
});

test('禁止附加 webview', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const wc = mock.windows[0].webContents;
  const event = mock.createEvent();
  wc.emit('will-attach-webview', event, {}, {});
  assert.equal(event.prevented, true);
});

test('权限一律拒绝：摄像头、麦克风、定位、通知、屏幕捕获都不给', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const ses = mock.windows[0].webContents.session;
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
  const { mock, entry } = boot(t);
  await entry.ready;
  const ses = mock.windows[0].webContents.session;
  assert.equal(ses.startDownload('backup.zip'), true, '下载事件被阻止');
  assert.deepEqual(entry.state.blockedDownloads, ['backup.zip']);
});

test('资源白名单拦截远端与白名单外的端口', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const ses = mock.windows[0].webContents.session;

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

test('服务不可达时展示本机离线页，写明目标与失败原因', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const win = mock.windows[0];
  const wc = win.webContents;

  // 子框架失败与被打断的跳转（ERR_ABORTED=-3）不进入离线态。
  wc.emit('did-fail-load', mock.createEvent(), -102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, false);
  assert.equal(entry.state.offline, false);
  wc.emit('did-fail-load', mock.createEvent(), -3, 'ERR_ABORTED', DEFAULT_URL, true);
  assert.equal(entry.state.offline, false);

  wc.emit('did-fail-load', mock.createEvent(), -102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  assert.equal(entry.state.offline, true);
  assert.equal(win.loads.length, 2);
  const offline = win.loads[1];
  assert.equal(offline.kind, 'file');
  assert.equal(offline.file, OFFLINE_PAGE);
  assert.equal(offline.query.url, DEFAULT_URL);
  assert.equal(offline.query.code, '-102');
  assert.equal(offline.query.reason, 'ERR_CONNECTION_REFUSED');
  assert.equal(fs.existsSync(OFFLINE_PAGE), true);
});

test('重试只探测目标根页面：服务回来就重新加载，否则继续等', async (t) => {
  const failing = boot(t, { fetchThrows: true });
  await failing.entry.ready;
  const failingWin = failing.mock.windows[0];
  failingWin.webContents.emit('did-fail-load', failing.mock.createEvent(), -102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  const loadsBefore = failingWin.loads.length;

  assert.equal(await failing.entry.retry(), false);
  assert.equal(failing.entry.state.retries, 1);
  assert.equal(failingWin.loads.length, loadsBefore, '服务没回来不重复加载');
  assert.deepEqual(failing.mock.calls.fetches, [{ url: DEFAULT_URL, init: { method: 'GET' } }]);
  assert.equal(failing.entry.state.offline, true);

  const healthy = boot(t, { fetchStatus: 200 });
  await healthy.entry.ready;
  const healthyWin = healthy.mock.windows[0];
  healthyWin.webContents.emit('did-fail-load', healthy.mock.createEvent(), -102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);

  assert.equal(await healthy.entry.retry(), true);
  assert.equal(healthy.entry.state.retries, 1);
  assert.deepEqual(healthyWin.loads.at(-1), { kind: 'url', url: DEFAULT_URL });
  // 服务端 5xx 仍然算不可达。
  const broken = boot(t, { fetchStatus: 503 });
  await broken.entry.ready;
  assert.equal(await broken.entry.retry(), false);
});

test('离线时自动重试走同一条路径', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { mock, entry } = boot(t, { fetchStatus: 200 });
  await entry.ready;
  const win = mock.windows[0];
  win.webContents.emit('did-fail-load', mock.createEvent(), -102, 'ERR_CONNECTION_REFUSED', DEFAULT_URL, true);
  assert.equal(entry.state.retries, 0);

  t.mock.timers.tick(1499);
  await flush();
  assert.equal(entry.state.retries, 0, '退避还没到时间');

  t.mock.timers.tick(1);
  await flush();
  assert.equal(entry.state.retries, 1, '首次退避 1.5 秒后重试');
  assert.deepEqual(win.loads.at(-1), { kind: 'url', url: DEFAULT_URL });
  assert.equal(entry.state.offline, true, '页面重新加载成功前仍在离线态');

  // 页面真的从目标源加载完成，才退出离线态。
  win.webContents.url = `${DEFAULT_URL}tasks`;
  win.webContents.emit('did-finish-load');
  assert.equal(entry.state.offline, false);
});

test('关闭窗口即退出桌面壳：不启动、不停止任何服务', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
  const win = mock.windows[0];
  win.close();
  assert.equal(mock.calls.quit, 1);
  assert.equal(entry.state.window, null);
  assert.equal(mock.calls.openExternal.length, 0);
  // 整个流程里没有产生过任何子进程，也就没有东西会因为关闭窗口而被停掉。
  const modules = helper.modulesRequested();
  assert.equal(modules.includes('child_process') || modules.includes('node:child_process'), false);
  assert.deepEqual(mock.calls.spawn, []);
});

test('应用菜单提供标准编辑快捷键与重试连接', async (t) => {
  const { mock, entry } = boot(t);
  await entry.ready;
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
