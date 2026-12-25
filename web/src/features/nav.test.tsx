import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { LuWuClient } from "../api/client";
import { App } from "../App";

// 这一组用例只验证统一导航：四个页签都在，切换会真的换页面；收件箱与任务详情
// 的既有行为保留（地址栏带 ?task= 直接进任务详情，导航里多出任务详情页签）。
// xterm 需要 canvas，jsdom 里没有，与其它用例一样用替身。
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    loadAddon(): void {}
    open(): void {}
    reset(): void {}
    write(): void {}
    dispose(): void {}
    onData(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
    onResize(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit(): void {}
  },
}));
vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

function shellClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    setCSRF: vi.fn(),
    session: vi.fn(async () => ({
      session_id: "ses-1",
      actor_id: "act-1",
      csrf_token: "csrf-1",
      expires_at: 1,
      mode: "active",
      read_only: false,
    })),
    logout: vi.fn(async () => undefined),
    issuePairingCredential: vi.fn(),
    inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
    eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    listProjects: vi.fn(async () => ({ projects: [], workspaceId: "ws-1" })),
    listNodes: vi.fn(async () => []),
    getTask: vi.fn(async () => ({
      id: "task-9",
      project_id: "proj-1",
      title: "跨模块任务",
      goal: "导航不改变任务详情的既有行为。",
      state: "draft",
      revision: 1,
      acceptance_items: [],
      assignments: [],
    })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

describe("统一导航", () => {
  it("四个页签都在，切换会真的换页面", async () => {
    const client = shellClient();
    render(<App client={client} />);

    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
    expect(screen.getByRole("button", { name: "项目" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "节点" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "任务" })).toBeTruthy();
    // 收件箱仍是落地页。
    expect(screen.getByRole("heading", { name: "待处理" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "任务详情" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "项目" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "项目" })).toBeTruthy());
    expect(client.listProjects).toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "节点" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());
    expect(client.listNodes).toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "任务" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy());
    expect(screen.getByText("还没有项目")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "收件箱" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "待处理" })).toBeTruthy());
  });

  it("地址栏带 ?task= 时直接进任务详情，导航里出现任务详情页签", async () => {
    window.history.replaceState({}, "", "/?task=task-9");
    const client = shellClient();
    render(<App client={client} />);

    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    expect(screen.getByRole("button", { name: "任务详情" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "收件箱" })).toBeTruthy();
    window.history.replaceState({}, "", "/");
  });

  it("从项目页跳任务页会带上那个项目", async () => {
    const client = shellClient({
      listProjects: vi.fn(async () => ({
        projects: [
          {
            id: "proj-1",
            workspace_id: "ws-1",
            owner_actor_id: "act-1",
            name: "控制面",
            revision: 1,
            created_at: 1,
            updated_at: 1,
          },
        ],
        workspaceId: "ws-1",
      })),
      listTasks: vi.fn(async () => []),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "项目" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "项目" }));
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "看任务" }));

    await waitFor(() => expect(client.listTasks).toHaveBeenCalledWith("proj-1"));
    expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy();
  });
});
