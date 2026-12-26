# LuWu 值班台设计系统（MASTER）

> 本文件是 LuWu Web 界面（`web/`）的**单一设计规范来源**。Issue #48 建立基座，
> #50（项目/节点/任务管理页）与 #51 共同遵守。所有样式落在
> `web/src/styles.css`，通用控件落在 `web/src/features/ui/controls.tsx` 与
> `web/src/features/ui/icons.tsx`。

## 1. 美学定位

**Swiss Engineering Ledger + Developer Operations Console。**

- 高密度（`Density: 8/10`）：4px / 8px 网格，信息紧凑但不拥挤；一屏能看完多条事实。
- 方刻度（`.tick`）表达正交事实，克制使用语义色；颜色只用来区分事实，不做装饰。
- 零 Emoji 图标，全部使用 1.5px 统一描边的内联线性 SVG（`icons.tsx`）。
- 标题改用现代无衬线粗体（`--sans`）+ `text-wrap: balance`，不再使用宋体衬线。
- 数据、ID、时间、epoch 一律等宽字体（`--mono`）+ `font-variant-numeric: tabular-nums`。
- 终端是唯一一块深色专注面，明暗主题下都保持高辨识度。

## 2. 同源 CSP 红线

`web/serve.go` 的 CSP 为
`default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'`，
Electron 的 `policy.js` 额外拦截一切外网请求。

- **严禁**在 CSS/HTML/TS 中出现任何外链 `@import`、外链字体、外链图标、外链脚本或 CDN 地址。
- 字体栈全部本地优先；图标全部内联 SVG；不新增 npm 依赖。

## 3. 双主题与三层语义 Token

主题模式：`light`（默认亮色工程纸面）/ `dark`（暗色 OLED 值班模式）/ `system`（跟随系统）。
`useTheme()` 同步 `document.documentElement.dataset.theme`：

- `light` → `data-theme="light"`
- `dark` → `data-theme="dark"`
- `system` → 移除 `data-theme`，由 `@media (prefers-color-scheme: dark)` 接管

### 3.1 表面（Surface）

| Token | Light | Dark |
| --- | --- | --- |
| `--surface-bg` | `#F3F2EE` | `#0F172A` |
| `--surface-card` | `#FAF9F6` | `#1B2336` |
| `--surface-muted` | `#EAE8E1` | `#242E45` |
| `--surface-elevated` | `#FFFFFF` | `#27344D` |
| `--border-subtle` | `#DCDAD2` | `#2E3A52` |
| `--border-strong` | `#A8A69D` | `#475569` |
| `--text-primary` | `#14171A` | `#F8FAFC` |
| `--text-secondary` | `#484D4A` | `#CBD5E1` |
| `--text-muted` | `#6A706C` | `#94A3B8` |

### 3.2 终端专属表面（明暗主题下均是深色专注区）

| Token | 值 |
| --- | --- |
| `--terminal-bg` | `#0B101B` |
| `--terminal-ink` | `#E6EDF3` |
| `--terminal-dim` | `#8B949E` |
| `--terminal-rule` | `#232D3F` |

### 3.3 四维事实与动作语义色（对比度 ≥ WCAG AA 4.5:1）

| 语义 | Token | Light | Dark |
| --- | --- | --- | --- |
| 已核实 / 可写 / 通过 | `--fact-ok` | `#15803D` | `#22C55E` |
| 柔底 | `--fact-ok-soft` | `#E3F1E7` | `#122E22` |
| 阻塞 / 拒绝 / 危险 / 隔离 | `--fact-blocked` | `#B91C1C` | `#F87171` |
| 柔底 | `--fact-blocked-soft` | `#FBE7E4` | `#351B1B` |
| 未上报 / 过期 / 待核对 | `--fact-pending` | `#B45309` | `#FBBF24` |
| 柔底 | `--fact-pending-soft` | `#F8EEDB` | `#33280E` |
| 主动作 / 输入权 | `--fact-action` | `#1D4ED8` | `#3B82F6` |
| 主动作 hover | `--fact-action-hover` | `#1E40AF` | `#2563EB` |
| 柔底 | `--fact-action-soft` | `#E2EAFB` | `#16294A` |
| 主动作上的文字 | `--fact-action-ink` | `#FFFFFF` | `#081120` |
| 危险按钮上的文字 | `--fact-blocked-ink` | `#FFFFFF` | `#1A0B0B` |
| 危险按钮 hover | `--fact-blocked-hover` | `#991B1B` | `#EF4444` |
| 焦点环 | `--focus-ring` | `#1D4ED8` | `#60A5FA` |

### 3.4 向后兼容旧变量别名

尚未重构的 `ProjectsPage` / `NodesPage` / `TasksPage` / `TaskDetailPage` 继续使用旧变量名；
在 `:root` 与 `[data-theme="dark"]` 中把旧变量映射到新语义 Token：

`--paper`→`--surface-bg`、`--paper-raised`→`--surface-card`、`--rule`→`--border-subtle`、
`--rule-strong`→`--border-strong`、`--ink`→`--text-primary`、`--ink-soft`→`--text-secondary`、
`--ink-faint`→`--text-muted`、`--jade`→`--fact-ok`、`--brick`→`--fact-blocked`、
`--indigo`→`--fact-action`、`--amber`→`--fact-pending`。

## 4. 字体栈（纯本地同源）

```css
--sans: "IBM Plex Sans", "Inter", -apple-system, BlinkMacSystemFont, "PingFang SC",
  "Hiragino Sans GB", "Noto Sans SC", "Microsoft YaHei", system-ui, sans-serif;
--mono: "JetBrains Mono", ui-monospace, "SFMono-Regular", "Menlo", "Consolas",
  "PingFang SC", monospace;
```

## 5. 基础控件

- `.button`：最小高度 `34px`；hover / active / disabled 态清晰且**不改变盒模型尺寸**（不抖动）。
  变体：`.button--primary`、`.button--quiet`、`.button--danger`、`.button--sm`。
  `@media (max-width: 768px)` 下最小高度 `44px`（触控友好）。
- `.input`：input / select / textarea 统一高度、内边距、焦点高亮与深浅色背景。
  块级铺满用 `.input--block`。
- 键盘焦点：全局 `:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 2px; }`。
- 动效：`@media (prefers-reduced-motion: reduce)` 下禁用非必要过渡。

## 6. 布局与通用类（供全局与 #50 / #51 复用）

| 类 | 用途 |
| --- | --- |
| `.app-shell` | 左侧固定 220px 侧边栏 + 右侧主工作区（`.topbar` + `.workspace-content`，最大 1440px）。`<= 860px` 折叠为顶部横向导航。 |
| `.auth-shell` / `.auth-card` | 未登录的居中登录工作台卡片（管理员口令主表单 + 分隔线 + 一次性引导/配对凭据）。 |
| `.modal-backdrop` / `.modal` | 居中模态框：`.modal__head`、`.modal__body`、`.modal__foot`。`ModalDialog` 组件封装。 |
| `.drawer-backdrop` / `.drawer` / `.drawer--lg` | 右侧滑出抽屉：`.drawer__head`、`.drawer__body`、`.drawer__foot`。`Drawer` 组件封装。 |
| `.master-detail` | 左列表栏（`340px`）+ 右详情区（`minmax(0, 1fr)`）；`<= 960px` 单列。 |
| `.stepper` | 水平步骤条（`.stepper__item`、`.stepper__index`、`.stepper__label`）。 |
| `.segmented-tabs` | 分段页签（`.segmented-tabs__tab`、`.segmented-tabs__count`）。`SegmentedTabs` 组件封装。 |
| `.fact-matrix` | 2×2 四格事实矩阵（`.fact-matrix__cell`、`.fact-matrix__term`、`.fact-matrix__value`、`.fact-matrix__status`、`.four__source`、`.four__stale`）。 |
| `.fact-strip` | 收件箱行内紧凑四格事实条（`.fact-strip__cell`、`.fact-strip__text`）。 |
| `.danger-zone` | 危险操作隔离框（左侧红色边条 + 柔红底）。 |
| `.chip` / `.chip--active` | 快捷原因芯片。 |
| `.badge` / `.badge--warning` / `.badge--danger` | 只读恢复模式等状态徽标。 |
| `.sr-only` | 仅供读屏的状态播报。 |

## 7. 无障碍约定

- 模态框使用 `role="dialog"` + `aria-modal="true"` + `aria-label={title}`；支持 `Escape` 关闭，
  打开时聚焦对话框内首个表单控件（否则关闭按钮），卸载时把焦点还给打开前的元素。
- 图标默认 `aria-hidden="true"` 且 `focusable="false"`；传 `label` 时改为 `role="img" aria-label={label}`。
- 导航按钮：`收件箱` 等通过 `aria-label` 保持精确可访问名称，待处理计数角标 `aria-hidden`，
  另用 `role="status"` 的 `.sr-only` 区域播报「待处理阻塞 N 条」。
- 主题切换用 `aria-pressed` 的按钮组（`亮色` / `暗色` / `跟随系统`）。
- 终端全屏：可写态下 `Escape` 属于终端程序（vim/claude/codex），**不能**被界面拦截退出全屏；
  只读态或点击「退出全屏」按钮才退出。

## 8. 四态事实铁律（摘自 `GLOSSARY.md`）

连接、进程、Agent、交付四个维度各自独立、不互相派生；未上报显示为「未上报」，
过期显示为「已过期，不构成当前依据」。「进程已退出」不会把交付显示成「通过」。
