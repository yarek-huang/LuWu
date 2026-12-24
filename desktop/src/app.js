'use strict';

// 桌面壳的全部装配。它不启动 Go 服务、不开子进程、不杀进程、不装任何原生桥：
// 它只是把 Electron 的入口回调接到 target.js（唯一目标）与 policy.js（白名单）上。
// 入口文件 src/main.js 只负责把真实的 electron 模块传进来，测试则传 Node mock。

const path = require('node:path');
const { resolveTarget } = require('./target');
const { createPolicy } = require('./policy');
const { buildMenuTemplate } = require('./menu');

// 本机离线提示页：服务没起来时展示，不加载任何远端资源。
const OFFLINE_PAGE = path.join(__dirname, 'offline.html');
// 离线重试退避：起手 1.5 秒，逐次翻倍，封顶 8 秒，服务一回来立刻重连。
const RETRY_MIN_MS = 1500;
const RETRY_MAX_MS = 8000;
// 只有显式设置该项才把开发者工具放进菜单，正式启动不带。
const DEVTOOLS_ENV = 'LUWU_DESKTOP_DEVTOOLS';
// 被拦下的请求/下载只留最近若干条：这些列表是给测试与排查看的，不该无限增长。
const BLOCKED_HISTORY = 50;

// remember 把一条记录追加到有界列表末尾。
function remember(list, value) {
  list.push(value);
  if (list.length > BLOCKED_HISTORY) list.splice(0, list.length - BLOCKED_HISTORY);
}

// bootstrap 装配整个桌面壳。返回的对象把测试需要的句柄交出去，生产入口不使用它们。
function bootstrap(electron, options = {}) {
  const { app, BrowserWindow, Menu, session, shell, net } = electron;
  const argv = options.argv || process.argv.slice(1);
  const env = options.env || process.env;
  const platform = options.platform || process.platform;
  const log = options.log || ((line) => process.stderr.write(`${line}\n`));
  const devTools = String(env[DEVTOOLS_ENV] || '') === '1';

  // 唯一目标：用户自己启动的回环服务。取不到合法目标就不开窗口。
  let target;
  try {
    target = resolveTarget({ argv, env });
  } catch (error) {
    log(`LuWu 桌面端无法启动：${error.message}`);
    app.exit(2);
    return { status: 'invalid-target', error, ready: Promise.resolve(null) };
  }

  const policy = createPolicy(target, { offlinePageFile: OFFLINE_PAGE, devTools });
  const state = {
    window: null,
    offline: false,
    retries: 0,
    blockedDownloads: [],
    blockedRequests: [],
  };

  let retryTimer = null;
  let retryDelay = RETRY_MIN_MS;

  function clearRetry() {
    if (retryTimer) {
      clearTimeout(retryTimer);
      retryTimer = null;
    }
  }

  // 单实例：第二个进程直接退出，把焦点交回第一个窗口。
  if (!app.requestSingleInstanceLock()) {
    app.quit();
    return { status: 'already-running', target, policy, state, ready: Promise.resolve(null), dispose: clearRetry };
  }

  app.on('second-instance', () => {
    const win = state.window;
    if (!win || (win.isDestroyed && win.isDestroyed())) return;
    if (win.isMinimized && win.isMinimized()) win.restore();
    win.show();
    win.focus();
  });

  // openExternal 只把 http(s) 链接交给系统浏览器。窗口本身不离开目标源，
  // 页面也拿不到这次调用的任何返回值或通道。
  function openExternal(url) {
    if (!policy.isSafeExternal(url)) return false;
    try {
      const pending = shell.openExternal(url);
      if (pending && typeof pending.catch === 'function') pending.catch(() => {});
      return true;
    } catch {
      return false;
    }
  }

  // guardContents 对每一个 webContents 生效，包括将来任何意外出现的子框架：
  // 不开子窗口、不许离开目标源、不许附加 webview。
  function guardContents(contents) {
    if (!contents) return;
    if (typeof contents.setWindowOpenHandler === 'function') {
      contents.setWindowOpenHandler(({ url }) => {
        openExternal(url);
        return { action: 'deny' };
      });
    }
    contents.on('will-navigate', (event, url) => {
      if (policy.isAllowedNavigation(url)) return;
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
      openExternal(url);
    });
    contents.on('will-redirect', (event, url) => {
      if (policy.isAllowedNavigation(url)) return;
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
    });
    contents.on('will-attach-webview', (event) => {
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
    });
  }

  // hardenSession 把权限、下载与资源白名单钉在会话上。
  function hardenSession(ses) {
    if (!ses) return;
    ses.setPermissionRequestHandler((_contents, permission, callback) => {
      callback(policy.isAllowedPermission(permission));
    });
    if (typeof ses.setPermissionCheckHandler === 'function') {
      ses.setPermissionCheckHandler(() => false);
    }
    if (typeof ses.setDevicePermissionHandler === 'function') {
      ses.setDevicePermissionHandler(() => false);
    }
    if (typeof ses.setDisplayMediaRequestHandler === 'function') {
      // 屏与窗口捕获一律不给：回调一个空对象就是不授权任何流。
      ses.setDisplayMediaRequestHandler((_request, callback) => callback({}));
    }
    ses.on('will-download', (event, item) => {
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
      const name = item && typeof item.getFilename === 'function' ? item.getFilename() : '';
      remember(state.blockedDownloads, name);
      log(`已阻止下载：${name || '(未知文件名)'}；桌面端不保存下载物`);
    });
    ses.webRequest.onBeforeRequest((details, callback) => {
      const allowed = policy.isAllowedRequest(details.url);
      if (!allowed) remember(state.blockedRequests, details.url);
      callback({ cancel: !allowed });
    });
  }

  app.on('web-contents-created', (_event, contents) => guardContents(contents));

  // probe 只是对目标根页面做一次 GET，判断服务是否回来了。桌面端不启动、
  // 不重启、不停止服务；这次探测之外它不做任何网络动作。
  async function probe() {
    if (!net || typeof net.fetch !== 'function') return false;
    try {
      const response = await net.fetch(target.url, { method: 'GET' });
      return Boolean(response) && Number(response.status) < 500;
    } catch {
      return false;
    }
  }

  function scheduleRetry(win) {
    clearRetry();
    retryTimer = setTimeout(() => {
      retryTimer = null;
      retryNow(win);
    }, retryDelay);
    retryDelay = Math.min(retryDelay * 2, RETRY_MAX_MS);
  }

  // retryNow 是自动化重试与菜单「重试连接」共用的唯一重连路径。
  async function retryNow(win) {
    const target_win = win || state.window;
    if (!target_win || (target_win.isDestroyed && target_win.isDestroyed())) return false;
    state.retries += 1;
    const reachable = await probe();
    if (!reachable) {
      scheduleRetry(target_win);
      return false;
    }
    clearRetry();
    retryDelay = RETRY_MIN_MS;
    target_win.loadURL(target.url);
    return true;
  }

  // showOffline 展示本机离线页：写明目标地址、失败原因与启动示例，并安排重试。
  function showOffline(win, errorCode, errorDescription) {
    if (!win || (win.isDestroyed && win.isDestroyed())) return;
    state.offline = true;
    win.loadFile(OFFLINE_PAGE, {
      query: {
        url: target.url,
        code: String(errorCode == null ? '' : errorCode),
        reason: String(errorDescription == null ? '' : errorDescription),
      },
    });
    scheduleRetry(win);
  }

  function wireOffline(win, contents) {
    contents.on('did-fail-load', (_event, errorCode, errorDescription, _validatedURL, isMainFrame) => {
      if (isMainFrame === false) return;
      // -3 是 ERR_ABORTED：跳转被策略拒绝或被新加载打断，不是服务不可达。
      if (errorCode === -3) return;
      log(`无法连接 ${target.url}（${errorCode} ${errorDescription}）`);
      showOffline(win, errorCode, errorDescription);
    });
    contents.on('did-finish-load', () => {
      const current = typeof contents.getURL === 'function' ? contents.getURL() : '';
      if (!policy.isAllowedNavigation(current)) return;
      // 页面确实来自目标源：退出离线态并把退避复位。
      state.offline = false;
      retryDelay = RETRY_MIN_MS;
      clearRetry();
    });
  }

  function createWindow() {
    const win = new BrowserWindow({
      width: 1280,
      height: 860,
      minWidth: 960,
      minHeight: 640,
      title: 'LuWu',
      show: false,
      backgroundColor: '#0f1115',
      autoHideMenuBar: false,
      webPreferences: {
        // 页面拿不到 Node，也没有任何 IPC 通道：不设 preload，
        // 关掉 nodeIntegration，打开 contextIsolation 与 Chromium 沙箱。
        nodeIntegration: false,
        nodeIntegrationInWorker: false,
        nodeIntegrationInSubFrames: false,
        contextIsolation: true,
        sandbox: true,
        webviewTag: false,
        webSecurity: true,
        allowRunningInsecureContent: false,
        experimentalFeatures: false,
        navigateOnDragDrop: false,
        spellcheck: false,
        devTools,
      },
    });
    state.window = win;
    const contents = win.webContents;
    hardenSession((contents && contents.session) || (session && session.defaultSession));
    wireOffline(win, contents);
    win.once('ready-to-show', () => win.show());
    win.on('closed', () => {
      clearRetry();
      state.window = null;
    });
    win.loadURL(target.url);
    return win;
  }

  function installMenu() {
    const template = buildMenuTemplate({
      isMac: platform === 'darwin',
      onRetry: () => retryNow(),
      devTools,
    });
    Menu.setApplicationMenu(Menu.buildFromTemplate(template));
  }

  const ready = app.whenReady().then(() => {
    installMenu();
    createWindow();
    return state;
  });

  // 关闭窗口就退出桌面壳。服务由用户自己启动，所以退出桌面端不会停止它，
  // 桌面端也从不持有任何能够停止它的句柄。
  app.on('window-all-closed', () => {
    clearRetry();
    app.quit();
  });

  app.on('before-quit', () => clearRetry());

  return {
    status: 'started',
    target,
    policy,
    state,
    ready,
    retry: (win) => retryNow(win),
    dispose: clearRetry,
  };
}

module.exports = {
  OFFLINE_PAGE,
  RETRY_MIN_MS,
  RETRY_MAX_MS,
  DEVTOOLS_ENV,
  bootstrap,
};
