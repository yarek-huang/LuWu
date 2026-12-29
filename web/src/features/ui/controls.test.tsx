// 通用控件用例：#48 新增的模态框 / 抽屉 / 确认框 / 分段页签 / 主题三态，
// 以及内联 SVG 图标的无障碍默认值。全部走 jsdom（无真实布局），
// 不用 <dialog>.showModal —— 组件用条件渲染 + role="dialog"。

import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";

import {
  BlockResolveDialog,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  EntityChip,
  Field,
  InfoTip,
  ModalDialog,
  RESOLVE_REASON_CHIPS,
  SegmentedTabs,
  SkeletonRows,
  TextInput,
  ThemeSwitcher,
  ToastHost,
  clearToasts,
  dismissToast,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  pushToast,
  useTheme,
  type ThemeMode,
} from "./controls";
import { IconInbox, IconInfo, IconX } from "./icons";

afterEach(() => {
  act(() => {
    clearToasts();
  });
  vi.useRealTimers();
  delete document.documentElement.dataset.theme;
  window.localStorage.clear();
  vi.restoreAllMocks();
});

/** withNavigatorClipboard 临时替换 navigator.clipboard，结束后还原。 */
function withNavigatorClipboard<T>(value: unknown, run: () => T): T {
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { value, configurable: true });
  try {
    return run();
  } finally {
    if (original) Object.defineProperty(navigator, "clipboard", original);
    else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
  }
}

function ModalHarness(props: { onClose?: () => void }): JSX.Element {
  const [open, setOpen] = useState(false);
  return (
    <div>
      <button type="button" onClick={() => setOpen(true)}>
        打开
      </button>
      <ModalDialog
        open={open}
        title="解除阻塞"
        subtitle="说明为什么不阻塞了"
        onClose={() => {
          props.onClose?.();
          setOpen(false);
        }}
        footer={
          <button type="button" className="button button--primary">
            确认解除
          </button>
        }
      >
        <label className="field">
          <span className="field__label">原因</span>
          <input aria-label="原因输入" className="input" />
        </label>
      </ModalDialog>
    </div>
  );
}

describe("ModalDialog", () => {
  it("关闭时不渲染；打开后是带名称的 modal dialog，并聚焦首个表单控件", () => {
    render(<ModalHarness />);
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "打开" }));
    const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(within(dialog).getByText("说明为什么不阻塞了")).toBeTruthy();
    // 首个表单控件（不是关闭按钮）先拿到焦点。
    expect(document.activeElement).toBe(within(dialog).getByLabelText("原因输入"));
    expect(within(dialog).getByRole("button", { name: "确认解除" })).toBeTruthy();
  });

  it("Escape 关闭；关闭后把焦点还给打开前的元素", () => {
    const onClose = vi.fn();
    render(<ModalHarness onClose={onClose} />);
    const trigger = screen.getByRole("button", { name: "打开" });
    trigger.focus();
    fireEvent.click(trigger);
    expect(screen.getByRole("dialog", { name: "解除阻塞" })).toBeTruthy();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("关闭按钮与遮罩点击都会关闭", () => {
    const onClose = vi.fn();
    const view = render(<ModalHarness onClose={onClose} />);
    fireEvent.click(screen.getByRole("button", { name: "打开" }));
    fireEvent.click(screen.getByRole("button", { name: "关闭" }));
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "打开" }));
    const backdrop = view.container.querySelector(".modal-backdrop") as HTMLElement;
    fireEvent.mouseDown(backdrop);
    expect(onClose).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("danger 变体带 modal--danger 类；打开中按其他键不关闭", () => {
    function Danger(): JSX.Element {
      const [open, setOpen] = useState(true);
      return (
        <ModalDialog open={open} title="危险操作" danger onClose={() => setOpen(false)}>
          <p>确认内容</p>
        </ModalDialog>
      );
    }
    const view = render(<Danger />);
    expect(view.container.querySelector(".modal--danger")).toBeTruthy();
    fireEvent.keyDown(document, { key: "Enter" });
    expect(screen.getByRole("dialog", { name: "危险操作" })).toBeTruthy();
  });
});

describe("Drawer", () => {
  it("右侧抽屉是 modal dialog，支持 md/lg 宽度与 Escape 关闭", () => {
    const onClose = vi.fn();
    const { rerender } = render(
      <Drawer open title="任务详情" subtitle="右侧抽屉" onClose={onClose} footer={<span>页脚</span>}>
        <p>抽屉正文</p>
      </Drawer>,
    );
    const dialog = screen.getByRole("dialog", { name: "任务详情" });
    expect(dialog.className).toContain("drawer--md");
    expect(within(dialog).getByText("抽屉正文")).toBeTruthy();
    expect(within(dialog).getByText("页脚")).toBeTruthy();

    rerender(
      <Drawer open width="lg" title="任务详情" onClose={onClose}>
        <p>抽屉正文</p>
      </Drawer>,
    );
    expect(screen.getByRole("dialog", { name: "任务详情" }).className).toContain("drawer--lg");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    rerender(
      <Drawer open={false} title="任务详情" onClose={onClose}>
        <p>抽屉正文</p>
      </Drawer>,
    );
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

describe("ConfirmDialog", () => {
  it("描述在正文、确认/取消按钮在页脚；busy 时两个按钮都不可点且 Escape 不关闭", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    const { rerender } = render(
      <ConfirmDialog
        open
        title="清除口令"
        description="清除后只能用一次性凭据登录。"
        confirmLabel="确认清除"
        danger
        onConfirm={onConfirm}
        onCancel={onCancel}
      >
        <p>附加说明</p>
      </ConfirmDialog>,
    );
    const dialog = screen.getByRole("dialog", { name: "清除口令" });
    expect(within(dialog).getByText("清除后只能用一次性凭据登录。")).toBeTruthy();
    expect(within(dialog).getByText("附加说明")).toBeTruthy();
    const confirm = within(dialog).getByRole("button", { name: "确认清除" });
    expect(confirm.className).toContain("button--danger");

    fireEvent.click(confirm);
    expect(onConfirm).toHaveBeenCalledTimes(1);
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    expect(onCancel).toHaveBeenCalledTimes(1);

    rerender(
      <ConfirmDialog
        open
        busy
        title="清除口令"
        description="清除后只能用一次性凭据登录。"
        confirmLabel="确认清除"
        onConfirm={onConfirm}
        onCancel={onCancel}
      />,
    );
    const busyConfirm = screen.getByRole("button", { name: "确认清除" }) as HTMLButtonElement;
    const busyCancel = screen.getByRole("button", { name: "取消" }) as HTMLButtonElement;
    expect(busyConfirm.disabled).toBe(true);
    expect(busyCancel.disabled).toBe(true);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onCancel).toHaveBeenCalledTimes(1);

    rerender(
      <ConfirmDialog
        open
        disabled
        title="清除口令"
        description="清除后只能用一次性凭据登录。"
        confirmLabel="确认清除"
        cancelLabel="先不"
        onConfirm={onConfirm}
        onCancel={onCancel}
      />,
    );
    expect((screen.getByRole("button", { name: "确认清除" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByRole("button", { name: "先不" })).toBeTruthy();
  });
});

describe("SegmentedTabs", () => {
  it("三个互斥分段：aria-pressed 标出当前项，带计数，点击回调新值", () => {
    const onChange = vi.fn();
    function TabsHarness(): JSX.Element {
      const [value, setValue] = useState<"all" | "pending" | "resolved">("all");
      return (
        <SegmentedTabs
          label="阻塞状态"
          value={value}
          options={[
            { value: "all", label: "全部", count: 5 },
            { value: "pending", label: "待处理", count: 2 },
            { value: "resolved", label: "已解除" },
          ]}
          onChange={(next) => {
            onChange(next);
            setValue(next);
          }}
        />
      );
    }
    render(<TabsHarness />);
    const group = screen.getByRole("group", { name: "阻塞状态" });
    const all = within(group).getByRole("button", { name: /全部/ });
    const pending = within(group).getByRole("button", { name: /待处理/ });
    expect(all.getAttribute("aria-pressed")).toBe("true");
    expect(pending.getAttribute("aria-pressed")).toBe("false");
    expect(all.textContent).toContain("5");

    fireEvent.click(pending);
    expect(onChange).toHaveBeenCalledWith("pending");
    expect(pending.getAttribute("aria-pressed")).toBe("true");
    expect(all.getAttribute("aria-pressed")).toBe("false");
  });
});

function ThemeProbe(): JSX.Element {
  const theme = useTheme();
  return (
    <div>
      <span data-testid="mode">{theme.mode}</span>
      <span data-testid="resolved">{theme.resolved}</span>
      <button type="button" onClick={() => theme.setMode("light")}>
        选亮色
      </button>
      <button type="button" onClick={() => theme.setMode("dark")}>
        选暗色
      </button>
      <button type="button" onClick={() => theme.setMode("system")}>
        选跟随系统
      </button>
    </div>
  );
}

describe("useTheme", () => {
  it("默认跟随系统：移除 data-theme；切换亮/暗写入 data-theme 与 localStorage", () => {
    render(<ThemeProbe />);
    expect(screen.getByTestId("mode").textContent).toBe("system");
    expect(document.documentElement.dataset.theme).toBeUndefined();

    fireEvent.click(screen.getByRole("button", { name: "选暗色" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(window.localStorage.getItem("luwu.theme")).toBe("dark");
    expect(screen.getByTestId("mode").textContent).toBe("dark");

    fireEvent.click(screen.getByRole("button", { name: "选亮色" }));
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(window.localStorage.getItem("luwu.theme")).toBe("light");

    fireEvent.click(screen.getByRole("button", { name: "选跟随系统" }));
    expect(document.documentElement.dataset.theme).toBeUndefined();
    expect(window.localStorage.getItem("luwu.theme")).toBe("system");
  });

  it("刷新后从 localStorage 恢复已选主题", () => {
    window.localStorage.setItem("luwu.theme", "dark");
    render(<ThemeProbe />);
    expect(screen.getByTestId("mode").textContent).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("localStorage 抛出时照常工作，退回跟随系统", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("storage disabled");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("storage disabled");
    });
    render(<ThemeProbe />);
    expect(screen.getByTestId("mode").textContent).toBe("system");
    fireEvent.click(screen.getByRole("button", { name: "选暗色" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("system 模式会按 prefers-color-scheme 监听变化更新 resolved", () => {
    let matches = false;
    const holder: { onChange?: () => void } = {};
    const media = {
      get matches() {
        return matches;
      },
      addEventListener: (_type: string, cb: () => void) => {
        holder.onChange = cb;
      },
      removeEventListener: () => undefined,
    } as unknown as MediaQueryList;
    const original = window.matchMedia;
    Object.defineProperty(window, "matchMedia", { value: () => media, configurable: true });
    try {
      render(<ThemeProbe />);
      expect(screen.getByTestId("resolved").textContent).toBe("light");
      matches = true;
      act(() => holder.onChange?.());
      expect(screen.getByTestId("resolved").textContent).toBe("dark");
      expect(document.documentElement.dataset.theme).toBeUndefined();
    } finally {
      Object.defineProperty(window, "matchMedia", { value: original, configurable: true });
    }
  });
});

describe("ThemeSwitcher", () => {
  it("三个主题按钮带 aria-pressed 与精确可访问名称", () => {
    const onChange = vi.fn();
    render(<ThemeSwitcher mode="system" onChange={onChange} />);
    expect(screen.getByRole("button", { name: "亮色" }).getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByRole("button", { name: "暗色" }).getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByRole("button", { name: "跟随系统" }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "暗色" }));
    expect(onChange).toHaveBeenCalledWith("dark");
    const modes: ThemeMode[] = ["light", "dark", "system"];
    expect(modes).toHaveLength(3);
  });
});

describe("内联图标", () => {
  it("默认对读屏隐藏且 focusable=false；传 label 时成为 role=img", () => {
    const { container } = render(
      <div>
        <IconInbox data-testid="plain" />
        <IconX data-testid="labeled" label="关闭" size={20} />
        <IconInbox data-testid="styled" className="extra" />
      </div>,
    );
    const plain = screen.getByTestId("plain");
    expect(plain.getAttribute("aria-hidden")).toBe("true");
    expect(plain.getAttribute("focusable")).toBe("false");
    expect(plain.getAttribute("role")).toBeNull();
    expect(plain.getAttribute("stroke-width")).toBe("1.5");
    expect(plain.getAttribute("viewBox")).toBe("0 0 24 24");

    const labeled = screen.getByRole("img", { name: "关闭" });
    expect(labeled.getAttribute("aria-hidden")).toBeNull();
    expect(labeled.getAttribute("width")).toBe("20");
    expect(labeled.getAttribute("height")).toBe("20");

    const styled = container.querySelector("svg.extra");
    expect(styled).toBeTruthy();
    expect(container.querySelectorAll("a[href], img[src]").length).toBe(0);
  });
});


describe("CopyButton", () => {
  function withClipboard<T>(value: unknown, run: () => T): T {
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { value, configurable: true });
    try {
      return run();
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
    }
  }

  it("点击把文本写入剪贴板，进入 1.5s 已复制态，aria-label 保持稳定、盒模型不变", () => {
    const writeText = vi.fn(async () => undefined);
    vi.useFakeTimers();
    try {
      withClipboard({ writeText }, () => {
        render(<CopyButton value="proj-1" label="复制 控制面 ID" />);
        const button = screen.getByRole("button", { name: "复制 控制面 ID" });
        expect(button.className).toBe("copy-btn");
        expect(button.getAttribute("title")).toBe("复制 控制面 ID");

        fireEvent.click(button);
        expect(writeText).toHaveBeenCalledWith("proj-1");
        expect(button.className).toContain("copy-btn--copied");
        expect(button.getAttribute("title")).toBe("已复制");
        // 可访问名称不变，图标换成对勾。
        expect(screen.getByRole("button", { name: "复制 控制面 ID" })).toBe(button);
        expect(button.querySelector("svg")).toBeTruthy();

        act(() => {
          vi.advanceTimersByTime(1600);
        });
        expect(button.className).toBe("copy-btn");
        expect(button.getAttribute("title")).toBe("复制 控制面 ID");
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("剪贴板缺失时点击照常给出视觉确认、不抛错", () => {
    withClipboard(undefined, () => {
      render(<CopyButton value="abc" />);
      const button = screen.getByRole("button", { name: "复制" });
      expect(() => fireEvent.click(button)).not.toThrow();
      expect(button.className).toContain("copy-btn--copied");
    });
  });
});

describe("EntityChip", () => {
  it("展示种类、可读名称与缩短的等宽 ID，完整 ID 放在 title", () => {
    render(<EntityChip kind="task" id="task-1234567890abc" name="跨模块任务" />);
    expect(screen.getByText("跨模块任务")).toBeTruthy();
    expect(screen.getByText("任务")).toBeTruthy();
    const short = screen.getByText("task-123");
    expect(short.getAttribute("title")).toBe("task-1234567890abc");
    expect(document.querySelector("button")).toBeNull();
  });

  it("名称与 ID 相同或缺失时不重复显示名称", () => {
    render(<EntityChip kind="node" id="node-1" name="node-1" />);
    expect(screen.getAllByText("node-1").length).toBe(1);
  });

  it("传 onPeek 时主体是按钮；copyable 时复制按钮并列渲染，不出现嵌套 button", () => {
    const onPeek = vi.fn();
    const { container } = render(
      <EntityChip kind="node" id="node-1" name="本机节点" onPeek={onPeek} copyable />,
    );
    const chip = screen
      .getAllByRole("button", { name: /本机节点/ })
      .find((button) => button.className.includes("entity-chip")) as HTMLButtonElement;
    expect(chip.className).toContain("entity-chip--interactive");
    fireEvent.click(chip);
    expect(onPeek).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("button", { name: "复制 本机节点 ID" })).toBeTruthy();
    expect(container.querySelectorAll("button button").length).toBe(0);
    expect(container.querySelectorAll(".entity-chip-group > button").length).toBe(2);
  });
});

describe("BlockResolveDialog", () => {
  it("默认预填第一条快捷原因，快捷芯片填入输入框，确认把原因交给 onConfirm", () => {
    const onConfirm = vi.fn();
    const onClose = vi.fn();
    render(
      <BlockResolveDialog
        open
        subtitle="agent_permission · 值班终端"
        detail="等待权限确认"
        onClose={onClose}
        onConfirm={onConfirm}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
    expect(within(dialog).getByText("等待权限确认")).toBeTruthy();
    expect(within(dialog).getByText("agent_permission · 值班终端")).toBeTruthy();
    const reason = within(dialog).getByLabelText("解除阻塞原因") as HTMLInputElement;
    expect(reason.value).toBe(RESOLVE_REASON_CHIPS[0]);
    expect(
      within(dialog).getByRole("button", { name: "已在终端里确认" }).getAttribute("aria-pressed"),
    ).toBe("true");

    fireEvent.click(within(dialog).getByRole("button", { name: "已补充权限" }));
    expect(reason.value).toBe("已补充权限");
    expect(within(dialog).getByRole("button", { name: "已补充权限" }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(within(dialog).getByRole("button", { name: "确认解除" }));
    expect(onConfirm).toHaveBeenCalledWith("已补充权限");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("原因清空时确认不可点；取消关闭；busy 时禁用并显示错误", () => {
    const onConfirm = vi.fn();
    const onClose = vi.fn();
    const { rerender } = render(
      <BlockResolveDialog open onClose={onClose} onConfirm={onConfirm} />,
    );
    const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
    fireEvent.change(within(dialog).getByLabelText("解除阻塞原因"), { target: { value: "   " } });
    expect((within(dialog).getByRole("button", { name: "确认解除" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);

    rerender(
      <BlockResolveDialog
        open
        busy
        error="服务端暂时不可用（INTERNAL）"
        onClose={onClose}
        onConfirm={onConfirm}
      />,
    );
    expect(screen.getByRole("alert").textContent).toContain("服务端暂时不可用（INTERNAL）");
    expect((screen.getByRole("button", { name: "确认解除" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "取消" }) as HTMLButtonElement).disabled).toBe(true);

    rerender(<BlockResolveDialog open={false} onClose={onClose} onConfirm={onConfirm} />);
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

describe("整行可点列表原语", () => {
  it("点行触发选中；点行内按钮只触发按钮自己的动作", () => {
    const onSelect = vi.fn();
    const onAction = vi.fn();
    render(
      <ul className="rows">
        <li
          data-testid="row"
          data-selectable-row="true"
          tabIndex={0}
          onClick={(ev) => handleSelectableRowClick(ev, onSelect)}
        >
          <span>行内容</span>
          <button type="button" onClick={onAction}>
            行内小按钮
          </button>
        </li>
      </ul>,
    );
    fireEvent.click(screen.getByText("行内容"));
    expect(onSelect).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "行内小按钮" }));
    expect(onAction).toHaveBeenCalledTimes(1);
    expect(onSelect).toHaveBeenCalledTimes(1);
  });

  it("Enter 与 Space 选中当前行；ArrowDown / ArrowUp 移动焦点并触发下一行选中", () => {
    const selected: string[] = [];
    function List(): JSX.Element {
      const [current, setCurrent] = useState<string | null>(null);
      return (
        <ul className="rows" aria-label="可选行列表">
          {["row-a", "row-b", "row-c"].map((id) => (
            <li
              key={id}
              role="option"
              aria-selected={current === id}
              tabIndex={0}
              data-selectable-row="true"
              className={`row row--selectable${current === id ? " row--selected" : ""}`}
              onClick={(ev) =>
                handleSelectableRowClick(ev, () => {
                  selected.push(id);
                  setCurrent(id);
                })
              }
              onKeyDown={(ev) =>
                handleSelectableRowKeyDown(ev, () => {
                  selected.push(id);
                  setCurrent(id);
                })
              }
            >
              行 {id}
            </li>
          ))}
        </ul>
      );
    }
    render(<List />);
    const rows = screen.getAllByRole("option");
    const rowA = rows[0] as HTMLElement;
    const rowB = rows[1] as HTMLElement;
    const rowC = rows[2] as HTMLElement;

    rowA.focus();
    expect(fireEvent.keyDown(rowA, { key: "Enter" })).toBe(false);
    expect(rowA.getAttribute("aria-selected")).toBe("true");

    expect(fireEvent.keyDown(rowA, { key: " " })).toBe(false);
    expect(selected.filter((id) => id === "row-a").length).toBe(2);

    fireEvent.keyDown(rowA, { key: "ArrowDown" });
    expect(document.activeElement).toBe(rowB);
    expect(rowB.getAttribute("aria-selected")).toBe("true");
    expect(rowB.className).toContain("row--selected");

    fireEvent.keyDown(rowB, { key: "ArrowDown" });
    expect(document.activeElement).toBe(rowC);
    expect(rowC.getAttribute("aria-selected")).toBe("true");

    // 已经是最后一行：ArrowDown 不越界，也不改变选中。
    fireEvent.keyDown(rowC, { key: "ArrowDown" });
    expect(rowC.getAttribute("aria-selected")).toBe("true");

    fireEvent.keyDown(rowC, { key: "ArrowUp" });
    expect(document.activeElement).toBe(rowB);
  });
});

describe("InfoTip 全局帮助浮层（#56）", () => {
  it("点击 ⓘ 展开浮层并展示摘要、约束与示例；示例旁复制按钮写入剪贴板", () => {
    const writeText = vi.fn(async () => undefined);
    withNavigatorClipboard({ writeText }, () => {
      render(
        <InfoTip
          label="项目名"
          info={{
            summary: "项目的显示名称。",
            constraints: ["不能为空", "最长 64 个字符"],
            examples: [
              { label: "英文", value: "UAV Platform" },
              { label: "中文", value: "LuWu 控制面" },
            ],
          }}
        />,
      );
      const trigger = screen.getByRole("button", { name: "项目名填写说明" });
      expect(trigger.className).toContain("info-tip__trigger");
      expect(trigger.getAttribute("aria-expanded")).toBe("false");
      expect(trigger.getAttribute("title")).toBe("查看「项目名」填写说明");
      expect(trigger.getAttribute("aria-controls")).toBeNull();
      expect(screen.queryByRole("region", { name: "项目名填写说明" })).toBeNull();
      // 浮层挂在 document.body 的 Portal 里，不嵌在字段标签中。
      expect(document.querySelector(".info-tip__popover")).toBeNull();

      fireEvent.click(trigger);
      expect(trigger.getAttribute("aria-expanded")).toBe("true");
      const popover = screen.getByRole("region", { name: "项目名填写说明" });
      expect(popover.className).toContain("info-tip__popover");
      expect(popover.parentElement).toBe(document.body);
      expect(trigger.getAttribute("aria-controls")).toBe(popover.id);
      expect(within(popover).getByText("项目的显示名称。")).toBeTruthy();
      expect(within(popover).getByText("不能为空")).toBeTruthy();
      expect(within(popover).getByText("最长 64 个字符")).toBeTruthy();
      expect(within(popover).getByText("UAV Platform")).toBeTruthy();
      expect(within(popover).getByText("LuWu 控制面")).toBeTruthy();

      fireEvent.click(within(popover).getByRole("button", { name: "复制示例 英文 UAV Platform" }));
      expect(writeText).toHaveBeenCalledWith("UAV Platform");
      // 复制按钮的点击不会冒泡成「点外部关闭」，浮层仍在。
      expect(screen.getByRole("region", { name: "项目名填写说明" })).toBeTruthy();

      // 再点触发按钮收起。
      fireEvent.click(trigger);
      expect(screen.queryByRole("region", { name: "项目名填写说明" })).toBeNull();
      expect(trigger.getAttribute("aria-expanded")).toBe("false");
    });
  });

  it("打开后焦点进入浮层内首个复制按钮（Portal 在 body 末尾也能顺着 Tab 到），Escape 还给 ⓘ", () => {
    render(
      <InfoTip
        label="项目名"
        info={{ summary: "项目显示名。", examples: [{ label: "英文", value: "UAV Platform" }] }}
      />,
    );
    const trigger = screen.getByRole("button", { name: "项目名填写说明" });
    trigger.focus();
    fireEvent.click(trigger);
    const popover = screen.getByRole("region", { name: "项目名填写说明" });
    const copy = within(popover).getByRole("button", { name: "复制示例 英文 UAV Platform" });
    expect(document.activeElement).toBe(copy);

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "项目名填写说明" })).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("只有摘要的 InfoTip 打开后焦点落在浮层本身（可继续 Tab 或 Escape），关闭时焦点回到 ⓘ", () => {
    render(<InfoTip label="名称" info="只读字段的说明。" />);
    const trigger = screen.getByRole("button", { name: "名称填写说明" });
    trigger.focus();
    fireEvent.click(trigger);
    const popover = screen.getByRole("region", { name: "名称填写说明" });
    expect(popover.getAttribute("tabindex")).toBe("-1");
    expect(document.activeElement).toBe(popover);

    // 再点一次 ⓘ 收起，焦点仍回到触发按钮。
    fireEvent.click(trigger);
    expect(screen.queryByRole("region", { name: "名称填写说明" })).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("互斥单开：打开第二个 InfoTip 自动收起第一个；点外部区域关闭", () => {
    render(
      <div>
        <span data-testid="outside">外部区域</span>
        <InfoTip label="甲" info="甲说明" />
        <InfoTip label="乙" info={{ summary: "乙说明" }} />
      </div>,
    );
    fireEvent.click(screen.getByRole("button", { name: "甲填写说明" }));
    expect(screen.getByRole("region", { name: "甲填写说明" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "乙填写说明" }));
    expect(screen.queryByRole("region", { name: "甲填写说明" })).toBeNull();
    expect(screen.getByRole("region", { name: "乙填写说明" })).toBeTruthy();

    // 在浮层内部按下鼠标不关闭。
    fireEvent.mouseDown(screen.getByRole("region", { name: "乙填写说明" }));
    expect(screen.getByRole("region", { name: "乙填写说明" })).toBeTruthy();

    fireEvent.mouseDown(screen.getByTestId("outside"));
    expect(screen.queryByRole("region", { name: "乙填写说明" })).toBeNull();
    expect(screen.getByRole("button", { name: "乙填写说明" }).getAttribute("aria-expanded")).toBe("false");
  });

  it("在 Drawer 内打开 InfoTip：第一次 Escape 只关浮层并把焦点还给 ⓘ，第二次才关抽屉", () => {
    const onClose = vi.fn();
    render(
      <Drawer open title="节点详情" onClose={onClose}>
        <Field label="节点名" info="节点在列表里的显示名。">
          <TextInput />
        </Field>
      </Drawer>,
    );
    const trigger = screen.getByRole("button", { name: "节点名填写说明" });
    fireEvent.click(trigger);
    expect(screen.getByRole("region", { name: "节点名填写说明" })).toBeTruthy();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "节点名填写说明" })).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "节点详情" })).toBeTruthy();
    expect(document.activeElement).toBe(trigger);

    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("在 ModalDialog 内打开 InfoTip：第一次 Escape 只关浮层，第二次才关模态框", () => {
    const onClose = vi.fn();
    render(
      <ModalDialog open title="解除阻塞" onClose={onClose}>
        <Field label="原因" info={{ summary: "说明这件事为什么不阻塞了。" }}>
          <TextInput />
        </Field>
      </ModalDialog>,
    );
    fireEvent.click(screen.getByRole("button", { name: "原因填写说明" }));
    expect(screen.getByRole("region", { name: "原因填写说明" })).toBeTruthy();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "原因填写说明" })).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "解除阻塞" })).toBeTruthy();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("可写终端里的 Escape 仍归终端程序：不关浮层也不拦截按键", () => {
    render(
      <div>
        <InfoTip label="命令" info="说明文字" />
        <div className="terminal terminal--writable" tabIndex={-1} data-testid="term" />
      </div>,
    );
    fireEvent.click(screen.getByRole("button", { name: "命令填写说明" }));
    expect(screen.getByRole("region", { name: "命令填写说明" })).toBeTruthy();
    const term = screen.getByTestId("term");
    expect(fireEvent.keyDown(term, { key: "Escape" })).toBe(true);
    expect(screen.getByRole("region", { name: "命令填写说明" })).toBeTruthy();
  });
});

describe("Field / CheckField / TextInput（#56）", () => {
  it("带 info 的 Field：getByLabelText 命中输入框而非 ⓘ 按钮，hint 通过 aria-describedby 关联", () => {
    render(
      <Field label="项目名" hint="最多 64 个字符" info={{ summary: "项目显示名" }}>
        <TextInput defaultValue="LuWu" />
      </Field>,
    );
    const input = screen.getByLabelText("项目名") as HTMLInputElement;
    expect(input.tagName).toBe("INPUT");
    expect(input.value).toBe("LuWu");

    const hint = screen.getByText("最多 64 个字符");
    expect(input.getAttribute("aria-describedby")).toBe(hint.id);
    expect(hint.className).toBe("field__hint");

    // label 用 htmlFor 指向输入框 id，且标签内不再嵌套 ⓘ 按钮。
    const label = screen.getByText("项目名", { selector: "label" });
    expect(label.getAttribute("for")).toBe(input.id);
    expect(label.querySelector("button")).toBeNull();
    expect(label.closest(".field__head")).toBeTruthy();

    const trigger = screen.getByRole("button", { name: "项目名填写说明" });
    expect(trigger.closest("label")).toBeNull();
    fireEvent.click(trigger);
    expect(screen.getByRole("region", { name: "项目名填写说明" }).textContent).toContain("项目显示名");
  });

  it("保留子控件已有的 id 与 aria-describedby，不覆盖", () => {
    render(
      <Field label="项目名" hint="提示文字" info="说明文字">
        <TextInput id="custom-id" aria-describedby="other-desc" />
      </Field>,
    );
    const input = screen.getByLabelText("项目名");
    expect(input.id).toBe("custom-id");
    expect(input.getAttribute("aria-describedby")).toBe("other-desc");
    expect(screen.getByText("提示文字").className).toBe("field__hint");
  });

  it("children 不是单一元素时也能安全渲染字段头与帮助按钮", () => {
    render(
      <Field label="组合字段" info="组合说明">
        <TextInput aria-label="甲输入" />
        <TextInput aria-label="乙输入" />
      </Field>,
    );
    expect(screen.getByText("组合字段", { selector: "span.field__label" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "组合字段填写说明" }));
    expect(screen.getByRole("region", { name: "组合字段填写说明" }).textContent).toContain("组合说明");
  });

  it("CheckField：点 ⓘ 打开说明但不切换勾选态；点复选框本身切换并回调", () => {
    const onChange = vi.fn();
    function Harness(): JSX.Element {
      const [checked, setChecked] = useState(false);
      return (
        <CheckField
          label="仅在当前工作区生效"
          checked={checked}
          onChange={(next) => {
            setChecked(next);
            onChange(next);
          }}
          info={{ summary: "勾选后只影响当前工作区。", constraints: ["可随时取消"] }}
        />
      );
    }
    render(<Harness />);
    const box = screen.getByRole("checkbox") as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect(screen.getByLabelText("仅在当前工作区生效")).toBe(box);

    fireEvent.click(screen.getByRole("button", { name: "仅在当前工作区生效填写说明" }));
    const popover = screen.getByRole("region", { name: "仅在当前工作区生效填写说明" });
    expect(within(popover).getByText("勾选后只影响当前工作区。")).toBeTruthy();
    expect(box.checked).toBe(false);
    expect(onChange).not.toHaveBeenCalled();

    fireEvent.click(box);
    expect(box.checked).toBe(true);
    expect(onChange).toHaveBeenCalledWith(true);
    expect(onChange).toHaveBeenCalledTimes(1);
  });

  it("TextInput 在 mono 下默认关闭拼写纠错、自动更正与自动大写；显式传参与非 mono 不受影响", () => {
    const { rerender } = render(<TextInput mono aria-label="仓库 ID" defaultValue="repo-1" />);
    const monoInput = screen.getByLabelText("仓库 ID");
    expect(monoInput.className).toContain("mono");
    expect(monoInput.getAttribute("spellcheck")).toBe("false");
    expect(monoInput.getAttribute("autocorrect")).toBe("off");
    expect(monoInput.getAttribute("autocapitalize")).toBe("none");

    rerender(<TextInput mono aria-label="仓库 ID" spellCheck autoCapitalize="sentences" />);
    const overridden = screen.getByLabelText("仓库 ID");
    expect(overridden.getAttribute("spellcheck")).toBe("true");
    expect(overridden.getAttribute("autocapitalize")).toBe("sentences");
    expect(overridden.getAttribute("autocorrect")).toBe("off");

    rerender(<TextInput aria-label="仓库 ID" />);
    const plain = screen.getByLabelText("仓库 ID");
    expect(plain.getAttribute("spellcheck")).toBeNull();
    expect(plain.getAttribute("autocorrect")).toBeNull();
    expect(plain.getAttribute("autocapitalize")).toBeNull();
  });
});

describe("IconInfo（#56）", () => {
  it("是 1.5px 统一描边的内联 SVG，默认对读屏隐藏", () => {
    const { container } = render(<IconInfo data-testid="info" />);
    const icon = screen.getByTestId("info");
    expect(icon.tagName.toLowerCase()).toBe("svg");
    expect(icon.getAttribute("viewBox")).toBe("0 0 24 24");
    expect(icon.getAttribute("stroke-width")).toBe("1.5");
    expect(icon.getAttribute("aria-hidden")).toBe("true");
    expect(container.querySelectorAll("circle").length).toBe(1);
    expect(container.querySelectorAll("path").length).toBe(1);
  });
});

describe("BlockResolveDialog 的解除阻塞原因说明（#56 / #71）", () => {
  it("可见标题、输入框可访问名称与 InfoTip 同为「解除阻塞原因」（Label in Name 一致）", () => {
    render(<BlockResolveDialog open onClose={() => undefined} onConfirm={() => undefined} />);
    const reason = screen.getByLabelText("解除阻塞原因") as HTMLInputElement;
    expect(reason.tagName).toBe("INPUT");
    // 可见文字与 aria-label 完全一致：语音控制按可见文字说「解除阻塞原因」能命中。
    const visibleLabel = screen.getByText("解除阻塞原因");
    expect(visibleLabel.className).toContain("field__label");
    expect(reason.getAttribute("aria-label")).toBe("解除阻塞原因");
    expect(visibleLabel.textContent).toBe(reason.getAttribute("aria-label"));

    fireEvent.click(screen.getByRole("button", { name: "解除阻塞原因填写说明" }));
    const popover = screen.getByRole("region", { name: "解除阻塞原因填写说明" });
    expect(within(popover).getByText("说明人工完成了什么处置使该终端不再等待；解除后移出待处理，后续若再次阻塞会记为新一次发生。")).toBeTruthy();
    expect(within(popover).getByText("已在终端里确认")).toBeTruthy();
    expect(within(popover).getByText("已补充权限并继续运行")).toBeTruthy();
  });
});

describe("LIFO 模态栈与焦点闭环（#64）", () => {
  function StackedHarness(): JSX.Element {
    const [drawerOpen, setDrawerOpen] = useState(true);
    const [modalOpen, setModalOpen] = useState(false);
    const [title, setTitle] = useState("初始分工");
    return (
      <div>
        <Drawer open={drawerOpen} title="创建分工" onClose={() => setDrawerOpen(false)}>
          <label className="field">
            <span className="field__label">分工名称</span>
            <input
              aria-label="分工名称"
              className="input"
              value={title}
              onChange={(ev) => setTitle(ev.target.value)}
            />
          </label>
          <button type="button" onClick={() => setModalOpen(true)}>
            就地新建 Bot
          </button>
        </Drawer>
        <ModalDialog open={modalOpen} title="就地新建 Bot" onClose={() => setModalOpen(false)}>
          <input aria-label="Bot 名称" className="input" />
        </ModalDialog>
      </div>
    );
  }

  it("双层 Drawer + ModalDialog：Escape 只关顶层 ModalDialog，底层抽屉与输入原样保留", () => {
    render(<StackedHarness />);
    const drawer = screen.getByRole("dialog", { name: "创建分工" });
    const input = within(drawer).getByLabelText("分工名称") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "新分工草稿" } });

    fireEvent.click(within(drawer).getByRole("button", { name: "就地新建 Bot" }));
    expect(screen.getAllByRole("dialog").length).toBe(2);

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "就地新建 Bot" })).toBeNull();
    const stillDrawer = screen.getByRole("dialog", { name: "创建分工" });
    expect((within(stillDrawer).getByLabelText("分工名称") as HTMLInputElement).value).toBe("新分工草稿");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("Tab / Shift+Tab 在栈顶对话框的可聚焦元素间首尾循环，焦点不逃逸", () => {
    render(
      <div>
        <button type="button">页面上层按钮</button>
        <ModalDialog open title="焦点环" onClose={() => undefined} footer={<button type="button">保存</button>}>
          <input aria-label="名称" className="input" />
        </ModalDialog>
      </div>,
    );
    const dialog = screen.getByRole("dialog", { name: "焦点环" });
    const close = within(dialog).getByRole("button", { name: "关闭" });
    const save = within(dialog).getByRole("button", { name: "保存" });

    // 打开后焦点在首个表单控件。
    expect(document.activeElement).toBe(within(dialog).getByLabelText("名称"));

    save.focus();
    fireEvent.keyDown(document, { key: "Tab" });
    expect(document.activeElement).toBe(close);

    close.focus();
    fireEvent.keyDown(document, { key: "Tab", shiftKey: true });
    expect(document.activeElement).toBe(save);

    // 焦点在对话框外（页面上层按钮）时，Tab / Shift+Tab 都拉回对话框两端。
    const outside = screen.getByRole("button", { name: "页面上层按钮" });
    outside.focus();
    fireEvent.keyDown(document, { key: "Tab" });
    expect(document.activeElement).toBe(close);

    outside.focus();
    fireEvent.keyDown(document, { key: "Tab", shiftKey: true });
    expect(document.activeElement).toBe(save);
  });

  it("脏表单：Escape / 点遮罩 / 关闭按钮都只展开确认条，确认放弃后才关闭", () => {
    const onClose = vi.fn();
    const { rerender } = render(
      <ModalDialog open dirty title="编辑分工" onClose={onClose}>
        <input aria-label="分工名称" className="input" defaultValue="草稿" />
      </ModalDialog>,
    );
    const dialog = screen.getByRole("dialog", { name: "编辑分工" });

    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
    const guard = within(dialog).getByRole("alert");
    expect(guard.textContent).toContain("表单有未保存的改动");
    expect(within(dialog).getByRole("button", { name: "继续编辑" })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "放弃更改并关闭" }).className).toContain("button--danger");
    expect(dialog.querySelector(".dialog-dirty-guard")).toBeTruthy();

    // 继续编辑：收起确认条、留在对话框并恢复原有焦点。
    fireEvent.click(within(dialog).getByRole("button", { name: "继续编辑" }));
    expect(within(dialog).queryByRole("alert")).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    expect(dialog.contains(document.activeElement)).toBe(true);

    // 点遮罩：同样不关闭。
    const backdrop = dialog.parentElement as HTMLElement;
    expect(backdrop.className).toContain("modal-backdrop");
    fireEvent.mouseDown(backdrop);
    expect(onClose).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("alert")).toBeTruthy();

    // 关闭按钮：同样不关闭。
    fireEvent.click(within(dialog).getByRole("button", { name: "关闭" }));
    expect(onClose).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("alert")).toBeTruthy();

    // 确认放弃才真正关闭。
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(onClose).toHaveBeenCalledTimes(1);

    // 表单不再脏时，确认条自动收起。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(
      within(screen.getByRole("dialog", { name: "编辑分工" })).getByRole("alert"),
    ).toBeTruthy();
    rerender(
      <ModalDialog open dirty={false} title="编辑分工" onClose={onClose}>
        <input aria-label="分工名称" className="input" defaultValue="草稿" />
      </ModalDialog>,
    );
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("Drawer 也支持 dirty：关闭抽屉按钮先弹出放弃确认条", () => {
    const onClose = vi.fn();
    render(
      <Drawer open dirty title="任务详情" onClose={onClose}>
        <input aria-label="任务标题" className="input" defaultValue="草稿" />
      </Drawer>,
    );
    const dialog = screen.getByRole("dialog", { name: "任务详情" });
    fireEvent.click(within(dialog).getByRole("button", { name: "关闭抽屉" }));
    expect(onClose).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("操作回执轨 ToastHost（#64）", () => {
  it("aria-live 播报、具名 region、状态刻度与关闭按钮；不写 localStorage", () => {
    const { container } = render(<ToastHost />);
    const live = container.querySelector('[aria-live="polite"]') as HTMLElement;
    expect(live.className).toBe("sr-only");
    expect(live.textContent).toBe("");
    expect(screen.queryByRole("region", { name: "操作通知" })).toBeNull();

    let id = "";
    act(() => {
      id = pushToast({ kind: "ok", text: "已退出恢复只读模式" });
    });
    expect(id).toMatch(/^toast-/);
    // 播报区文本 = 回执文案 + 不可见序号「（通知 N）」（#71 / P2-01）。
    expect(live.textContent).toContain("已退出恢复只读模式");
    expect(live.textContent).toMatch(/（通知 \d+）/);

    const rail = screen.getByRole("region", { name: "操作通知" });
    expect(within(rail).getByText("已退出恢复只读模式")).toBeTruthy();
    expect(rail.querySelector(".toast .tick")).toBeTruthy();
    expect(within(rail).getByRole("button", { name: "关闭通知" })).toBeTruthy();
    expect(window.localStorage.length).toBe(0);

    fireEvent.click(within(rail).getByRole("button", { name: "关闭通知" }));
    expect(screen.queryByRole("region", { name: "操作通知" })).toBeNull();
    expect(live.textContent).toBe("");

    act(() => {
      pushToast({ kind: "warning", text: "存在存储故障" });
    });
    act(() => {
      dismissToast("toast-not-exist");
    });
    expect(screen.getByRole("region", { name: "操作通知" }).textContent).toContain("存在存储故障");
    act(() => {
      clearToasts();
    });
    expect(screen.queryByRole("region", { name: "操作通知" })).toBeNull();
  });

  it("默认 3200ms 自动收起；悬停暂停倒计时，离开后接着走", () => {
    vi.useFakeTimers();
    render(<ToastHost />);
    act(() => {
      pushToast({ kind: "info", text: "正在保存" });
    });
    const rail = screen.getByRole("region", { name: "操作通知" });
    const toast = rail.querySelector(".toast") as HTMLElement;

    act(() => {
      vi.advanceTimersByTime(1000);
    });
    fireEvent.mouseEnter(toast);
    act(() => {
      vi.advanceTimersByTime(5000);
    });
    expect(screen.getByRole("region", { name: "操作通知" })).toBeTruthy();

    fireEvent.mouseLeave(toast);
    act(() => {
      vi.advanceTimersByTime(2000);
    });
    expect(screen.getByRole("region", { name: "操作通知" })).toBeTruthy();
    act(() => {
      vi.advanceTimersByTime(400);
    });
    expect(screen.queryByRole("region", { name: "操作通知" })).toBeNull();
  });

  it("键盘焦点落入通知内同样暂停，移出后恢复；durationMs 可覆盖默认时长", () => {
    vi.useFakeTimers();
    render(<ToastHost />);
    act(() => {
      pushToast({ kind: "ok", text: "已复制", durationMs: 1000 });
    });
    const rail = screen.getByRole("region", { name: "操作通知" });
    const closeBtn = within(rail).getByRole("button", { name: "关闭通知" });
    act(() => {
      closeBtn.focus();
    });
    act(() => {
      vi.advanceTimersByTime(3000);
    });
    expect(screen.getByRole("region", { name: "操作通知" })).toBeTruthy();

    act(() => {
      closeBtn.blur();
    });
    act(() => {
      vi.advanceTimersByTime(1200);
    });
    expect(screen.queryByRole("region", { name: "操作通知" })).toBeNull();
  });
});

describe("ToastHost 同文案重播（#71 / P2-01）", () => {
  it("连续两条相同文案时 aria-live 节点文本仍发生变化，每条通知都带不可见序号", () => {
    const { container } = render(<ToastHost />);
    const live = container.querySelector('[aria-live="polite"]') as HTMLElement;
    expect(live.textContent).toBe("");

    act(() => {
      pushToast({ kind: "ok", text: "已复制到剪贴板" });
    });
    const first = live.textContent ?? "";
    expect(first).toContain("已复制到剪贴板");
    expect(first).toMatch(/（通知 \d+）/);
    const firstSeq = first.match(/（通知 (\d+)）/)?.[1];

    // 第二条文案完全相同：序号递增，节点文本仍不同 → 读屏会再播报一次。
    act(() => {
      pushToast({ kind: "ok", text: "已复制到剪贴板" });
    });
    const second = live.textContent ?? "";
    expect(second).toContain("已复制到剪贴板");
    expect(second).not.toBe(first);
    expect(second.match(/（通知 (\d+)）/)?.[1]).not.toBe(firstSeq);

    // 中间条也不会被跳过：第三条换成别的文案，播报区立刻反映它。
    act(() => {
      pushToast({ kind: "info", text: "正在保存" });
    });
    expect(live.textContent).toContain("正在保存");
    expect(live.textContent).not.toContain("已复制到剪贴板");

    // 序号节点就在 aria-live 节点内部（DOM 变化发生在 live region 内才会触发播报）。
    expect(live.querySelectorAll("span").length).toBeGreaterThan(0);
  });
});

describe("账本骨架 SkeletonRows（#64）", () => {
  it("aria-busy 占位与可配置行数", () => {
    const { container, rerender } = render(<SkeletonRows rows={4} label="正在读取任务" />);
    const skeleton = screen.getByRole("status", { name: "正在读取任务" });
    expect(skeleton.getAttribute("aria-busy")).toBe("true");
    expect(skeleton.className).toBe("skeleton-rows");
    expect(container.querySelectorAll(".skeleton-line").length).toBe(4);

    rerender(<SkeletonRows />);
    expect(container.querySelectorAll(".skeleton-line").length).toBe(3);
    expect(screen.getByRole("status", { name: "正在读取" })).toBeTruthy();
  });
});
