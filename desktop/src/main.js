'use strict';

// Electron 的真实入口（package.json 的 main）。这里只做一件事：把 Electron 模块
// 交给 src/app.js 的装配。装配逻辑全部在 app.js 里，测试用 Node mock 替换
// electron 模块后 require 本文件，就能跑真实的入口回调。

const { bootstrap } = require('./app');

module.exports = bootstrap(require('electron'));
