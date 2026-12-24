'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { resolveTarget, DEFAULT_PORT, DEFAULT_HOST } = require('../src/target');

test('默认目标是回环 7777 的根页面', () => {
  const target = resolveTarget();
  assert.equal(target.host, DEFAULT_HOST);
  assert.equal(target.port, DEFAULT_PORT);
  assert.equal(target.origin, 'http://127.0.0.1:7777');
  assert.equal(target.url, 'http://127.0.0.1:7777/');
  assert.equal(target.authority, '127.0.0.1:7777');
  assert.equal(target.websocketOrigin, 'ws://127.0.0.1:7777');
});

test('端口可以明确指定：命令行优先于环境变量', () => {
  assert.equal(resolveTarget({ argv: ['--port', '7788'] }).url, 'http://127.0.0.1:7788/');
  assert.equal(resolveTarget({ argv: ['--port=7789'] }).url, 'http://127.0.0.1:7789/');
  assert.equal(resolveTarget({ env: { LUWU_DESKTOP_PORT: '7790' } }).url, 'http://127.0.0.1:7790/');
  const both = resolveTarget({ argv: ['--port', '7788'], env: { LUWU_DESKTOP_PORT: '7790' } });
  assert.equal(both.url, 'http://127.0.0.1:7788/');
  assert.equal(both.websocketOrigin, 'ws://127.0.0.1:7788');
});

test('主机只接受回环名：localhost 与 IPv6 回环可用', () => {
  assert.equal(resolveTarget({ argv: ['--host', 'localhost'] }).origin, 'http://localhost:7777');
  const ipv6 = resolveTarget({ argv: ['--host', '::1'] });
  assert.equal(ipv6.origin, 'http://[::1]:7777');
  assert.equal(ipv6.authority, '[::1]:7777');
  assert.equal(ipv6.websocketOrigin, 'ws://[::1]:7777');
  // 前后空白被归一化，不是白名单之外的新主机。
  assert.equal(resolveTarget({ env: { LUWU_DESKTOP_HOST: ' 127.0.0.1 ' } }).host, '127.0.0.1');
});

test('非回环主机一律拒绝', () => {
  for (const host of ['0.0.0.0', '192.168.1.10', '10.0.0.5', 'example.com', 'luwu.local', '', '127.0.0.1.evil.com']) {
    assert.throws(() => resolveTarget({ argv: ['--host', host] }), /回环|主机为空/, `应拒绝 ${JSON.stringify(host)}`);
  }
  assert.throws(() => resolveTarget({ env: { LUWU_DESKTOP_HOST: '0.0.0.0' } }), /不是回环地址/);
});

test('端口不是 1–65535 的整数就拒绝', () => {
  for (const port of ['0', '65536', 'abc', '7777.5', '-1', '']) {
    assert.throws(() => resolveTarget({ argv: ['--port', port] }), /端口/);
  }
  assert.throws(() => resolveTarget({ env: { LUWU_DESKTOP_PORT: '99999' } }), /端口/);
});

test('--port 缺少值时报错，而不是悄悄退回默认端口', () => {
  assert.throws(() => resolveTarget({ argv: ['--port'] }), /需要一个值/);
  assert.throws(() => resolveTarget({ argv: ['--port', '--host', '127.0.0.1'] }), /需要一个值/);
});

test('不相干的参数被忽略（Electron 自己会往参数表里塞东西）', () => {
  const target = resolveTarget({ argv: ['/app/desktop', '--inspect=9229', '--no-sandbox', '--lang=zh-CN'] });
  assert.equal(target.url, 'http://127.0.0.1:7777/');
});

test('目标对象是冻结的，运行期改不掉', () => {
  const target = resolveTarget();
  assert.throws(() => {
    'use strict';
    target.origin = 'http://example.com';
  }, TypeError);
  assert.equal(target.origin, 'http://127.0.0.1:7777');
});
