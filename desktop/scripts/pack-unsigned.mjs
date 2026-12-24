#!/usr/bin/env node
// 未签名目录打包：只产出当前平台的未打包目录（electron-builder --dir）。
// 不签名、不公证、不生成安装器、不发布，也不运行产物。
//
//   npm run pack
//
// 强制未签名的环境：
//   - package.json 里 mac.identity=null、win.signAndEditExecutable=false；
//   - 这里再关掉 electron-builder 的证书自动发现，避免拿本机钥匙串里的身份来签。

import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function builderCLI() {
  const require = createRequire(import.meta.url);
  const pkgPath = require.resolve('electron-builder/package.json');
  const pkg = JSON.parse(fs.readFileSync(pkgPath, 'utf8'));
  const bin = typeof pkg.bin === 'string' ? pkg.bin : pkg.bin['electron-builder'];
  return path.join(path.dirname(pkgPath), bin);
}

let cli;
try {
  cli = builderCLI();
} catch (error) {
  console.error(`找不到 electron-builder：请先在 desktop/ 里执行 npm ci（${error.message}）`);
  process.exit(1);
}

const args = [cli, '--dir', '--publish', 'never', ...process.argv.slice(2)];
console.log(`electron-builder ${args.slice(1).join(' ')}`);

const result = spawnSync(process.execPath, args, {
  cwd: root,
  stdio: 'inherit',
  env: {
    ...process.env,
    // 未签名：不要自动发现签名身份，也不要跑公证。
    CSC_IDENTITY_AUTO_DISCOVERY: 'false',
    CSC_LINK: '',
    CSC_KEY_PASSWORD: '',
    APPLE_ID: '',
    APPLE_APP_SPECIFIC_PASSWORD: '',
    APPLE_TEAM_ID: '',
    WIN_CSC_LINK: '',
    GH_TOKEN: '',
  },
});

if (result.status !== 0) {
  console.error(`未签名目录打包失败，退出码 ${result.status}`);
  process.exit(result.status ?? 1);
}

const outDir = path.join(root, 'dist');
const produced = fs.existsSync(outDir)
  ? fs.readdirSync(outDir, { withFileTypes: true }).filter((entry) => entry.isDirectory())
  : [];
console.log(`未签名目录已生成：${outDir}`);
for (const entry of produced) {
  console.log(`  - ${path.join(outDir, entry.name)}`);
}
if (produced.length === 0) {
  console.error('打包没有产出目录，请检查上面的日志');
  process.exit(1);
}
console.log('产物未签名、未公证，仅供本机核对；分发前请按平台文档处理签名与公证。');
