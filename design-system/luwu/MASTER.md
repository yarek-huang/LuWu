# LuWu 值班台设计系统（MASTER）

> 本文件是 LuWu Web 界面（`web/`）的**单一设计规范来源**。Issue #48 建立基座，
> #50（项目/节点/任务管理页）、#51 与 #52（两段式项目空间外壳、URL 历史栈
> 面包屑、⌘K 命令面板与共用速览原语）共同遵守。所有样式落在
> `web/src/styles.css`，通用控件落在 `web/src/features/ui/controls.tsx` 与
> `web/src/features/ui/icons.tsx`。

## 1. 美学定位

**Swiss Engineering Ledger + Developer Operations Console。**

- 高密度（`Density: 8/10`）：4px / 8px 网格，信息紧凑但不拥挤；一屏能看完多条事实。
- 方刻度（`.tick`）表达正交事实，克制使用语义色；颜色只用来区分事实，不做装饰。
- 零 Emoji 图标，全部使用 1.5px 统一描边的内联线性 SVG（`icons.tsx`）。
- 标题改用现代无衬线粗体（`--sans`）+ `text-wrap: balance`，不再使用宋体衬线。
- 三级标题节奏（#59 统一）：`.page__title` / `.task__title` `22px / 700 / 1.25 / -0.015em`；
  `.panel__title` 与 `.section__title` 统一 `15px / 650 / 1.35 / -0.005em`（`panel__head` / `row__headline`
  内的标题去掉多余上下外边距，均带 `overflow-wrap: anywhere`）；正文 `14px / 1.55`。
  `.page__head` 左侧文本列 `flex: 1 1 320px; min-width: 0`，`.row__title` / `.row__goal` / `.row__id`
  长内容折行不顶开 `.row__actions`。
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
| `--border-strong` | `#8A887F` | `#6F8098` |
| `--border-control`（#72） | `#7C7A72` | `#7C8DA6` |
| `--text-primary` | `#14171A` | `#F8FAFC` |
| `--text-secondary` | `#484D4A` | `#CBD5E1` |
| `--text-muted` | `#5B615E` | `#94A3B8` |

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
| 已核实 / 可写 / 通过 | `--fact-ok` | `#166534` | `#22C55E` |
| 柔底 | `--fact-ok-soft` | `#E3F1E7` | `#122E22` |
| 阻塞 / 拒绝 / 危险 / 隔离 | `--fact-blocked` | `#B91C1C` | `#F87171` |
| 柔底 | `--fact-blocked-soft` | `#FBE7E4` | `#351B1B` |
| 未上报 / 过期 / 待核对 | `--fact-pending` | `#92400E` | `#FBBF24` |
| 柔底 | `--fact-pending-soft` | `#F8EEDB` | `#33280E` |
| 主动作 / 输入权 | `--fact-action` | `#1D4ED8` | `#3B82F6` |
| 主动作 hover | `--fact-action-hover` | `#1E40AF` | `#5596F8` |
| 柔底 | `--fact-action-soft` | `#E2EAFB` | `#16294A` |
| 主动作上的文字 | `--fact-action-ink` | `#FFFFFF` | `#081120` |
| 危险按钮上的文字 | `--fact-blocked-ink` | `#FFFFFF` | `#1A0B0B` |
| 危险按钮 hover | `--fact-blocked-hover` | `#991B1B` | `#EF4444` |
| 焦点环 | `--focus-ring` | `#1D4ED8` | `#60A5FA` |

> **`--fact-action` 作正文色的红线（#72 / P2-13）**：暗色 `--fact-action #3B82F6` 在 `--surface-card #1B2336`
> 上只有 4.26:1、在 `--surface-muted #242E45` 上 3.68:1、在 `--fact-action-soft #16294A` 上 3.94:1，
> **不得用作 13px 正文色**；只作大面积填充 / 图形 / ≥ 18px 加粗或图标色。正文与文字型控件状态一律改用
> `--text-primary` / `--text-secondary`，或走 `--focus-ring`（亮 `#1D4ED8`、暗 `#60A5FA`，在柔底与卡片上均 ≥ 5.7:1）。
>
> **控件边界与选中态（#72 / P1-08 · P2-12）**：`.button--quiet`、`.theme-switch`、`.segmented-tabs` 的边界
> 用 `--border-control`（亮 `#7C7A72` / 暗 `#7C8DA6`，对 `--surface-bg` / `--surface-card` / `--surface-muted` /
> `--surface-elevated` 四层表面均 ≥ 3:1，实算见 `docs/acceptance/72.md`）；`--border-subtle` 只留给装饰性分隔线。
> 选中态（`.theme-switch__button--active`、`.segmented-tabs__tab--active`）除加粗外再带一条 `inset 0 -2px 0
> var(--fact-action)` 下边线（亮 6.70:1 / 暗 3.39:1 on `--surface-elevated`），不只靠底色差表达状态。
>
> **暗色主按钮 hover/active（#72 / P1-02）**：暗色 `--fact-action-ink #081120` 在 `--fact-action #3B82F6` 上 5.14:1；
> hover/active 用 `--fact-action-hover #5596F8`（6.39:1），不再回落 `#2563EB`（3.66:1）。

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
- 键盘焦点：全局 `:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 2px; }`；
  填充色按钮 `.button--primary` / `.button--danger` 叠加 `box-shadow: 0 0 0 2px var(--surface-bg)`，
  在 focus-ring 与填充色同色系时也有一圈页面底色把环和按钮隔开（#59）。
- 聚焦滚动：`html { scroll-padding-top: 84px; scroll-padding-bottom: 96px; }`，`<= 1100px` 起顶栏（flex-wrap）
  可能折行，`scroll-padding-top` 提前提到 `116px`（#72 / P2-14；`<= 860px` 沿用同一取值）——聚焦 / `scrollIntoView`
  的元素不被粘性 `.topbar` 与底部粘性条遮住（WCAG 2.2 · Focus Not Obscured）。
- 动效：`@media (prefers-reduced-motion: reduce)` 下禁用非必要过渡；`.loading-line::before` 停止旋转。
- `.button:active:not(:disabled)` 只加内阴影（不改变宽高与边框厚度），`prefers-reduced-motion` 下无过渡。
- 禁用态：`.button[disabled]` 透明度 `0.55`（原 `0.45`），保证禁用态文字仍可辨认。
- 等宽输入控件（`<TextInput mono>`）默认 `spellCheck={false}`、`autoCorrect="off"`、`autoCapitalize="none"`（调用方显式传值优先），避免 ID / 路径 / 口令被拼写纠错或自动大写改写。

### 5.1 字段说明原语 `<InfoTip>` / `<Field info>` / `<CheckField>`（#56）

| 组件 / 类 | 约定 |
| --- | --- |
| `IconInfo` | 1.5px 描边内联 SVG（圆环 + `i`），复用于所有字段帮助入口；无外链、无 Emoji。 |
| `InfoTip` | 字段标题旁的 ⓘ 按钮（`aria-label="<字段>填写说明"`、`aria-expanded`、`aria-controls`）。点击展开 `.info-tip__popover`：通过 `createPortal` 挂到 `document.body`，`position: fixed`、`z-index: 140`，按触发按钮的视口矩形定位并留 12px 边距，底部空间不足且上方宽裕时翻到按钮上方——不被抽屉 / 模态框的 `overflow` 裁剪，也不撑动字段布局。 |
| `InfoTip` 焦点流转（#59） | 浮层在 Portal 里、不在 ⓘ 的 DOM 顺序之后，所以每次打开时把焦点交给浮层：有示例就落到首个 `CopyButton`，只有摘要则落到浮层本身（`tabIndex=-1`）；只在打开时聚焦一次，滚动 / resize 重算定位不抢回焦点。`Escape` 或再点 ⓘ 收起时焦点回到 ⓘ。 |
| `InfoContent` | `string`（仅摘要）或 `{ summary; constraints?: string[]; examples?: InfoExample[] }`；浮层内依次渲染 `.info-tip__title` / `.info-tip__summary` / `.info-tip__constraints` / `.info-tip__examples`，每个示例旁带 `CopyButton` 一键复制。 |
| 互斥单开 | 打开时派发 `window` 事件 `luwu:infotip-open`（detail 为浮层 id），其它已打开的 `InfoTip` 收到后自动收起——页面上同时最多一个帮助浮层。 |
| 关闭与非裁剪 | 点触发按钮或浮层以外的区域（`mousedown`）关闭；鼠标移入浮层不关闭、可选中文字与点击复制（WCAG 1.4.13）；`Escape` 在 `document` **捕获阶段** 截停（`preventDefault` + `stopPropagation` + `stopImmediatePropagation`）并只收起浮层、把焦点还给 ⓘ——底下的 `Drawer` / `ModalDialog` 不会被误关；`.terminal--writable` 内的 `Escape` 永远属于终端程序。 |
| `<Field label info>` | **严禁在 `<label>` 内同时放 `<button>`（ⓘ）和 `<input>`**（HTML5 `<label>` 会把首个可标记子元素当成关联控件，破坏点击标签聚焦与 `getByLabelText`）。带 `info` 时改用 `<div class="field">` + `.field__head`（`<label htmlFor={controlId}>` + `InfoTip`），用 `useId()` 或子控件已有 `id` 生成 `controlId` 并通过 `cloneElement` 注入，`hint` 经 `aria-describedby` 指向 `.field__hint`；未传 `info` 时保持原有 `<label class="field">` 结构零变化。 |
| `<CheckField>` | 带 `InfoTip` 的复选框行：`<input type="checkbox" id>` 与 `<label class="field__label" htmlFor>` 绑定，ⓘ 并列渲染在旁——点 ⓘ 只开说明，不切换勾选态。 |
| 浮层对比度 | 亮色：`--surface-elevated` `#FFFFFF` 上 `--text-primary` / `--text-secondary` / `--text-muted`（`#5B615E`，示例标签在 `--surface-muted` 上也 ≥ 4.5:1）；暗色：`--surface-elevated` `#27344D` 上 `#F8FAFC` / `#CBD5E1` / `#94A3B8`，文本对比度均 ≥ 4.5:1；边框 `--border-strong`（亮 `#8A887F` / 暗 `#6F8098`）对浮层底色 ≥ 3:1，暗色下阴影更深并补一圈细描边。 |
| 浮层排版节奏（#59） | `padding: 12px 14px`、`border-radius: 6px`；`.info-tip__title` 13px/700 与摘要之间用 `.info-tip__head` 底部分隔线（`--border-subtle`）分开；摘要 `margin-top: 8px`、约束列表 `padding-left: 18px` 且 `::marker` 用 `--text-muted`；示例区 `margin-top: 10px`、`padding-top: 9px` 顶部一条分隔线，每条示例 `padding: 4px 6px`、`border-radius: 4px`、底色 `--surface-muted`。 |
| `.field__head` | `display: inline-flex; align-items: center; gap: 5px; flex-wrap: wrap;`，让字段标题与 ⓘ 紧凑水平对齐。 |
| `.info-tip__trigger` | `18×18` 圆形透明按钮、边框常驻（透明）——hover / `:focus-visible` / 展开态只换 `color` / `background` / `border-color`，零尺寸抖动；`::before` 把命中区外扩到 `24×24`（WCAG 2.2 · Target Size Minimum），不改行高不撑字段；`<= 768px` 视觉尺寸扩至 `28×28`。 |

## 6. 布局与通用类（供全局与 #50 / #51 复用）

| 类 | 用途 |
| --- | --- |
| `.app-shell` | 左侧固定 220px 侧边栏 + 右侧主工作区（`.topbar` + `.workspace-content`，最大 1440px）。`<= 860px` 折叠为顶部横向导航。 |
| `.auth-shell` / `.auth-card` | 未登录的居中登录工作台卡片（管理员口令主表单 + 分隔线 + 一次性引导/配对凭据）。 |
| `.modal-backdrop` / `.modal` | 居中模态框：`.modal__head`、`.modal__body`、`.modal__foot`。`ModalDialog` 组件封装；`.modal__body` / `.drawer__body` / `.cmdk__list` / `.triage-panel__body` 带 `overscroll-behavior: contain`，内部滚到底不链式滚动背后主页面。 |
| `.drawer-backdrop` / `.drawer` / `.drawer--lg` | 右侧滑出抽屉：`.drawer__head`、`.drawer__body`、`.drawer__foot`。`Drawer` 组件封装。 |
| `.field__head` / `.info-tip__trigger` / `.info-tip__popover` | 字段帮助原语（#56，详见 5.1）：标题行、ⓘ 触发按钮与视口浮层。 |
| `.master-detail` | 左列表栏（`340px`）+ 右详情区（`minmax(0, 1fr)`）；`<= 960px` 单列。 |
| `.stepper` | 水平步骤条（`.stepper__item`、`.stepper__index`、`.stepper__label`）。 |
| `.segmented-tabs` | 分段页签（`.segmented-tabs__tab`、`.segmented-tabs__count`）。`SegmentedTabs` 组件封装。 |
| `.fact-matrix` | 2×2 四格事实矩阵（`.fact-matrix__cell`、`.fact-matrix__term`、`.fact-matrix__value`、`.fact-matrix__status`、`.four__source`、`.four__stale`）。 |
| `.fact-strip` | 收件箱行内紧凑四格事实条（`.fact-strip__cell`、`.fact-strip__text`）。 |
| `.danger-zone` | 危险操作隔离框（左侧红色边条 + 柔红底）。 |
| `.chip` / `.chip--active` | 快捷原因芯片。 |
| `.badge` / `.badge--ok` / `.badge--warning` / `.badge--danger` | 只读恢复模式等状态徽标；`--ok` 承运已核实 / 可信徽标（原 `NodesPage` 内联 `TRUSTED_BADGE` 已并入此类，状态色统一只来自 Token）。 |
| `.loading-line` | 「正在读取……」加载行：`display: flex` + 一个 10px 纯 CSS 旋转圆环（`::before`，`--border-strong` 轨道 + `--fact-action` 顶弧），不改文案；`prefers-reduced-motion` 下停转。 |
| `.empty` | 空态：`padding: 20px 18px`、虚线 `--border-subtle`、62ch 限宽；`strong` 15px/650 主句 + 13px `--text-secondary` 说明，首尾子元素去掉多余外边距。 |
| `.sr-only` | 仅供读屏的状态播报。 |
| `.row--selectable` / `.row--selected` | 整行可点主从列表行：`cursor: pointer`，hover 与 `:focus-visible` 高亮且不抖动盒模型；选中行左侧 `3px solid var(--fact-action)` + `var(--fact-action-soft)` 底。 |
| `.entity-chip-group` / `.entity-chip` | 实体芯片（种类 + 名称 + 短等宽 ID，完整 ID 在 `title`）。`--interactive` hover 高亮边框；`.entity-chip__kind` / `.entity-chip__name` / `.entity-chip__id`。包裹组避免 `<button>` 嵌套 `<button>`。 |
| `.copy-btn` / `.copy-btn--copied` | 一键复制按钮：固定 `24×24`，进入 1.5s「已复制」态只换图标与语义色，尺寸不变。 |
| `.triage-layout` / `.triage-panel` | 收件箱现场快处分屏（左待处理列表 + 右 `minmax(420px, 50%)` 现场终端面板；`<= 1024px` 叠放）。`.triage-panel__head` / `__body` / `__resolve`（粘性底栏：快捷芯片 + 输入框 + 确认解除）。 |
| `.workbench-with-dock` / `--right` | 统一任务编排台 + 常驻终端停靠栏：默认上下排布，`--right` 左右分屏 `minmax(0, 1fr) minmax(380px, 46%)`，`<= 1100px` 回退上下。 |
| `.terminal-dock` | 常驻终端停靠栏：`.terminal-dock__toolbar` 顶条；`--minimized` 只藏 `.terminal__surface`（不卸载组件、保留连接），顶条常驻 `.terminal-dock__summary` 四格事实条（`FactsSummary`，`role="group" aria-label="四类状态"`）与待处理阻塞徽标（`.badge--danger`「待处理阻塞 N」）；`--focus` 全屏覆盖层，专注态默认收起状态面板、可用顶条「显示状态 / 隐藏状态」呼出。 |

## 7. 两段式项目空间外壳与头部原语（#52）

| 类 / 组件 | 用途 |
| --- | --- |
| `.app-shell--collapsed` | 折叠侧栏：`> 860px` 左列固定 `56px`，隐藏 `.nav-item__label`、`.sidebar__brand-text`、`.sidenav__group-title` 与底部说明，图标居中并通过 `title` / `aria-label` 保持可读；`<= 860px` 自动退回顶部横向导航（不显示折叠态）。 |
| `.sidenav__group` / `.sidenav__group-title` | 侧栏两段分组：全局值班（收件箱 / 节点 / 终端）与项目空间（当前项目切换器 + 任务 / 项目子入口 / 项目）。 |
| `.project-switcher` | 当前项目切换卡：`<select aria-label="当前项目">` + 「快速新建项目」按钮；无项目时展示「全部项目 / 新建项目」提示。 |
| `.nav-item--scoped` | 项目空间里缩进一级的子导航（任务详情子项与逻辑仓库 / 仓库绑定 / Bot 成员）。 |
| `.breadcrumbs` | 顶栏层级面包屑：`.breadcrumbs__back`（返回来源页）、`.breadcrumbs__item`（父级可点击）、`.breadcrumbs__sep`、`.breadcrumbs__current`。父级按钮用 `aria-label` 与主导航按钮区分。 |
| `.cmdk-trigger` | 顶栏命令面板触发按钮：搜索图标 + 「搜索与命令」+ `<kbd>⌘K</kbd>`，`aria-label="打开命令面板"`。 |
| `.cmdk-backdrop` / `.cmdk` | `⌘K` 命令面板：`.cmdk__input`、`.cmdk__list`（`role="listbox"`）、`.cmdk__group`、`.cmdk__item`（`role="option"`）/`--active`、`.cmdk__meta`、`.cmdk__empty`。 |
| `CopyButton` / `EntityChip` / `BlockResolveDialog` | `controls.tsx` 共用原语：一键复制（1.5s 已复制态）、实体芯片（严禁 button 嵌套）、解除阻塞模态框（快捷原因芯片 + 原因输入框，默认预填 `已在终端里确认`）。 |
| `handleSelectableRowClick` / `handleSelectableRowKeyDown` | 整行可点列表原语：点击行内按钮/输入框不触发选中；Enter / Space 选中；ArrowUp / ArrowDown 在同列表 `[data-selectable-row="true"]` 行之间移动焦点并选中。 |
| `EntityPeekDrawer` | 跨对象速览抽屉（`features/peek/`）：Bot / 节点 / 绑定 / 逻辑仓库速览，节点可就地「发起观测检查」（`nodeCheck(..., { mode: "probe" })`）。 |

### 7.1 全局快捷键与终端避让

全局快捷键（`⌘K` / `Ctrl+K` 打开命令面板、`⌘B` / `Ctrl+B` 折叠侧栏）触发前必须检查：

- `document.activeElement` 或 `event.target` 位于 `.terminal--writable` 内时，**不拦截任何按键**（含 `Escape` 与单键）；
- `event.target` 位于 `input / textarea / select / [contenteditable="true"]` 内时，不拦截 `Ctrl+K` 与 `Ctrl+B`（输入控件自身的删行 / 光标移动）；
- `Escape` 只在命令面板内关闭面板；可写终端里的 `Escape` 永远属于终端程序。

新增内联图标（1.5px 统一描边）：`IconSearch`、`IconSidebar`、`IconArrowLeft`、`IconBot`、`IconGitBranch`、`IconDockBottom`、`IconDockRight`、`IconMinimize`、`IconInfo`（#56）。

## 8. 无障碍约定

- 模态框使用 `role="dialog"` + `aria-modal="true"` + `aria-label={title}`；支持 `Escape` 关闭，
  打开时聚焦对话框内首个表单控件（否则关闭按钮），卸载时把焦点还给打开前的元素。
- 图标默认 `aria-hidden="true"` 且 `focusable="false"`；传 `label` 时改为 `role="img" aria-label={label}`。
- 导航按钮：`收件箱` 等通过 `aria-label` 保持精确可访问名称，待处理计数角标 `aria-hidden`，
  另用 `role="status"` 的 `.sr-only` 区域播报「待处理阻塞 N 条」。
- 主题切换用 `aria-pressed` 的按钮组（`亮色` / `暗色` / `跟随系统`）。
- 终端全屏：可写态下 `Escape` 属于终端程序（vim/claude/codex），**不能**被界面拦截退出全屏；
  只读态或点击「退出全屏」按钮才退出。

## 9. 四态事实铁律（摘自 `GLOSSARY.md`）

连接、进程、Agent、交付四个维度各自独立、不互相派生；未上报显示为「未上报」，
过期显示为「已过期，不构成当前依据」。「进程已退出」不会把交付显示成「通过」。

## 10. 模态栈、脏表单防护、回执轨与骨架屏（#64）

| 类 / 组件 / 行为 | 约定 |
| --- | --- |
| 对话框栈 `dialogStack`（`controls.tsx`） | 模块级 LIFO 栈：`useDialogFocus` 在 `open === true` 时压入唯一 token，关闭 / 卸载时移除。`Drawer` 内再开 `ModalDialog` 时，`Escape` 只关栈顶最上层，底层抽屉与表单输入原样保留；下层对话框的键盘监听直接忽略。`Escape` 仍然避让 `.terminal--writable`（`event.target` 或 `document.activeElement` 在可写终端内时绝不拦截）；栈顶响应 `Escape` 时 `stopPropagation` + `stopImmediatePropagation`。关闭 / 卸载时出栈并把焦点还给打开前的元素（`previous.isConnected !== false` 才恢复）。 |
| `Tab` / `Shift+Tab` 焦点环 | 仅栈顶对话框拦截：在当前对话框容器内按 `FOCUSABLE` 查询可聚焦元素，无元素则聚焦对话框自身并 `preventDefault`；正向 `Tab` 在最后一个元素（或焦点不在容器内）时环绕到第一个，`Shift+Tab` 在第一个元素（或容器本身 / 容器外）时环绕到最后一个。焦点不再逃逸到遮罩背后的主页面。 |
| `dirty?: boolean`（`ModalDialog` / `Drawer`） | 默认 `false`。`dirty === true` 时，`Escape`、点击遮罩（`.modal-backdrop` / `.drawer-backdrop`）、点击关闭图标（`关闭` / `关闭抽屉`）都不直接调用 `onClose`，而是在页头下方渲染固定条 `.dialog-dirty-guard`（`role="alert"`）：「表单有未保存的改动」+ `继续编辑`（收起提示并恢复对话框内焦点）+ `放弃更改并关闭`（`.button--danger.button--sm`，确认后才调用 `onClose`）。确认条展开时焦点落到「继续编辑」；再次 `Escape` 等同「继续编辑」。`open` 关闭或 `dirty` 变为 `false` 时自动清除提示态。 |
| `<ToastHost />` / `pushToast` / `dismissToast` / `clearToasts` | 非侵入式操作回执轨：`ToastKind = "ok" | "info" | "warning"`，`pushToast({ kind?, text, durationMs? })` 返回 id。`ToastHost` 常驻 `.sr-only` `aria-live="polite"` 播报区（取最新一条文本 + 不可见序号「（通知 N）」，连续两条相同文案也产生 DOM 变化、读屏能重播，中间条不跳过，见 #71）；有活跃回执时渲染 `.toast-rail`（`role="region" aria-label="操作通知"`），每条 `.toast` 含状态方刻度 `.tick`（`tick--ok` / `tick--readonly` / `tick--pending`）、`.toast__text` 与 `aria-label="关闭通知"` 的关闭按钮。默认 `3200ms` 自动收起；鼠标悬停或键盘焦点位于通知内时暂停倒计时，离开后按剩余时间继续。不抢焦点、**不写 `localStorage`**、零新增依赖。App 已登录工作台外壳末尾挂载 `<ToastHost />`。`prefers-reduced-motion: reduce` 下无位移动画。 |
| `<SkeletonRows rows? label? />` | 账本 / 列表加载骨架：`.skeleton-rows`（`role="status"` `aria-busy="true"` `aria-label={label}`）内若干 `.skeleton-line` 脉动线条（行数默认 3），`prefers-reduced-motion: reduce` 下停成静态线条。 |
| `.badge--interactive` | 可点击的状态徽标（如顶栏「只读恢复模式」）：保留 `.badge` 外观并补上按钮语义（`aria-haspopup="dialog"`），hover 改变边框 / 文字色；`prefers-reduced-motion` 下无过渡。 |
| 只读恢复模式诊断与激活舱（`App.tsx`） | `readOnly === true` 时顶栏徽标为 `<button type="button" className="badge badge--warning badge--interactive">`（保留 `<IconLock size={12} />` 与可见文字「只读恢复模式」）。点击打开 `ModalDialog`（标题「只读恢复模式与实例状态」）：鸭子类型可选调用 `client.health?.()` 并用 `<Facts>` 展示 `状态 / 模式 / 安装 ID / Schema 版本 / 服务版本 / 存储故障`（客户端未实现时静默省略，失败时 `Alert` 提示）；说明恢复副本默认只读以防误写、退出只读模式记入审计日志；`<CheckField label="我已核对恢复副本状态，确认退出恢复只读模式">` + `<Field label="确认依据">`（`InfoTip` 说明）。`client.activateInstallation?.(reason)` 已实现时，勾选且填写依据后才可点「激活为可写模式」，成功后 `setReadOnly(false)`、关闭弹窗并 `pushToast({ kind: "ok", text: "已退出恢复只读模式，实例已切换为可写" })`；未实现时禁用提交并提示当前客户端未接入激活接口。`client.ts` 不改，一律能力守卫。 |
| 顶栏会话控件紧凑胶囊（`SessionControls.tsx`） | `.session-controls__actions` 收拢为与 `.theme-switch` 视觉高度对齐的胶囊工具组（2px 内边距 + 2px 间距 + 圆角 4px）；按钮可见文字包在 `.session-controls__label` 并带 `title`，可访问名称不变（「生成配对凭据」「设置登录口令」/「管理口令（已启用）」「退出本端」）。三个按钮显式带同名 `aria-label`、标签 span 带 `aria-hidden="true"`（同 `ThemeSwitcher` 做法），保证 `@media (max-width: 1220px)` 隐藏文字后窄屏仍在无障碍树里有名称。`@media (max-width: 1220px)` 下隐藏 `.session-controls__label` 只留图标按钮，`<= 768px` 仍保持 44px 触控高度；挂载时不写 `localStorage`。 |
| 命令面板属于模态栈顶层（`CommandPalette.tsx`，#71） | ⌘K 命令面板保留自绘的 `.cmdk-backdrop` → `.cmdk`（`role="dialog" aria-modal="true" aria-label="命令面板"`）/ `.cmdk__input` / `.cmdk__list`（`role="listbox"`）/ `.cmdk__item`（`role="option"`）结构与类名，但焦点与键盘走 `controls.tsx` 导出的 `useDialogFocus`：与 `ModalDialog` / `Drawer` 同入 `dialogStack`。打开即初始聚焦搜索框；`Tab` / `Shift+Tab` 在面板内可聚焦元素间首尾循环，焦点不逃逸到遮罩背后的页面；`Escape` 只由栈顶处理（可写终端避让一致），面板内的 `ArrowUp/Down`、`Enter` 与 IME `isComposing` 保护不变；关闭 / 卸载时把焦点还给打开前的元素。`App.tsx` 的全局 ⌘K / Ctrl+K 与 `?` 一样先判 `anyModalOpen()`（已存在任何 `[role="dialog"][aria-modal="true"]` 时不再叠开面板）。 |
| 跳到主内容 skip link（`App.tsx`，#71 / P2-10） | 已登录外壳 `.app-shell` 的最前一个元素是 `<a className="skip-link" href="#workspace-content">跳到主内容</a>`，指向 `<main id="workspace-content" tabIndex={-1}>`。`styles.css` 未在 #71 文件边界内，样式以内联 `style` 按 focus 状态切换：未聚焦时移出视口（视觉隐藏、键盘与读屏仍可达），键盘聚焦时浮到左上角（`position: fixed`、`--surface-card` 底、`--fact-action` 边）。激活（点击 / 回车）`preventDefault` 不改地址栏 hash，直接把焦点交给 `main`。 |
| `SyncModeBadge` 的 `role="status"`（`App.tsx`，#71 / P2-09） | 顶栏同步刻度（实时 / 轮询 / 重连中）是 `<span className="badge" role="status" data-sync-mode=…>`：`role="status"` 隐含 `aria-live="polite"`，从「实时」掉到「重连中 / 轮询」时读屏会播报；`.tick` 色块仍 `aria-hidden`。只读恢复模式徽标仍不是 `role="status"`。 |

## 11. 统一编排台与常驻终端舱（#70）

| 类 / 组件 / 行为 | 约定 |
| --- | --- |
| 任务行态势胶囊（`.badge--situation`） | 在服务端状态 `.badge`（`taskStateLabel`，不改写状态文案）旁并列显示真实正交的执行态势：`N 执行中`（`.badge` 内嵌 `.tick--ok`）、`分工 M/K 已过`、`必需验收 N 项`、`N 待解阻塞`（`.badge--danger`，只统计收件箱里 `session.task_id` 精确绑定到本任务且 `pending === true` 的阻塞，未绑定会话的阻塞不归给任何任务）。不派生伪状态、零 Emoji。 |
| 态势筛选芯片（`role="group" aria-label="态势筛选"`） | 「全部 / 有阻塞 / 执行中 / 待复核」四个 `.chip` 按钮，`aria-pressed` 标当前项；与既有状态筛选可叠加。`待复核` = 存在 `review_state !== "passed"` 的必需分工。 |
| 全宽编排模式（`.master-detail--collapsed`） | 页头「收起任务列表 / 展开任务列表」按钮（`aria-expanded`）只在内存保存状态，不写 `localStorage`；收起后左列隐藏、`.master-detail` 变单列 `minmax(0, 1fr)`，工作台顶部渲染 `.dock-quickswitch` + `<select aria-label="快速切换任务">`（选项为当前全部可见任务，`onChange` 即选中）。展开 / 收起不改变「管理工作台」「详情与终端」与整行选中语义。 |
| 验收项概览胶囊（`.acceptance-capsule`） | 任务详情与工作台顶部显示 `必需验收 M/K 已满足`：K = 任务的必需验收项数，M = 验收视图（`client.acceptanceReview`，能力守卫 + 失败降级）里这些项的已满足数；读不到验收视图时只显示 `必需验收 K 项`。 |
| 可行动阻塞（`BlockerList` 的 `actions`） | `<BlockerList blockers actions? />` 按阻塞码返回 `BlockerAction[]`（`{ label, onClick, hint? }`）；默认无动作。只映射真实存在的码：`NODE_IDENTITY_UNVERIFIED` → 发起节点观测；`BINDING_NOT_CONFIRMED` / `BINDING_REQUIRED` → 补绑或确认仓库；`BOT_DISABLED` → 启用该 Bot（旁带 `InfoTip` 说明只影响未来派发）；`PREFLIGHT_UNUSABLE` → 重新生成预检；`MISSING_REPO_CANDIDATE` → 装配候选版本清单；`MISSING_EVIDENCE` / `EVIDENCE_STALE` / `EVIDENCE_FAILED` / `EVIDENCE_UNVERIFIED` → 登记验收证据；`EVIDENCE_CONFLICT` → 去裁决冲突（聚焦冲突区）；`ASSIGNMENT_DELIVERY_NOT_CONFIRMED` → 去复核交付（切回分工推进页签）。未知码不给动作。动作按钮样式：`.blockers__actions` / `.blockers__action`。 |
| 修订提示横幅（`.revision-banner`） | `role="status"`，文案「服务端状态已更新 ·」+ 按钮「刷新最新状态」。工作台与分工面板订阅 `useBusinessEvents`（工作台：`task.` / `assignment.` / `delivery.` / `candidate` / `evidence`；分工：`run.` / `assignment.`；终端舱：`fact.` / `block.` / `terminal.` / `run.`）：没有打开的 `[role="dialog"][aria-modal="true"]` 时静默刷新；有抽屉 / 对话框开着时不覆盖草稿，只亮横幅，由人点击才刷新并收起。底色 `--fact-pending-soft` + 边框 `--fact-pending`。 |
| 常驻终端舱分隔条（`.dock-gutter`） | 右侧分屏：`role="separator" aria-orientation="vertical" aria-label="调整终端宽度" aria-valuemin={32} aria-valuemax={65} aria-valuenow={pct} tabIndex={0}`，`pointerdown` + `pointermove` 实时改列宽、`pointerup` 提交并写 `localStorage("luwu.dock.rightPct")`；键盘 `ArrowLeft/Right` 步进 2%、`Home/End` 到边界。底部停靠：`aria-orientation="horizontal" aria-label="调整终端高度"`，240–680px，`ArrowUp/Down` 步进 24px，写 `localStorage("luwu.dock.bottomPx")`。localStorage 读写全包 `try/catch`。折叠终端与专注全屏不渲染分隔条。`.dock-gutter--vertical` `cursor: col-resize`、`--horizontal` `row-resize`，`:hover` / `:focus-visible` 用 `--fact-action`；`prefers-reduced-motion` 下无过渡。 |
| 尺寸变化后的 xterm 适配（`refitKey`） | `TerminalPane` 的可选 prop `refitKey?: number`：变化时只 `fitRef.current?.fit()` 一次；**绝不**通过改 `key` 重挂面板（会断开 WebSocket 与 epoch）。`TerminalDock` 在尺寸提交（拖拽结束 / 键盘步进）后递增它。 |
| 富状态会话标签 | `siblings.length > 1` 的切换芯片里，会话名旁加 `<span className="tick tick--…" aria-hidden="true" />`（`tickOf("process", item.facts.process)`）与已有的 `pending_blocks` 徽标。 |
| 只读终端接管引导 | `TerminalPane` 的 `Notice` 支持可选 `action?: { label: string; run: () => void }`：只读时 `onData` 被拒的通知带「立即接管输入」按钮（`.terminal__notice` 内 `.terminal__notice-action`），点击才调用 `takeControl(false)`，`busy` 或 `writable` 时禁用；**绝不自动接管**。可写态且存在 `expiresAt` 时，`terminal__mode` 旁显示「输入权 HH:mm 到期」（`.terminal__expiry`，等宽数字）。 |
| 分隔条 `role="separator"` 的免拖拽替代与 24px 命中区（`DockGutterButtons`，#73） | 两根 `role="separator"`（`aria-orientation="vertical"` 宽度 / `"horizontal"` 高度，`aria-valuemin / aria-valuemax / aria-valuenow` 随比例同步）内各渲染一对 `button.terminal__button.terminal__button--view`：「收窄 / 放宽」，`aria-label` 原样包含可见文字并带方向（如「收窄终端宽度（分隔条右移）」），单击步进与键盘方向键完全一致（宽度 ±2%、高度 ±24px），同样夹范围、写 `localStorage`、递增 `refitKey`；按钮 `stopPropagation` 吃掉 `pointerdown` / `click`，点按钮不会启动拖拽。命中区 24px（WCAG 2.2 · 2.5.8）：`.dock-gutter--vertical / --horizontal` 透明内边距 + 负外边距把版面占位收回 10px，`background-clip: content-box` 让视觉仍是 10px 细条（hover / focus-visible 用 `background-color` 变色，不用 `background` 简写以免重置 `background-clip`）。 |
| 终端读屏镜像区（`TerminalPane`，#73） | xterm 以 `screenReaderMode: true` 创建；旁挂 `.sr-only` 镜像区 `<div role="log" aria-live="polite" aria-atomic="false" aria-label="终端最近输出">`，经 `stripAnsiText` 去掉 CSI / OSC 等转义后只保留最近 20 行（2000 字符上限），在 `onScreen` / `onOutput` 用 `TextDecoder({ stream: true })` 流式解码字节**副本**，不触碰写入 xterm 的字节本体；换会话 / 重连清空。`.xterm-helper-textarea` 的 `aria-label` 写成「终端会话 <名称>，只读 / 可写」。可写终端内按键仍归终端程序（`Escape` 避让不变）。 |
