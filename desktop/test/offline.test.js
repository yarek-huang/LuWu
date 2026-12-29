'use strict';

// 桌面离线诊断页（#66）：一键复制构建 / 启动命令、R 快捷重试与既有自愈提示。
// 页面自身没有任何依赖，测试既做静态检查（CSP、零外链、零 Emoji、命令文本），
// 也把内联脚本放进最小 DOM 替身里跑一遍真实点击与按键。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const OFFLINE_PAGE = path.join(__dirname, '..', 'src', 'offline.html');
const html = fs.readFileSync(OFFLINE_PAGE, 'utf8');

const BUILD_COMMAND = 'cd web && npm ci && npm run build && cd ..\ngo build -tags webui -o bin/luwu ./cmd/luwu';
const START_COMMAND = 'luwu serve --data-dir DIR --listen 127.0.0.1:7777';

function extractScript() {
  const match = html.match(/<script>([\s\S]*?)<\/script>/);
  assert.ok(match, 'offline.html 需要内联脚本');
  return match[1];
}

function createElement(options = {}) {
  const listeners = new Map();
  const attributes = new Map(Object.entries(options.attrs || {}));
  const classNames = new Set(String(options.className || '').split(/\s+/).filter(Boolean));
  const children = options.children || [];
  const el = {
    tagName: String(options.tag || 'DIV').toUpperCase(),
    textContent: options.text || '',
    hidden: Boolean(options.hidden),
    children,
    classList: {
      add(name) {
        classNames.add(name);
      },
      remove(name) {
        classNames.delete(name);
      },
      contains(name) {
        return classNames.has(name);
      },
    },
    setAttribute(name, value) {
      attributes.set(name, String(value));
    },
    getAttribute(name) {
      return attributes.has(name) ? attributes.get(name) : null;
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, event = {}) {
      for (const fn of listeners.get(type) || []) fn(event);
    },
    querySelector(selector) {
      if (selector === '.copy-btn__label') {
        return children.find((child) => child.classList.contains('copy-btn__label')) || null;
      }
      return null;
    },
    closest() {
      return null;
    },
  };
  return el;
}

function createOfflineHarness(options = {}) {
  const elements = {
    target: createElement({ tag: 'DIV', attrs: { id: 'target' } }),
    retry: createElement({ tag: 'A', attrs: { id: 'retry', href: 'http://127.0.0.1:7777/' } }),
    build: createElement({ tag: 'SECTION', attrs: { id: 'build' }, hidden: true }),
    start: createElement({ tag: 'DIV', attrs: { id: 'start' } }),
    title: createElement({ tag: 'H1', attrs: { id: 'title' } }),
    detail: createElement({ tag: 'P', attrs: { id: 'detail' } }),
  };
  const buildLabel = createElement({
    tag: 'SPAN',
    className: 'copy-btn__label',
    text: '复制构建命令',
  });
  const startLabel = createElement({
    tag: 'SPAN',
    className: 'copy-btn__label',
    text: '复制启动命令',
  });
  const buildButton = createElement({
    tag: 'BUTTON',
    className: 'copy-btn',
    attrs: { 'data-copy-text': BUILD_COMMAND },
    children: [buildLabel],
  });
  const startButton = createElement({
    tag: 'BUTTON',
    className: 'copy-btn',
    attrs: { 'data-copy-text': START_COMMAND },
    children: [startLabel],
  });
  const copyButtons = [buildButton, startButton];

  const docListeners = new Map();
  const document = {
    activeElement: null,
    getElementById(id) {
      return elements[id] || null;
    },
    querySelectorAll(selector) {
      return selector === '.copy-btn' ? copyButtons : [];
    },
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    dispatch(type, event) {
      for (const fn of docListeners.get(type) || []) fn(event);
    },
  };

  const timeouts = new Map();
  let nextTimer = 1;
  const location = { search: options.search || '', href: '' };
  const selection = { text: options.selectedText || '' };
  const window = {
    location,
    getSelection() {
      return { toString: () => selection.text };
    },
    setTimeout(fn, ms) {
      const id = nextTimer++;
      timeouts.set(id, { fn, ms });
      return id;
    },
    clearTimeout(id) {
      timeouts.delete(id);
    },
  };

  const sandbox = {
    window,
    document,
    navigator: options.clipboard === undefined ? {} : { clipboard: options.clipboard },
    URLSearchParams,
    console,
  };
  vm.runInNewContext(extractScript(), sandbox, { filename: 'offline.html' });

  return { elements, document, window, location, timeouts, selection, buildButton, startButton, buildLabel, startLabel };
}

function keyEvent(key, extra = {}) {
  return {
    key,
    defaultPrevented: false,
    preventDefault() {
      this.defaultPrevented = true;
    },
    ...extra,
  };
}

test('离线页新的复制与快捷键能力不破坏零外链 CSP、零 Emoji 与既有构建提示', () => {
  const csp = "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'";
  assert.ok(html.includes(`content="${csp}"`), 'CSP 必须保持原样收紧');
  assert.equal(/<script[^>]+src=/.test(html), false, '不带外部脚本');
  assert.equal(/<link[^>]+href="http/.test(html), false, '不带外部样式或字体');
  assert.equal(/<img[^>]+src="http/.test(html), false, '不带外部图片');
  // 唯一的外链仍是重试链接本身（由主进程写查询串后替换）。
  assert.deepEqual(html.match(/href="http[^"]*"/g) || [], ['href="http://127.0.0.1:7777/"']);
  // 零 Emoji：新增文案只用文字、⌘ 与内联线性 SVG。
  assert.equal(/[\u{1F000}-\u{1FAFF}\u{2600}-\u{27BF}\u{FE0F}]/u.test(html), false, '不得使用 Emoji');

  // 内联 SVG + 文字按钮：构建命令与启动命令各一个。
  const copyButtons = html.match(/class="copy-btn"/g) || [];
  assert.equal(copyButtons.length, 2, '两个命令各有一个复制按钮');
  assert.ok(html.includes('复制构建命令'));
  assert.ok(html.includes('复制启动命令'));
  assert.ok(html.includes('data-copy-text="cd web &amp;&amp; npm ci &amp;&amp; npm run build &amp;&amp; cd ..&#10;go build -tags webui -o bin/luwu ./cmd/luwu"'));
  assert.ok(html.includes('data-copy-text="luwu serve --data-dir DIR --listen 127.0.0.1:7777"'));
  // 每个复制按钮旁都是内联 SVG，不是图片或 Emoji。
  const buttonBlocks = html.match(/<button[\s\S]*?<\/button>/g) || [];
  for (const block of buttonBlocks) {
    assert.ok(block.includes('<svg'), '复制按钮需要内联 SVG 图标');
  }
  // 按钮紧邻 #build 的构建命令块与 #start 的启动示例。
  assert.match(html, /class="cmd-block"[\s\S]*?go build -tags webui[\s\S]*?复制构建命令/);
  assert.match(html, /id="start"[\s\S]*?luwu serve --data-dir DIR --listen 127\.0\.0\.1:7777[\s\S]*?复制启动命令/);

  // 快捷键说明写进 .hint 文案。
  assert.match(html, /class="hint"[\s\S]*?按 R 立即重试[\s\S]*?⌘R \/ Ctrl\+R/);
  // 脚本用 navigator.clipboard.writeText（try/catch 保护），1.5 秒恢复。
  assert.ok(html.includes('navigator.clipboard.writeText'));
  assert.match(html, /catch \(err\)/);
  assert.ok(html.includes('1500'));
  assert.ok(html.includes('"已复制"'));
});

test('点击复制构建 / 启动命令：写入准确文本，1.5 秒内显示已复制后恢复', () => {
  const copied = [];
  const clipboard = {
    writeText(text) {
      copied.push(text);
      return { then(resolve) { resolve(); } };
    },
  };
  const harness = createOfflineHarness({ clipboard });

  harness.buildButton.dispatch('click');
  assert.deepEqual(copied, [BUILD_COMMAND]);
  assert.equal(harness.buildLabel.textContent, '已复制');
  assert.equal(harness.buildButton.classList.contains('copy-btn--copied'), true);
  assert.equal(harness.startLabel.textContent, '复制启动命令', '另一个按钮不受影响');

  // 1.5 秒定时器把按钮文字恢复原样。
  const timers = Array.from(harness.timeouts.values());
  assert.equal(timers.length, 1);
  assert.equal(timers[0].ms, 1500);
  timers[0].fn();
  assert.equal(harness.buildLabel.textContent, '复制构建命令');
  assert.equal(harness.buildButton.classList.contains('copy-btn--copied'), false);

  harness.startButton.dispatch('click');
  assert.deepEqual(copied, [BUILD_COMMAND, START_COMMAND]);
  assert.equal(harness.startLabel.textContent, '已复制');
});

test('剪贴板抛错、拒绝或不可用时静默保持原按钮文字', () => {
  const throwing = createOfflineHarness({
    clipboard: {
      writeText() {
        throw new Error('clipboard disabled');
      },
    },
  });
  throwing.buildButton.dispatch('click');
  assert.equal(throwing.buildLabel.textContent, '复制构建命令');
  assert.equal(throwing.timeouts.size, 0);

  const rejecting = createOfflineHarness({
    clipboard: {
      writeText() {
        return { then(_resolve, reject) { reject(new Error('denied')); } };
      },
    },
  });
  rejecting.buildButton.dispatch('click');
  assert.equal(rejecting.buildLabel.textContent, '复制构建命令');

  const missing = createOfflineHarness();
  missing.buildButton.dispatch('click');
  assert.equal(missing.buildLabel.textContent, '复制构建命令');
});

test('无修饰单键 r / R 立即重试：按钮聚焦、选中文本与带修饰组合键都不抢键', () => {
  const harness = createOfflineHarness();
  const first = keyEvent('r');
  harness.document.dispatch('keydown', first);
  assert.equal(first.defaultPrevented, true);
  assert.equal(harness.location.href, 'http://127.0.0.1:7777/');

  // 大写 R 同样生效；重试地址跟随查询串里的目标服务。
  harness.location.href = '';
  harness.document.dispatch('keydown', keyEvent('R'));
  assert.equal(harness.location.href, 'http://127.0.0.1:7777/');

  // ⌘R / Ctrl+R / Alt+R 留给菜单或系统，不在这里拦截。
  for (const extra of [{ metaKey: true }, { ctrlKey: true }, { altKey: true }]) {
    harness.location.href = '';
    const event = keyEvent('r', extra);
    harness.document.dispatch('keydown', event);
    assert.equal(event.defaultPrevented, false);
    assert.equal(harness.location.href, '');
  }

  // 焦点在按钮上：不抢键（避免与按钮自身操作冲突）。
  harness.document.activeElement = harness.buildButton;
  harness.location.href = '';
  const onButton = keyEvent('r');
  harness.document.dispatch('keydown', onButton);
  assert.equal(onButton.defaultPrevented, false);
  assert.equal(harness.location.href, '');
  harness.document.activeElement = null;

  // 选中了文本：不跳转，方便复制诊断信息。
  harness.selection.text = '上次失败：HTTP 503';
  harness.location.href = '';
  const withSelection = keyEvent('r');
  harness.document.dispatch('keydown', withSelection);
  assert.equal(withSelection.defaultPrevented, false);
  assert.equal(harness.location.href, '');

  // 其他按键不受影响。
  harness.selection.text = '';
  harness.location.href = '';
  const other = keyEvent('j');
  harness.document.dispatch('keydown', other);
  assert.equal(other.defaultPrevented, false);
  assert.equal(harness.location.href, '');
});

test('查询串参数仍驱动目标地址、构建提示与失败详情，快捷重试跳到新地址', () => {
  const harness = createOfflineHarness({
    search: '?url=http%3A%2F%2F127.0.0.1%3A7788&code=404&reason=Not+Found&hint=webui',
  });
  assert.equal(harness.elements.target.textContent, 'http://127.0.0.1:7788');
  assert.equal(harness.elements.retry.getAttribute('href'), 'http://127.0.0.1:7788');
  assert.equal(harness.elements.build.hidden, false, 'hint=webui 展开构建说明');
  assert.equal(harness.elements.start.hidden, true);
  assert.equal(harness.elements.title.textContent, '服务没有提供 Web UI');
  assert.match(harness.elements.detail.textContent, /HTTP 404 · Not Found/);

  harness.document.dispatch('keydown', keyEvent('r'));
  assert.equal(harness.location.href, 'http://127.0.0.1:7788');
});
