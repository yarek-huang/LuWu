'use strict';

// 桌面端的全部安全判断都在这里，入口只负责把 Electron 的回调接到这些函数上。
// 三条规则贯穿始终：
//   1. 目标白名单只有用户配置的那个回环源；
//   2. 白名单之外的跳转、子窗口、资源请求、权限与下载一律拒绝，不做「先放行再提醒」；
//   3. 没有任何 Node 或 IPC 能力交给页面——本模块也不提前假设页面可信。

const { URL, pathToFileURL } = require('node:url');

// 永不离开本机的 scheme：它们不产生网络请求，内联进已加载页面。
const LOCAL_ONLY_SCHEMES = new Set(['data:', 'blob:', 'about:']);
// 开发期打开开发者工具时才会出现的内部 scheme；生产构建不含 devtools。
const DEVTOOLS_SCHEMES = new Set(['devtools:', 'chrome-devtools:']);
// 允许交给系统默认浏览器的最外层 scheme。只有 http(s)，别的（file:、mailto:、
// smb:、javascript: 等）都不转发，避免把任意原生能力交给页面。
const EXTERNAL_SCHEMES = new Set(['http:', 'https:']);

function parseURL(raw) {
  try {
    return new URL(String(raw));
  } catch {
    return null;
  }
}

// createPolicy 围绕唯一目标生成一组判断函数。offlinePageFile 是本机离线提示页，
// 只有这一条 file: 路径被允许，且只作为主进程自己发起的加载目标。
function createPolicy(target, { offlinePageFile = '', devTools = false } = {}) {
  const offlineHref = offlinePageFile ? pathToFileURL(offlinePageFile).href : '';
  const allowedOrigins = new Set([target.origin]);
  const allowedAuthorities = new Set([String(target.authority).toLowerCase()]);

  function isTargetOrigin(parsed) {
    return allowedOrigins.has(parsed.origin);
  }

  function isTargetAuthority(parsed) {
    return allowedAuthorities.has(String(parsed.host).toLowerCase());
  }

  // isOfflinePage 认本机离线提示页本身（忽略主进程附加的查询串）。
  function isOfflinePage(parsed) {
    if (!offlineHref || parsed.protocol !== 'file:') return false;
    return parsed.href.split('?')[0].split('#')[0] === offlineHref;
  }

  // isAllowedNavigation 用于页面发起的跳转（will-navigate / will-redirect）。
  // 只有目标同源页面可以成为新的主文档；file:// 离线页只能由主进程加载。
  function isAllowedNavigation(raw) {
    const parsed = parseURL(raw);
    if (!parsed) return false;
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return false;
    return isTargetOrigin(parsed);
  }

  // isAllowedRequest 是资源白名单：一个请求要么去同一个回环源（含它自己的
  // WebSocket），要么是本机离线页与不产生网络请求的内部 scheme，其余全部取消。
  function isAllowedRequest(raw) {
    const parsed = parseURL(raw);
    if (!parsed) return false;
    const scheme = parsed.protocol;
    if (LOCAL_ONLY_SCHEMES.has(scheme)) return true;
    if (DEVTOOLS_SCHEMES.has(scheme)) return devTools;
    if (scheme === 'file:') return isOfflinePage(parsed);
    if (scheme === 'http:' || scheme === 'https:') return isTargetOrigin(parsed);
    if (scheme === 'ws:' || scheme === 'wss:') return isTargetAuthority(parsed);
    return false;
  }

  // isSafeExternal 判断一个被拒的跳转是否值得交给系统浏览器。它不把页面
  // 留在应用窗口里，也不把任何 Electron 能力交出去。
  function isSafeExternal(raw) {
    const parsed = parseURL(raw);
    return Boolean(parsed) && EXTERNAL_SCHEMES.has(parsed.protocol);
  }

  // 权限与下载没有白名单：桌面端不需要摄像头、麦克风、定位、通知、剪贴板读取、
  // 文件系统访问，也不需要保存任何下载物。
  function isAllowedPermission() {
    return false;
  }

  function isAllowedDownload() {
    return false;
  }

  return {
    target,
    allowedOrigins,
    allowedAuthorities,
    isAllowedNavigation,
    isAllowedRequest,
    isSafeExternal,
    isAllowedPermission,
    isAllowedDownload,
  };
}

module.exports = {
  LOCAL_ONLY_SCHEMES,
  DEVTOOLS_SCHEMES,
  EXTERNAL_SCHEMES,
  createPolicy,
};
