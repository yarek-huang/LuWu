// 通用控件用例：#48 新增的模态框 / 抽屉 / 确认框 / 分段页签 / 主题三态，
// 以及内联 SVG 图标的无障碍默认值。全部走 jsdom（无真实布局），
// 不用 <dialog>.showModal —— 组件用条件渲染 + role="dialog"。

import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";

import {
  ConfirmDialog,
  Drawer,
  ModalDialog,
  SegmentedTabs,
  ThemeSwitcher,
  useTheme,
  type ThemeMode,
} from "./controls";
import { IconInbox, IconX } from "./icons";

afterEach(() => {
  delete document.documentElement.dataset.theme;
  window.localStorage.clear();
  vi.restoreAllMocks();
});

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
