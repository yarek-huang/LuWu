'use strict';

// 桌面端只承载一个同源目标：用户自己启动的 Go 控制服务根页面。
// 目标必须严格是回环地址，端口可以被明确指定，主机名不接受任何非回环值。
// 这里只做纯计算，不读取进程状态，方便测试逐条核对拒绝路径。

const DEFAULT_HOST = '127.0.0.1';
const DEFAULT_PORT = 7777;
// 回环主机白名单：数字 IPv4、IPv6 回环与 localhost。其他任何主机名都拒绝，
// 包括看起来像内网的 192.168.* / 10.* 和机器自己的主机名（§6.4）。
const LOOPBACK_HOSTS = new Set(['127.0.0.1', '::1', 'localhost']);

// loopbackHost 校验主机名并归一化。
function loopbackHost(value) {
  const host = String(value == null ? '' : value).trim().toLowerCase();
  if (host === '') {
    throw new Error('主机为空；桌面端默认连接 127.0.0.1，不接受所有接口');
  }
  // 去掉 IPv6 方括号，便于与白名单比较。
  const bare = host.startsWith('[') && host.endsWith(']') ? host.slice(1, -1) : host;
  if (!LOOPBACK_HOSTS.has(bare)) {
    throw new Error(`主机 ${JSON.stringify(String(value))} 不是回环地址；桌面端只能连接本机服务`);
  }
  return bare;
}

// loopbackPort 校验端口：必须是 1–65535 的整数。
function loopbackPort(value) {
  const text = String(value == null ? '' : value).trim();
  if (!/^[0-9]{1,5}$/.test(text)) {
    throw new Error(`端口 ${JSON.stringify(String(value))} 不是 1–65535 的整数`);
  }
  const port = Number(text);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`端口 ${text} 超出 1–65535`);
  }
  return port;
}

// readFlag 从参数表里取出一个 `--name value` 或 `--name=value`。
// 认不出的参数一律忽略：Electron 自己会往参数表里塞东西。
function readFlag(argv, name) {
  const list = Array.isArray(argv) ? argv : [];
  const prefix = `--${name}=`;
  for (let i = 0; i < list.length; i += 1) {
    const arg = String(list[i]);
    if (arg === `--${name}`) {
      const next = list[i + 1];
      if (next === undefined || String(next).startsWith('--')) {
        throw new Error(`--${name} 需要一个值`);
      }
      return String(next);
    }
    if (arg.startsWith(prefix)) {
      return arg.slice(prefix.length);
    }
  }
  return undefined;
}

// resolveTarget 由参数与环境得到唯一允许的同源目标。
// 优先级：命令行 > 环境变量 > 默认（回环 7777）。
function resolveTarget({ argv = [], env = {} } = {}) {
  const hostValue = readFlag(argv, 'host') ?? env.LUWU_DESKTOP_HOST ?? DEFAULT_HOST;
  const portValue = readFlag(argv, 'port') ?? env.LUWU_DESKTOP_PORT ?? DEFAULT_PORT;
  const host = loopbackHost(hostValue);
  const port = loopbackPort(portValue);
  // URL 里的 IPv6 字面量必须带方括号。
  const authority = `${host.includes(':') ? `[${host}]` : host}:${port}`;
  const origin = `http://${authority}`;
  const url = `${origin}/`;
  // WebSocket 的票据握手走同一台主机的同一端口；scheme 不同，所以单独给出。
  const websocketOrigin = `ws://${authority}`;
  return Object.freeze({ host, port, authority, origin, url, websocketOrigin });
}

module.exports = {
  DEFAULT_HOST,
  DEFAULT_PORT,
  LOOPBACK_HOSTS,
  loopbackHost,
  loopbackPort,
  readFlag,
  resolveTarget,
};
