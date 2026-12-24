'use strict';

// 应用菜单。桌面壳不做富文本编辑，但用户仍然要在输入框里写字，所以标准编辑
// 快捷键必须可用：Electron 只有在菜单里挂了带 role 的项时才把它们绑定成快捷键。
// 模板是纯函数，方便测试在没有 Electron 的情况下核对每一项。

// editMenu 提供撤销、重做、剪切、复制、粘贴与全选，绑定各平台的惯用组合键。
function editMenu(isMac) {
  const mod = isMac ? 'Command' : 'Control';
  return {
    label: '编辑',
    submenu: [
      { role: 'undo', label: '撤销', accelerator: `${mod}+Z` },
      { role: 'redo', label: '重做', accelerator: isMac ? 'Shift+Command+Z' : 'Control+Y' },
      { type: 'separator' },
      { role: 'cut', label: '剪切', accelerator: `${mod}+X` },
      { role: 'copy', label: '复制', accelerator: `${mod}+C` },
      { role: 'paste', label: '粘贴', accelerator: `${mod}+V` },
      { role: 'selectAll', label: '全选', accelerator: `${mod}+A` },
    ],
  };
}

// viewMenu 里的「重试连接」复用离线重试的同一条路径，不重新载入到别的地址。
function viewMenu(isMac, onRetry) {
  const mod = isMac ? 'Command' : 'Control';
  return {
    label: '视图',
    submenu: [
      { label: '重试连接', accelerator: `${mod}+R`, click: () => onRetry() },
      { type: 'separator' },
      { role: 'resetZoom', label: '实际大小', accelerator: `${mod}+0` },
      { role: 'zoomIn', label: '放大', accelerator: `${mod}+Plus` },
      { role: 'zoomOut', label: '缩小', accelerator: `${mod}+-` },
      { type: 'separator' },
      { role: 'togglefullscreen', label: '切换全屏', accelerator: isMac ? 'Control+Command+F' : 'F11' },
    ],
  };
}

// appMenu 只在 macOS 出现：没有它就没有标准的退出与隐藏快捷键。
function appMenu(isMac) {
  if (!isMac) return null;
  return {
    label: 'LuWu',
    submenu: [
      { role: 'about', label: '关于 LuWu' },
      { type: 'separator' },
      { role: 'hide', label: '隐藏 LuWu', accelerator: 'Command+H' },
      { role: 'hideOthers', label: '隐藏其他', accelerator: 'Command+Alt+H' },
      { role: 'unhide', label: '全部显示' },
      { type: 'separator' },
      { role: 'quit', label: '退出 LuWu', accelerator: 'Command+Q' },
    ],
  };
}

// windowMenu 只管理这个窗口，不提供任何会启动外部进程的入口。
function windowMenu(isMac) {
  return {
    label: '窗口',
    submenu: [
      { role: 'minimize', label: '最小化', accelerator: isMac ? 'Command+M' : 'Control+M' },
      { role: 'zoom', label: '缩放' },
      { role: 'close', label: '关闭窗口', accelerator: isMac ? 'Command+W' : 'Control+W' },
    ],
  };
}

// buildMenuTemplate 组装完整菜单。devTools 为真时（仅开发启动）追加开发者工具项。
function buildMenuTemplate({ isMac = false, onRetry = () => {}, devTools = false } = {}) {
  const template = [];
  const appEntry = appMenu(isMac);
  if (appEntry) template.push(appEntry);
  template.push(editMenu(isMac));
  const view = viewMenu(isMac, onRetry);
  if (devTools) {
    view.submenu.push({ type: 'separator' });
    view.submenu.push({
      role: 'toggleDevTools',
      label: '开发者工具',
      accelerator: isMac ? 'Alt+Command+I' : 'Control+Shift+I',
    });
  }
  template.push(view);
  template.push(windowMenu(isMac));
  return template;
}

module.exports = { editMenu, viewMenu, windowMenu, buildMenuTemplate };
