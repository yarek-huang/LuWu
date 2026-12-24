#!/usr/bin/env node
// 开发启动：核对目标是不是回环地址，然后把参数转交给本地 electron。
// 桌面端不会启动 Go 服务——请先在自己的终端里启动 `luwu serve`（-tags webui 构建）。
//
//   npm run dev                     # 默认 http://127.0.0.1:7777/
//   npm run dev -- --port 7778      # 明确指定回环端口
//   LUWU_DESKTOP_PORT=7779 npm run dev

import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { resolveTarget } from '../src/target.js';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const args = process.argv.slice(2);

let target;
try {
  target = resolveTarget({ argv: args, env: process.env });
} catch (error) {
  console.error(`LuWu 桌面端无法启动：${error.message}`);
  process.exit(2);
}

console.log(`LuWu 桌面端连接目标：${target.url}`);
console.log('桌面端不启动、不停止 Go 控制服务；请确认它已经在另一个终端里运行。');

const require = createRequire(import.meta.url);
let electronPath;
try {
  electronPath = require('electron');
} catch (error) {
  console.error(`找不到 Electron：请先在 desktop/ 里执行 npm ci（${error.message}）`);
  process.exit(1);
}

const child = spawn(electronPath, [root, ...args], { stdio: 'inherit', env: process.env });
child.on('exit', (code, signal) => {
  if (signal) {
    console.error(`Electron 收到信号 ${signal} 退出`);
    process.exit(1);
  }
  process.exit(code ?? 0);
});
