'use strict';

// 桌面端的全部安全判断都在这里，入口只负责把 Electron 的回调接到这些函数上。
// 三条规则贯穿始终：
//   1. 目标白名单只有用户配置的那个回环源；
//   2. 白名单之外的跳转、子窗口、资源请求、权限与下载一律拒绝，不做「先放行再提醒」；
//   3. 没有任何 Node 或 IPC 能力交给页面——本模块也不提前假设页面可信。
// 注意这里没有任何「交给系统浏览器」的判断：桌面端一次也不打开系统浏览器，
// 窗口与外部链接一律直接拒绝。

const { URL, pathToFileURL } = require('node:url');

// 永不离开本机的 scheme：它们不产生网络请求，内联进已加载页面。
const LOCAL_ONLY_SCHEMES = new Set(['data:', 'blob:', 'about:']);
// 开发期打开开发者工具时才会出现的内部 scheme；生产构建不含 devtools。
const DEVTOOLS_SCHEMES = new Set(['devtools:', 'chrome-devtools:']);
// 根页面必须是 HTML：服务在跑却只回 JSON / 纯文本时，等于没有把 Web UI 交出来。
const ROOT_HTML_TYPE = 'text/html';
// 没带 -tags webui 构建的服务通常在根路径上回 404；被网关挡住时回 503。
const MISSING_WEBUI_STATUS = new Set([404, 503]);

function parseURL(raw) {
  try {
    return new URL(String(raw));
  } catch {
    return null;
  }
}

// asURL 接受已经解析好的 URL 对象或一个字符串，解析不出来就返回 null。
function asURL(value) {
  if (value && typeof value === 'object' && typeof value.href === 'string') return value;
  return parseURL(value);
}

// isWebuiRootResponse 是「根页面确实是 LuWu 的 Web UI」的唯一判据：
// 必须 200，且 Content-Type 的媒体类型是 text/html。
function isWebuiRootResponse(status, contentType) {
  if (Number(status) !== 200) return false;
  const type = String(contentType == null ? '' : contentType)
    .split(';')[0]
    .trim()
    .toLowerCase();
  return type === ROOT_HTML_TYPE;
}

// missesWebui 判断「服务在跑，但没有交出 Web UI」的响应码：这种情况要提示
// 用户用 -tags webui 重新构建，而不是笼统地说服务没起来。
function missesWebui(status) {
  return MISSING_WEBUI_STATUS.has(Number(status));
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

  // isOfflinePage 认本机离线提示页本身（忽略主进程附加的查询串与片段）。
  function isOfflinePage(value) {
    if (!offlineHref) return false;
    const parsed = asURL(value);
    if (!parsed || parsed.protocol !== 'file:') return false;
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

  // isOnlineNavigation 是「服务在线」的判据：主文档导航落在目标同源上，且响应码
  // 是 200。404 / 503 的页面同样「加载完成」，但它们不是 Web UI。
  function isOnlineNavigation(raw, httpResponseCode) {
    if (Number(httpResponseCode) !== 200) return false;
    return isAllowedNavigation(raw);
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
    offlineHref,
    allowedOrigins,
    allowedAuthorities,
    isOfflinePage,
    isAllowedNavigation,
    isOnlineNavigation,
    isAllowedRequest,
    isAllowedPermission,
    isAllowedDownload,
  };
}

module.exports = {
  LOCAL_ONLY_SCHEMES,
  DEVTOOLS_SCHEMES,
  ROOT_HTML_TYPE,
  MISSING_WEBUI_STATUS,
  isWebuiRootResponse,
  missesWebui,
  createPolicy,
};
