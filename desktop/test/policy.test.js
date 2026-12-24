'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const { createPolicy, isWebuiRootResponse, missesWebui } = require('../src/policy');
const { resolveTarget } = require('../src/target');

const TARGET = resolveTarget();
const OFFLINE_PAGE = path.join(__dirname, '..', 'src', 'offline.html');
const OFFLINE_HREF = pathToFileURL(OFFLINE_PAGE).href;

function policyFor(target = TARGET, options = {}) {
  return createPolicy(target, { offlinePageFile: OFFLINE_PAGE, ...options });
}

test('跳转白名单只有目标同源页面', () => {
  const policy = policyFor();
  assert.equal(policy.isAllowedNavigation('http://127.0.0.1:7777/'), true);
  assert.equal(policy.isAllowedNavigation('http://127.0.0.1:7777/tasks/18?x=1#y'), true);
  // 换端口就是换源：明确指定的端口之外一律不放行。
  assert.equal(policy.isAllowedNavigation('http://127.0.0.1:7778/'), false);
  assert.equal(policy.isAllowedNavigation('http://localhost:7777/'), false);
  assert.equal(policy.isAllowedNavigation('https://127.0.0.1:7777/'), false);
  assert.equal(policy.isAllowedNavigation('http://example.com/'), false);
  // 危险跳转：file/javascript/data/vbscript 都不成为新的主文档。
  assert.equal(policy.isAllowedNavigation('file:///etc/passwd'), false);
  assert.equal(policy.isAllowedNavigation('javascript:alert(1)'), false);
  assert.equal(policy.isAllowedNavigation('data:text/html,<h1>x</h1>'), false);
  assert.equal(policy.isAllowedNavigation('about:blank'), false);
  assert.equal(policy.isAllowedNavigation('chrome://settings'), false);
  assert.equal(policy.isAllowedNavigation(''), false);
  assert.equal(policy.isAllowedNavigation('http://'), false);
  assert.equal(policy.isAllowedNavigation(undefined), false);
});

test('资源白名单只放行同一回环源与它自己的 WebSocket', () => {
  const policy = policyFor();
  assert.equal(policy.isAllowedRequest('http://127.0.0.1:7777/assets/index.js'), true);
  assert.equal(policy.isAllowedRequest('http://127.0.0.1:7777/api/v1/tasks/1'), true);
  assert.equal(policy.isAllowedRequest('ws://127.0.0.1:7777/api/v1/events/ws'), true);
  assert.equal(policy.isAllowedRequest('wss://127.0.0.1:7777/api/v1/events/ws'), true);
  // 同机另一个端口不是白名单的一部分。
  assert.equal(policy.isAllowedRequest('http://127.0.0.1:7778/api/v1/health'), false);
  assert.equal(policy.isAllowedRequest('ws://127.0.0.1:7780/api/v1/events/ws'), false);
  // 任何远端都不行：桌面端不加载 CDN 字体、脚本或图片。
  assert.equal(policy.isAllowedRequest('https://cdn.example.com/xterm.css'), false);
  assert.equal(policy.isAllowedRequest('https://fonts.googleapis.com/css'), false);
  assert.equal(policy.isAllowedRequest('http://example.com/'), false);
  assert.equal(policy.isAllowedRequest('https://127.0.0.1:7777/api'), false);
  // 其他 scheme 一律拒绝。
  assert.equal(policy.isAllowedRequest('ftp://127.0.0.1:7777/'), false);
  assert.equal(policy.isAllowedRequest('smb://127.0.0.1/share'), false);
  assert.equal(policy.isAllowedRequest('not a url'), false);
});

test('本机离线提示页是唯一被放行的 file: 路径', () => {
  const policy = policyFor();
  assert.equal(policy.isAllowedRequest(OFFLINE_HREF), true);
  assert.equal(policy.isAllowedRequest(`${OFFLINE_HREF}?url=http%3A%2F%2F127.0.0.1%3A7777%2F&code=-102`), true);
  assert.equal(policy.isAllowedRequest('file:///etc/passwd'), false);
  assert.equal(policy.isAllowedRequest(pathToFileURL(path.join(__dirname, '..', 'package.json')).href), false);
  // 没有配置离线页时，任何 file: 都不放行。
  assert.equal(createPolicy(TARGET).isAllowedRequest(OFFLINE_HREF), false);
});

test('不产生网络请求的内部 scheme 放行，开发者工具只在显式开启时放行', () => {
  const policy = policyFor();
  assert.equal(policy.isAllowedRequest('data:image/png;base64,AAAA'), true);
  assert.equal(policy.isAllowedRequest('blob:http://127.0.0.1:7777/abc'), true);
  assert.equal(policy.isAllowedRequest('about:blank'), true);
  assert.equal(policy.isAllowedRequest('devtools://devtools/bundled/inspector.html'), false);
  const dev = policyFor(TARGET, { devTools: true });
  assert.equal(dev.isAllowedRequest('devtools://devtools/bundled/inspector.html'), true);
  // 开启开发者工具也不放宽导航白名单。
  assert.equal(dev.isAllowedNavigation('http://example.com/'), false);
});

test('没有任何「交给系统浏览器」的出口：拒绝就是拒绝', () => {
  const policy = policyFor();
  // 策略层不再提供 openExternal 的判据，入口也一次都不调用 shell。
  assert.equal('isSafeExternal' in policy, false);
  for (const url of [
    'https://example.com/docs',
    'http://127.0.0.1:7778/',
    'file:///etc/passwd',
    'javascript:alert(1)',
    'mailto:a@b.c',
  ]) {
    assert.equal(policy.isAllowedNavigation(url), false, `${url} 不应离开窗口或转交系统`);
  }
});

test('只有目标同源的 200 才算在线：404/503 与 404 页面都不算', () => {
  const policy = policyFor();
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7777/', 200), true);
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7777/tasks', 200), true);
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7777/', 404), false);
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7777/', 503), false);
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7777/', -1), false, '非 HTTP 导航不算');
  assert.equal(policy.isOnlineNavigation('http://127.0.0.1:7778/', 200), false, '不是目标源');
  assert.equal(policy.isOnlineNavigation('file:///etc/passwd', 200), false);

  // 探测响应的判据同样严格：必须 200 且媒体类型是 text/html。
  assert.equal(isWebuiRootResponse(200, 'text/html; charset=utf-8'), true);
  assert.equal(isWebuiRootResponse(200, 'TEXT/HTML'), true);
  assert.equal(isWebuiRootResponse(200, 'application/json'), false);
  assert.equal(isWebuiRootResponse(200, 'text/plain; charset=utf-8'), false);
  assert.equal(isWebuiRootResponse(200, ''), false);
  assert.equal(isWebuiRootResponse(200, undefined), false);
  assert.equal(isWebuiRootResponse(404, 'text/html'), false);
  assert.equal(isWebuiRootResponse(503, 'text/html'), false);
  assert.equal(isWebuiRootResponse(204, 'text/html'), false);
  assert.equal(isWebuiRootResponse(302, 'text/html'), false);

  // 没带 webui 构建的服务通常回 404；被网关挡住时回 503。
  assert.equal(missesWebui(404), true);
  assert.equal(missesWebui(503), true);
  assert.equal(missesWebui(500), false);
  assert.equal(missesWebui(200), false);
  assert.equal(missesWebui(undefined), false);
});

test('本机离线页是唯一被认作 file: 的页面', () => {
  const policy = policyFor();
  assert.equal(policy.isOfflinePage(OFFLINE_HREF), true);
  assert.equal(policy.isOfflinePage(`${OFFLINE_HREF}?url=http%3A%2F%2F127.0.0.1%3A7777%2F`), true);
  assert.equal(policy.isOfflinePage('http://127.0.0.1:7777/'), false);
  assert.equal(policy.isOfflinePage('file:///etc/passwd'), false);
  assert.equal(policy.isOfflinePage(''), false);
  assert.equal(policy.isOfflinePage(undefined), false);
  assert.equal(createPolicy(TARGET).isOfflinePage(OFFLINE_HREF), false);
  assert.equal(policy.offlineHref, OFFLINE_HREF);
});

test('权限与下载没有白名单：任何一条都拒绝', () => {
  const policy = policyFor();
  for (const permission of [
    'media',
    'geolocation',
    'notifications',
    'clipboard-read',
    'clipboard-sanitized-write',
    'midi',
    'openExternal',
    'window-management',
    'fullscreen',
    'display-capture',
    '',
    undefined,
  ]) {
    assert.equal(policy.isAllowedPermission(permission), false, `应拒绝 ${String(permission)}`);
  }
  assert.equal(policy.isAllowedDownload(), false);
});

test('端口可配置时白名单跟着目标一起移动', () => {
  const custom = resolveTarget({ argv: ['--port', '8899'] });
  const policy = policyFor(custom);
  assert.equal(policy.isAllowedNavigation('http://127.0.0.1:8899/'), true);
  assert.equal(policy.isAllowedNavigation('http://127.0.0.1:7777/'), false);
  assert.equal(policy.isAllowedRequest('ws://127.0.0.1:8899/api/v1/events/ws'), true);
  assert.deepEqual([...policy.allowedOrigins], ['http://127.0.0.1:8899']);
});
