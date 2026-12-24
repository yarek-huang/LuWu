'use strict';

// 不运行 Electron 的 Node mock。它把入口真正会调的 API 换成可检查的替身，
// 并允许测试主动触发 will-navigate、will-download、权限请求等回调。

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

// createSession 记录权限与网络白名单的处理器，并给出驱动它们的小helper。
function createSession() {
  const ses = new EventEmitter();
  ses.permissionRequestHandler = null;
  ses.permissionCheckHandler = null;
  ses.devicePermissionHandler = null;
  ses.displayMediaHandler = null;
  ses.requestFilter = null;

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

function createWebContents(win) {
  const contents = new EventEmitter();
  contents.window = win;
  contents.url = '';
  contents.openWindowHandlers = [];
  contents.session = createSession();
  contents.setWindowOpenHandler = (fn) => {
    contents.openWindowHandlers.push(fn);
  };
  contents.getURL = () => contents.url;
  contents.isDestroyed = () => win.destroyed;
  // requestOpenWindow 模拟 window.open / target=_blank，返回处理结果。
  contents.requestOpenWindow = (url) => {
    let decision = { action: 'deny' };
    for (const handler of contents.openWindowHandlers) {
      decision = handler({ url, frameName: '', features: '' }) || decision;
    }
    return decision;
  };
  return contents;
}

// createElectronMock 生成一整套 electron 替身。
// options: singleInstance(false 表示已经有另一个实例在跑)、fetchStatus/ fetchThrows。
function createElectronMock(options = {}) {
  const calls = {
    quit: 0,
    exit: [],
    openExternal: [],
    menus: [],
    fetches: [],
    ipc: [],
    spawn: [],
  };
  const appEvents = new EventEmitter();
  const windows = [];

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

  class BrowserWindow extends EventEmitter {
    constructor(webPreferences = {}) {
      super();
      this.options = webPreferences;
      this.destroyed = false;
      this.shown = false;
      this.focused = false;
      this.minimized = false;
      this.loads = [];
      this.webContents = createWebContents(this);
      windows.push(this);
      // 真实 Electron 在 webContents 创建时发出这个事件。
      appEvents.emit('web-contents-created', createEvent(), this.webContents);
    }

    loadURL(url) {
      this.loads.push({ kind: 'url', url });
      this.webContents.url = url;
      return Promise.resolve();
    }

    loadFile(file, opts = {}) {
      this.loads.push({ kind: 'file', file, query: opts.query });
      this.webContents.url = pathToFileURL(file).href;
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
      this.webContents.emit('closed');
      this.emit('closed');
      appEvents.emit('window-all-closed');
    }

    static getAllWindows() {
      return windows;
    }
  }

  const session = { defaultSession: createSession() };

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
      calls.fetches.push({ url, init });
      if (options.fetchThrows) return Promise.reject(new Error('ECONNREFUSED'));
      return Promise.resolve({ status: options.fetchStatus ?? 200 });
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

  return { electron, calls, windows, app, createEvent };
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
  createElectronMock,
  installElectronMock,
  setElectronMock,
  loadEntry,
  modulesRequested,
};
