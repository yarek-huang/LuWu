'use strict';

// 桌面壳的全部装配。它不启动 Go 服务、不开子进程、不杀进程、不装任何原生桥：
// 它只是把 Electron 的入口回调接到 target.js（唯一目标）与 policy.js（白名单）上。
// 入口文件 src/main.js 只负责把真实的 electron 模块传进来，测试则传 Node mock。
// 这里也一次都不打开系统浏览器：窗口与外部链接一律直接拒绝。

const path = require('node:path');
const { resolveTarget } = require('./target');
const { createPolicy, isWebuiRootResponse, missesWebui } = require('./policy');
const { buildMenuTemplate } = require('./menu');

// 本机离线提示页：服务没起来（或没带 webui 构建）时展示，不加载任何远端资源。
const OFFLINE_PAGE = path.join(__dirname, 'offline.html');
// 离线重试退避：起手 1.5 秒，逐次翻倍，封顶 8 秒，服务一回来立刻重连。
const RETRY_MIN_MS = 1500;
const RETRY_MAX_MS = 8000;
// 探测必须有上限：服务半死不活时不能把重试路径永远挂住。
const PROBE_TIMEOUT_MS = 4000;
// 只有显式设置该项才把开发者工具放进菜单，正式启动不带。
const DEVTOOLS_ENV = 'LUWU_DESKTOP_DEVTOOLS';
// 被拦下的请求/下载只留最近若干条：这些列表是给测试与排查看的，不该无限增长。
const BLOCKED_HISTORY = 50;
// 离线页看到这个 hint 才展开「怎么用 -tags webui 重新构建」的说明。
const WEBUI_HINT = 'webui';

// remember 把一条记录追加到有界列表末尾。
function remember(list, value) {
  list.push(value);
  if (list.length > BLOCKED_HISTORY) list.splice(0, list.length - BLOCKED_HISTORY);
}

// partitionFor 按「主机 + 端口」给目标切一个独立的 Electron session partition。
// 同一个回环地址的不同端口在 Chromium 里属于同一个 site，Cookie 并不按端口隔离：
// 只用 defaultSession 的话，7777 上的会话 Cookie 会被 7778 上的页面带上。
function partitionFor(target) {
  const host = target.host.includes(':') ? 'ipv6' : target.host.replace(/[^a-z0-9.-]+/gi, '-');
  return `persist:luwu-${host}-${target.port}`;
}

// readNavigation 兼容 Electron 45 的导航事件参数形状。
// 45 起 will-navigate / will-redirect 的第一个参数是 details —— 它自己就是可以
// preventDefault() 的事件对象，并带 url / isMainFrame；后面跟着已弃用的旧位置参数
// (url, isSameDocument, isMainFrame, frameProcessId, frameRoutingId)。
// 更早的 Electron 只发 (event, url, ...)。两种形状都认，优先取 details.url。
function readNavigation(args) {
  const [first, second, third, fourth] = args;
  if (first && typeof first === 'object' && typeof first.url === 'string') {
    return { event: first, url: first.url, isMainFrame: first.isMainFrame !== false };
  }
  return {
    event: first,
    url: typeof second === 'string' ? second : '',
    // 旧签名:(event, url, isInPlace/isSameDocument, isMainFrame)，
    // 缺省时按主框架处理，不能因为参数缺失就放行。
    isMainFrame: fourth !== false,
  };
}

// bootstrap 装配整个桌面壳。返回的对象把测试需要的句柄交出去，生产入口不使用它们。
function bootstrap(electron, options = {}) {
  // 特意不取 shell:桌面端没有任何自动打开系统浏览器的路径。
  const { app, BrowserWindow, Menu, session, net } = electron;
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
  const partition = partitionFor(target);
  const state = {
    window: null,
    offline: false,
    retries: 0,
    blockedDownloads: [],
    blockedRequests: [],
  };

  let retryTimer = null;
  let retryDelay = RETRY_MIN_MS;
  // stopped 覆盖所有「这个壳已经收了」的路径：窗口关闭、退出、dispose。
  // 任何异步回调（探测、loadURL 的 Promise、定时器）回来都要先看它，
  // 这样关闭窗口与挂在半空的探测之间不会互相打架。
  let stopped = false;

  function clearRetry() {
    if (retryTimer) {
      clearTimeout(retryTimer);
      retryTimer = null;
    }
  }

  function stop() {
    stopped = true;
    clearRetry();
  }

  // 单实例：第二个进程直接退出，把焦点交回第一个窗口。
  if (!app.requestSingleInstanceLock()) {
    app.quit();
    return {
      status: 'already-running',
      target,
      partition,
      policy,
      state,
      ready: Promise.resolve(null),
      dispose: stop,
    };
  }

  app.on('second-instance', () => {
    const win = state.window;
    if (!isUsable(win)) return;
    if (win.isMinimized && win.isMinimized()) win.restore();
    win.show();
    win.focus();
  });

  // isUsable 判断窗口是否还活着：已销毁或壳已停止都不再往上写任何东西。
  function isUsable(win) {
    if (stopped) return false;
    if (!win) return false;
    if (typeof win.isDestroyed === 'function' && win.isDestroyed()) return false;
    return true;
  }

  function currentURL(contents) {
    if (!contents || typeof contents.getURL !== 'function') return '';
    try {
      return String(contents.getURL() || '');
    } catch {
      return '';
    }
  }

  // guardContents 对每一个 webContents 生效，包括将来任何意外出现的子框架：
  // 不开子窗口、不许离开目标源、不许附加 webview。任何被拒的目标都直接丢弃，
  // 不转交系统浏览器，也不给页面任何返回值。
  function guardContents(contents) {
    if (!contents) return;
    if (typeof contents.setWindowOpenHandler === 'function') {
      contents.setWindowOpenHandler((details) => {
        log(`已拒绝新窗口：${(details && details.url) || '(未知地址)'}`);
        return { action: 'deny' };
      });
    }
    contents.on('will-navigate', (...args) => {
      const navigation = readNavigation(args);
      if (policy.isAllowedNavigation(navigation.url)) return;
      blockNavigation(navigation, '跳转');
    });
    contents.on('will-redirect', (...args) => {
      const navigation = readNavigation(args);
      if (policy.isAllowedNavigation(navigation.url)) return;
      blockNavigation(navigation, '重定向');
    });
    contents.on('will-attach-webview', (event) => {
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
      log('已拒绝附加 webview');
    });
  }

  function blockNavigation(navigation, what) {
    const event = navigation.event;
    if (event && typeof event.preventDefault === 'function') event.preventDefault();
    log(`已阻止${what}：${navigation.url || '(未知地址)'}`);
  }

  // hardenSession 把权限、下载与资源白名单钉在目标自己的 session 上。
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

  // sessionFor 取目标自己的 partition session：Cookie / 存储 / 权限都按目标隔离，
  // 同一回环地址上的另一个端口读不到这个目标的会话。
  function sessionFor(contents) {
    if (session && typeof session.fromPartition === 'function') return session.fromPartition(partition);
    return (contents && contents.session) || (session && session.defaultSession);
  }

  app.on('web-contents-created', (_event, contents) => guardContents(contents));

  // describeFailure 把一次探测失败写成离线页能显示的失败原因。
  function describeProbeFailure(error) {
    const name = String((error && error.name) || '');
    if (name === 'AbortError' || name === 'TimeoutError') {
      return { kind: 'timeout', status: 0, reason: `探测超时（${PROBE_TIMEOUT_MS} ms 内没有响应）` };
    }
    const code = String((error && (error.code || error.errno)) || '');
    const message = String((error && error.message) || '未知错误');
    return { kind: 'unreachable', status: 0, reason: code ? `${code} ${message}` : message };
  }

  // probe 只对目标根页面做一次 GET，判断「服务在线，并且真的在提供 Web UI」。
  // 判据是严格的：只有 200 + text/html 才算在线；404/503（以及任何其它响应）
  // 说明服务在跑但没把根页面交出来——通常是没带 -tags webui 构建。
  // 探测禁止重定向，并且有超时上限；这次请求之外它不做任何网络动作。
  async function probe() {
    if (!net || typeof net.fetch !== 'function') {
      return { online: false, kind: 'unreachable', status: 0, reason: '无法探测：当前环境没有 net.fetch' };
    }
    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    const timer = controller ? setTimeout(() => controller.abort(), PROBE_TIMEOUT_MS) : null;
    const init = { method: 'GET', redirect: 'error' };
    if (controller) init.signal = controller.signal;
    let response;
    try {
      response = await net.fetch(target.url, init);
    } catch (error) {
      return { online: false, ...describeProbeFailure(error) };
    } finally {
      if (timer) clearTimeout(timer);
    }
    const status = Number(response && response.status);
    const contentType = headerValue(response, 'content-type');
    if (isWebuiRootResponse(status, contentType)) {
      return { online: true, kind: 'online', status };
    }
    const reason = describeBadRootResponse(status, contentType);
    // code 带上响应码：离线页据此显示「HTTP 404」并展开「怎么用 -tags webui 重建」。
    return {
      online: false,
      kind: missesWebui(status) ? 'no-webui' : 'bad-status',
      status,
      code: String(status),
      reason,
    };
  }

  function headerValue(response, name) {
    const headers = response && response.headers;
    if (!headers) return '';
    if (typeof headers.get === 'function') return String(headers.get(name) || '');
    return '';
  }

  function describeBadRootResponse(status, contentType) {
    if (status === 404) return '这个端口上有服务在响应，但没有交出 LuWu 的根页面（Web UI）';
    if (status === 503) return '服务在启动或被网关挡住，暂时没有交出 LuWu 的根页面（Web UI）';
    if (status === 200) {
      return `根页面返回的不是 HTML，而是 ${contentType || '(空 Content-Type)'}`;
    }
    return '目标根页面没有返回可用的 Web UI';
  }

  function scheduleRetry(win) {
    if (!isUsable(win) || retryTimer) return;
    retryTimer = setTimeout(() => {
      retryTimer = null;
      retryNow(win);
    }, retryDelay);
    retryDelay = Math.min(retryDelay * 2, RETRY_MAX_MS);
  }

  // retryNow 是自动化重试与菜单「重试连接」共用的唯一重连路径：
  // 先探测，只有「200 HTML 的根页面」才重新加载，否则继续退避等待。
  async function retryNow(win) {
    const target_win = win || state.window;
    if (!isUsable(target_win)) return false;
    state.retries += 1;
    const result = await probe();
    // 探测期间窗口可能已经被关掉：回来先重新核对，别往已销毁的窗口加载。
    if (!isUsable(target_win)) return false;
    if (!result.online) {
      showOffline(target_win, result);
      return false;
    }
    clearRetry();
    loadTarget(target_win);
    return true;
  }

  // loadTarget 把窗口导航到目标根页面。loadURL 返回的 Promise 会因服务不可达、
  // 被策略拒绝或加载被打断而 reject：必须接住，否则是一个未处理的拒绝，
  // 而且那条失败路径永远不会走离线提示。
  function loadTarget(win) {
    if (!isUsable(win)) return;
    let pending;
    try {
      pending = win.loadURL(target.url);
    } catch (error) {
      handleLoadRejected(win, error);
      return;
    }
    if (pending && typeof pending.catch === 'function') {
      pending.catch((error) => handleLoadRejected(win, error));
    }
  }

  function handleLoadRejected(win, error) {
    const code = error && (error.code != null ? error.code : error.errno);
    // -3 / ERR_ABORTED：被策略拒绝、被离线页或新的加载打断，不是服务不可达。
    if (Number(code) === -3 || String(code) === 'ERR_ABORTED' || String(code) === '-3') return;
    if (!isUsable(win)) return;
    const codeText = code == null ? '' : String(code);
    const reason = String((error && error.message) || '加载被拒绝');
    log(`加载 ${target.url} 被拒绝（${codeText || '无错误码'} ${reason}）`);
    showOffline(win, { kind: 'unreachable', status: 0, code: codeText, reason });
  }

  // showOffline 展示本机离线页：写明目标地址、失败原因，必要时提示用
  // -tags webui 重新构建，并保持退避重试。已经离线并且定时器已经排好时不重排，
  // 免得连续失败把退避窗口一直往后推。
  function showOffline(win, info) {
    if (!isUsable(win)) return;
    state.offline = true;
    if (!policy.isOfflinePage(currentURL(win.webContents))) {
      const pending = win.loadFile(OFFLINE_PAGE, {
        query: {
          url: target.url,
          code: String(info.code == null ? info.status || '' : info.code),
          reason: String(info.reason == null ? '' : info.reason),
          hint: info.kind === 'no-webui' ? WEBUI_HINT : '',
        },
      });
      // 离线页是本机文件，加载失败只会是窗口被关掉一类的原因：接住它，
      // 不让它变成一个未处理的拒绝。
      if (pending && typeof pending.catch === 'function') pending.catch(() => {});
    }
    scheduleRetry(win);
  }

  // markOnline 是退出离线态的唯一出口：目标根页面真的以 200 加载完成才调用。
  function markOnline(win) {
    if (!isUsable(win)) return;
    if (!state.offline && retryTimer === null) return;
    state.offline = false;
    retryDelay = RETRY_MIN_MS;
    clearRetry();
    log(`已连接 ${target.url}`);
  }

  function wireNavigation(win, contents) {
    // 最近一次主文档导航是否是目标同源的 200：did-finish-load 只在这种导航之后
    // 才算「服务在线」，否则一个 404 页面加载完成也会被当成在线。
    let navigatedOk = false;

    contents.on('did-navigate', (_event, url, httpResponseCode) => {
      navigatedOk = policy.isOnlineNavigation(url, httpResponseCode);
      if (navigatedOk) markOnline(win);
    });

    contents.on('did-finish-load', () => {
      const current = currentURL(contents);
      // 本机离线页加载完成绝不算「服务回来了」：否则退避定时器会被清掉，
      // 服务就永远等不回来。这里显式排除，并且要求之前那次导航是目标 200。
      if (policy.isOfflinePage(current)) return;
      if (!navigatedOk) return;
      markOnline(win);
    });

    contents.on('did-fail-load', (_event, errorCode, errorDescription, validatedURL, isMainFrame) => {
      if (isMainFrame === false) return;
      // -3 是 ERR_ABORTED：跳转被策略拒绝或被新加载打断，不是服务不可达。
      if (Number(errorCode) === -3) return;
      // 离线页自己加载失败不递归进入离线态。
      if (policy.isOfflinePage(validatedURL) || policy.isOfflinePage(currentURL(contents))) return;
      log(`无法连接 ${target.url}（${errorCode} ${errorDescription}）`);
      showOffline(win, {
        kind: 'unreachable',
        status: 0,
        code: errorCode,
        reason: String(errorDescription == null ? '' : errorDescription),
      });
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
        // Cookie 与存储按目标隔离：同一回环地址的另一个端口共用不到这个会话。
        partition,
      },
    });
    state.window = win;
    const contents = win.webContents;
    hardenSession(sessionFor(contents));
    wireNavigation(win, contents);
    win.once('ready-to-show', () => win.show());
    win.on('closed', () => {
      state.window = null;
      stop();
    });
    return win;
  }

  // attemptLoad 是首屏与重试共用的同一条路径：先探测，只有 200 的 HTML 根页面
  // 才真的加载；否则展示离线页并进入退避重试。
  async function attemptLoad(win) {
    if (!isUsable(win)) return false;
    const result = await probe();
    if (!isUsable(win)) return false;
    if (!result.online) {
      showOffline(win, result);
      return false;
    }
    clearRetry();
    loadTarget(win);
    return true;
  }

  function installMenu() {
    const template = buildMenuTemplate({
      isMac: platform === 'darwin',
      onRetry: () => retryNow(),
      devTools,
    });
    Menu.setApplicationMenu(Menu.buildFromTemplate(template));
  }

  const ready = app.whenReady().then(async () => {
    installMenu();
    const win = createWindow();
    await attemptLoad(win);
    return state;
  });

  // 关闭窗口就退出桌面壳。服务由用户自己启动，所以退出桌面端不会停止它，
  // 桌面端也从不持有任何能够停止它的句柄。
  app.on('window-all-closed', () => {
    stop();
    app.quit();
  });

  app.on('before-quit', () => stop());

  return {
    status: 'started',
    target,
    partition,
    policy,
    state,
    ready,
    retry: (win) => retryNow(win),
    dispose: stop,
  };
}

module.exports = {
  OFFLINE_PAGE,
  RETRY_MIN_MS,
  RETRY_MAX_MS,
  PROBE_TIMEOUT_MS,
  DEVTOOLS_ENV,
  WEBUI_HINT,
  partitionFor,
  readNavigation,
  bootstrap,
};
