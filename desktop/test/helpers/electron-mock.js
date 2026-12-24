'use strict';

// 不运行 Electron 的 Node mock。它把入口真正会调的 API 换成可检查的替身，
// 并允许测试主动触发 will-navigate、will-download、权限请求等回调。
// 事件参数按 Electron 45 的形状发出去（导航事件的 details 对象 + 已弃用的位置参数），
// 这样入口读到的就是真实版本会给它的东西。

const { EventEmitter } = require('node:events');
const Module = require('node:module');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const SRC_DIR = path.join(__dirname, '..', '..', 'src');

function createEvent() {
  return {
    prevented: false,
    preventDefault() {
      this.prevented = true;
    },
  };
}

// createNavigationDetails 造出 Electron 45 起导航事件（will-navigate / will-redirect）
// 的第一个参数：它自己就是可以 preventDefault() 的事件对象，并带 url 与 isMainFrame。
function createNavigationDetails(url, isMainFrame = true) {
  const details = createEvent();
  details.url = url;
  details.isSameDocument = false;
  details.isMainFrame = isMainFrame;
  details.processId = 1;
  details.routingId = 2;
  // frame / initiator 在真实 Electron 里是 WebFrameMain，这里没有跨进程句柄。
  details.frame = null;
  details.initiator = null;
  return details;
}

// createSession 记录权限与网络白名单的处理器，并给出驱动它们的小 helper。
function createSession(partition = '') {
  const ses = new EventEmitter();
  ses.partition = partition;
  ses.permissionRequestHandler = null;
  ses.permissionCheckHandler = null;
  ses.devicePermissionHandler = null;
  ses.displayMediaHandler = null;
  ses.requestFilter = null;
  // Cookie 罐只是一个 Map：用来核对「同一回环地址的不同端口是否共用同一个会话」。
  ses.cookies = new Map();

  ses.setPermissionRequestHandler = (fn) => {
    ses.permissionRequestHandler = fn;
  };
  ses.setPermissionCheckHandler = (fn) => {
    ses.permissionCheckHandler = fn;
  };
  ses.setDevicePermissionHandler = (fn) => {
    ses.devicePermissionHandler = fn;
  };
  ses.setDisplayMediaRequestHandler = (fn) => {
    ses.displayMediaHandler = fn;
  };
  ses.webRequest = {
    onBeforeRequest: (fn) => {
      ses.requestFilter = fn;
    },
  };

  // askPermission 模拟 Chromium 询问页面权限。
  ses.askPermission = (permission) => {
    let granted = null;
    ses.permissionRequestHandler({}, permission, (value) => {
      granted = value;
    });
    return granted;
  };
  // allowRequest 模拟一次资源请求，返回策略是否放行。
  ses.allowRequest = (url, extra = {}) => {
    let outcome = null;
    ses.requestFilter({ url, ...extra }, (response) => {
      outcome = response;
    });
    return !(outcome && outcome.cancel);
  };
  // startDownload 模拟一次下载尝试，返回事件是否被阻止。
  ses.startDownload = (filename) => {
    const event = createEvent();
    const item = { getFilename: () => filename };
    ses.emit('will-download', event, item, {});
    return event.prevented;
  };
  return ses;
}

function createWebContents(win, ses) {
  const contents = new EventEmitter();
  contents.window = win;
  contents.url = '';
  contents.openWindowHandlers = [];
  contents.session = ses || createSession();
  contents.setWindowOpenHandler = (fn) => {
    contents.openWindowHandlers.push(fn);
  };
  contents.getURL = () => contents.url;
  contents.isDestroyed = () => win.destroyed;

  // requestOpenWindow 模拟 window.open / target=_blank，返回处理结果。
  contents.requestOpenWindow = (url) => {
    let decision = { action: 'deny' };
    for (const handler of contents.openWindowHandlers) {
      decision = handler({ url, frameName: '', features: '', disposition: 'default' }) || decision;
    }
    return decision;
  };

  // navigate / redirect 按 Electron 45 的参数形状发出导航事件：
  // (details, url, isSameDocument, isMainFrame, frameProcessId, frameRoutingId)。
  contents.navigate = (url, { isMainFrame = true } = {}) => {
    const details = createNavigationDetails(url, isMainFrame);
    contents.emit('will-navigate', details, url, false, isMainFrame, details.processId, details.routingId);
    return details;
  };
  contents.redirect = (url, { isMainFrame = true } = {}) => {
    const details = createNavigationDetails(url, isMainFrame);
    contents.emit('will-redirect', details, url, false, isMainFrame, details.processId, details.routingId);
    return details;
  };
  // navigateLegacy / redirectLegacy 发的是 Electron 44 及更早的 (event, url, ...) 形状，
  // 入口必须两种形状都兼容。
  contents.navigateLegacy = (url) => {
    const event = createEvent();
    contents.emit('will-navigate', event, url);
    return event;
  };
  // didNavigate 模拟主文档导航提交，带 HTTP 响应码（Electron 45 的签名没变）。
  contents.didNavigate = (url, httpResponseCode = 200) => {
    contents.url = url;
    contents.emit('did-navigate', createEvent(), url, httpResponseCode, httpResponseCode === 200 ? 'OK' : '');
  };
  contents.finishLoad = (url) => {
    if (url) contents.url = url;
    contents.emit('did-finish-load');
  };
  contents.failLoad = (errorCode, errorDescription, validatedURL, isMainFrame = true) => {
    contents.emit(
      'did-fail-load',
      createEvent(),
      errorCode,
      errorDescription,
      validatedURL,
      isMainFrame,
      1,
      2,
    );
  };
  return contents;
}

// createResponse 造一个最小的 fetch Response：入口只看 status 与 content-type。
function createResponse(status, contentType) {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: {
      get: (name) => (String(name).toLowerCase() === 'content-type' ? contentType : null),
    },
  };
}

// createElectronMock 生成一整套 electron 替身。
// options:
//   singleInstance   false 表示已经有另一个实例在跑
//   fetchStatus      net.fetch 回的响应码（默认 200）
//   fetchContentType net.fetch 回的 Content-Type（默认 text/html; charset=utf-8）
//   fetchThrows      net.fetch 直接拒绝（模拟连接被拒）
//   fetchHang        net.fetch 永不自己完成，直到 AbortSignal 被触发
//   fetchHandler     自定义 (url, init) => Response | Promise<Response>
//   loadRejects      loadURL 的 Promise 用这个错误拒绝
function createElectronMock(options = {}) {
  const calls = {
    quit: 0,
    exit: [],
    openExternal: [],
    menus: [],
    fetches: [],
    ipc: [],
    spawn: [],
    fromPartition: [],
  };
  const appEvents = new EventEmitter();
  const windows = [];
  const sessions = new Map();

  const app = {
    events: appEvents,
    requestSingleInstanceLock: () => options.singleInstance !== false,
    whenReady: () => Promise.resolve(),
    on: (name, fn) => {
      appEvents.on(name, fn);
      return app;
    },
    once: (name, fn) => {
      appEvents.once(name, fn);
      return app;
    },
    quit: () => {
      calls.quit += 1;
    },
    exit: (code) => {
      calls.exit.push(code);
    },
    getPath: () => '/tmp/luwu-desktop-test',
    setName: () => {},
    isReady: () => true,
  };

  // fromPartition 与真实 Electron 一样按名字缓存 session：同名拿到同一个对象，
  // 不同名字（比如同一回环地址的另一个端口）拿到完全不同的对象。
  const session = {
    fromPartition: (name) => {
      calls.fromPartition.push(name);
      if (!sessions.has(name)) sessions.set(name, createSession(name));
      return sessions.get(name);
    },
    defaultSession: createSession(''),
  };

  class BrowserWindow extends EventEmitter {
    constructor(webPreferences = {}) {
      super();
      this.options = webPreferences;
      this.destroyed = false;
      this.shown = false;
      this.focused = false;
      this.minimized = false;
      this.loads = [];
      const partition = webPreferences && webPreferences.webPreferences ? webPreferences.webPreferences.partition : '';
      // 真实 Electron 按 webPreferences.partition 给窗口挑 session。
      this.webContents = createWebContents(this, partition ? session.fromPartition(partition) : session.defaultSession);
      windows.push(this);
      // 真实 Electron 在 webContents 创建时发出这个事件。
      appEvents.emit('web-contents-created', createEvent(), this.webContents);
    }

    loadURL(url) {
      this.loads.push({ kind: 'url', url });
      this.webContents.url = url;
      if (options.loadRejects) {
        return Promise.reject(options.loadRejects instanceof Error ? options.loadRejects : Object.assign(new Error('load rejected'), options.loadRejects));
      }
      return Promise.resolve();
    }

    loadFile(file, opts = {}) {
      this.loads.push({ kind: 'file', file, query: opts.query });
      this.webContents.url = `${pathToFileURL(file).href}?${new URLSearchParams(opts.query || {}).toString()}`;
      return Promise.resolve();
    }

    show() {
      this.shown = true;
    }

    focus() {
      this.focused = true;
    }

    isMinimized() {
      return this.minimized;
    }

    restore() {
      this.minimized = false;
    }

    isDestroyed() {
      return this.destroyed;
    }

    close() {
      this.destroyed = true;
      // 真实 Electron 里已销毁的 webContents 不会再发事件，也不会再被加载。
      this.emit('closed');
      appEvents.emit('window-all-closed');
    }

    static getAllWindows() {
      return windows;
    }
  }

  const shell = {
    openExternal: (url) => {
      calls.openExternal.push(url);
      return Promise.resolve();
    },
  };

  const Menu = {
    buildFromTemplate: (template) => template,
    setApplicationMenu: (menu) => {
      calls.menus.push(menu);
    },
  };

  const net = {
    fetch: (url, init) => {
      const record = { url, init };
      calls.fetches.push(record);
      if (typeof options.fetchHandler === 'function') {
        return Promise.resolve().then(() => options.fetchHandler(url, init));
      }
      if (options.fetchHang) {
        // 一直挂着，直到入口的 AbortSignal 超时把自己掐掉。
        return new Promise((_resolve, reject) => {
          const signal = init && init.signal;
          if (!signal) return;
          signal.addEventListener('abort', () => {
            reject(Object.assign(new Error('The operation was aborted.'), { name: 'AbortError' }));
          });
        });
      }
      if (options.fetchThrows) {
        return Promise.reject(
          Object.assign(new TypeError('net::ERR_CONNECTION_REFUSED'), { code: 'ERR_CONNECTION_REFUSED' }),
        );
      }
      return Promise.resolve(
        createResponse(options.fetchStatus ?? 200, options.fetchContentType ?? 'text/html; charset=utf-8'),
      );
    },
  };

  // 任何对 ipcMain / contextBridge 的使用都算违规，用记录 + 抛错拦住。
  function forbidden(name) {
    return new Proxy(
      {},
      {
        get(_target, prop) {
          calls.ipc.push([name, String(prop)]);
          if (typeof prop === 'string' && prop !== 'then') {
            return () => {
              calls.ipc.push([name, String(prop), 'called']);
            };
          }
          return undefined;
        },
      },
    );
  }

  const electron = {
    app,
    BrowserWindow,
    Menu,
    session,
    shell,
    net,
    ipcMain: forbidden('ipcMain'),
    contextBridge: forbidden('contextBridge'),
    dialog: forbidden('dialog'),
  };

  return { electron, calls, windows, app, sessions, createEvent };
}

let currentMock = null;
let installed = false;
const requestedModules = [];

// electronModule 取出 createElectronMock 的返回值里真正的 electron 模块替身。
function electronModule(mock) {
  return mock && mock.electron ? mock.electron : mock;
}

// installElectronMock 让 require('electron') 返回 mock，并记录所有被要求的模块名。
function installElectronMock(initial) {
  currentMock = electronModule(initial);
  if (installed) return;
  const originalLoad = Module._load;
  Module._load = function patchedLoad(request, parent, isMain) {
    requestedModules.push(request);
    if (request === 'electron') return currentMock;
    return originalLoad.apply(this, arguments);
  };
  installed = true;
}

function setElectronMock(mock) {
  currentMock = electronModule(mock);
  const before = requestedModules.length;
  return () => requestedModules.slice(before);
}

// loadEntry 以真实入口 src/main.js 启动一次桌面壳（先清掉 src 的模块缓存）。
function loadEntry() {
  for (const key of Object.keys(require.cache)) {
    if (key.startsWith(SRC_DIR + path.sep)) delete require.cache[key];
  }
  return require(path.join(SRC_DIR, 'main.js'));
}

function modulesRequested() {
  return requestedModules.slice();
}

module.exports = {
  SRC_DIR,
  createEvent,
  createNavigationDetails,
  createElectronMock,
  installElectronMock,
  setElectronMock,
  loadEntry,
  modulesRequested,
};
