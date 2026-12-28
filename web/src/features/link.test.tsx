import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { FactView, FactsView, InboxItem, LuWuClient, TaskView, TerminalSessionView } from "../api/client";
import { App } from "../App";
import { InboxPage } from "./inbox/InboxPage";
import { TaskDetailPage } from "./tasks/TaskDetailPage";

// 这一组用例只验证「收件箱 → 任务详情」这条跳转：跳转用的必须是终端绑定里的
// 真实 task_id，而不是 session_id，也不能从别的任务的绑定借一个任务来过页。
// xterm 需要 canvas 与布局，jsdom 里没有，因此与 pages.test.tsx 一样用替身。

// #54：观察终端组件有没有被卸载（dispose 计数）。替身的行为不变，只是多记一笔。
const dockXtermSpy = vi.hoisted(() => ({ created: 0, disposed: 0 }));

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    constructor() {
      dockXtermSpy.created += 1;
    }
    loadAddon(): void {}
    open(): void {}
    reset(): void {}
    write(): void {}
    dispose(): void {
      dockXtermSpy.disposed += 1;
    }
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

const fact = (status: string, extra: Partial<FactView> = {}): FactView => ({
  status,
  source: "node_observed",
  stale: false,
  ...extra,
});

const facts: FactsView = {
  connection: fact("online"),
  process: fact("running"),
  agent: fact("blocked", { reason: "permission", source: "program_report" }),
  delivery: fact("none", { source: "human" }),
};

// inboxItem builds one pending block. A session is only bound when it names a
// real task id, which is exactly what the inbox offers a jump for.
function inboxItem(blockID: string, taskID?: string): InboxItem {
  return {
    block: {
      block_id: blockID,
      session_id: "ses-" + blockID,
      kind: "agent_permission",
      occurrence: "occ-" + blockID,
      detail: "等待权限确认",
      state: "open",
      occurrence_no: 1,
      opened_at: Date.UTC(2026, 2, 1, 12, 0, 0),
      pending: true,
    },
    session: {
      session_id: "ses-" + blockID,
      display_name: "终端 " + blockID,
      node_label: "本机",
      facts,
      control: { writable: false, control_epoch: 0 },
      node_trusted: true,
      isolated: false,
      ...(taskID
        ? { task_id: taskID, run_id: "run-" + blockID, assignment_id: "asg-" + blockID }
        : {}),
    },
  };
}

const taskView: TaskView = {
  id: "task-9",
  project_id: "proj-1",
  title: "跨模块任务",
  goal: "派发出来的执行绑定到显示它的终端。",
  state: "draft",
  revision: 1,
  acceptance_items: [
    {
      item_id: "item-1",
      stable_key: "k1",
      text: "已读不解除阻塞",
      required: true,
      verification_method: "automated",
    },
  ],
  assignments: [],
};

function sessionView(displayName: string, boundTaskID?: string): TerminalSessionView {
  return {
    session_id: "ses-a",
    display_name: displayName,
    node_trusted: true,
    isolated: false,
    interactive: true,
    cols: 120,
    rows: 32,
    facts,
    control: { writable: false, control_epoch: 0 },
    pending_blocks: 0,
    blocks: [],
    ...(boundTaskID
      ? {
          binding: {
            session_id: "ses-a",
            run_id: "run-9",
            assignment_id: "asg-9",
            task_id: boundTaskID,
            node_id: "node-1",
            process_address: "t1",
            bound_at: 1,
          },
        }
      : {}),
  };
}

// detailClient stubs the task detail page's reads.
function detailClient(session: TerminalSessionView) {
  const getTask = vi.fn(async () => taskView);
  const getTerminalSession = vi.fn(async () => session);
  const client = {
    getTask,
    getTerminalSession,
    getFacts: vi.fn(async () => ({ facts, history: [] })),
    terminalTicket: vi.fn(async () => ({
      ticket_id: "t1",
      kind: "terminal",
      expires_at: 0,
      path: "/api/v1/terminals/ws?session_id=ses-a",
    })),
    takeControl: vi.fn(),
    releaseControl: vi.fn(),
  } as unknown as LuWuClient;
  return { client, getTask, getTerminalSession };
}

describe("收件箱到任务详情的跳转", () => {
  it("「定位终端」用绑定里的真实 task_id 跳转，而不是 session_id", async () => {
    const item = inboxItem("blk-a", "task-9");
    const { client, getTask } = detailClient(sessionView("中文任务终端", "task-9"));
    (client as unknown as { inbox: unknown }).inbox = vi.fn(async () => ({ items: [item], cursor: 1 }));
    (client as unknown as { eventsAfter: unknown }).eventsAfter = vi.fn(async (after: number) => ({
      kinds: [],
      cursor: after,
    }));

    render(<App client={client} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "定位终端" }));

    // 任务详情按绑定的真实任务 id 读取：既不是会话 id，也不是别的任务的 id。
    await waitFor(() => expect(getTask).toHaveBeenCalledWith("task-9"));
    expect(getTask).not.toHaveBeenCalledWith("ses-blk-a");
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
  });

  it("未绑定执行的终端没有可跳转的任务，按钮不可点", async () => {
    const onLocate = vi.fn();
    const item = inboxItem("blk-b");
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 2 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;

    render(<InboxPage client={client} onLocate={onLocate} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

    const locate = screen.getByRole("button", { name: "定位终端" }) as HTMLButtonElement;
    expect(locate.disabled).toBe(true);
    expect(locate.title).toBe("该终端尚未绑定到执行，没有可跳转的任务");

    fireEvent.click(locate);
    // 点了也不会拿会话 id 当成任务 id 去打开任务。
    expect(onLocate).not.toHaveBeenCalled();
  });

  it("按真实 task_id 过滤：未绑定的会话只在「全部任务」里出现", async () => {
    const bound = inboxItem("blk-a", "task-9");
    const unbound = inboxItem("blk-b");
    const client = {
      inbox: vi.fn(async () => ({ items: [bound, unbound], cursor: 4 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-a")).toBeTruthy());
    expect(screen.getByText("终端 blk-b")).toBeTruthy();

    const select = screen.getByLabelText("只看任务") as HTMLSelectElement;
    // 可选项只有绑定给出的真实任务，会话 id 不会出现在选项里。
    const options = Array.from(select.options).map((option) => option.value);
    expect(options).toEqual(["", "task-9"]);

    fireEvent.change(select, { target: { value: "task-9" } });
    await waitFor(() => expect(screen.queryByText("终端 blk-b")).toBeNull());
    expect(screen.getByText("终端 blk-a")).toBeTruthy();

    fireEvent.change(select, { target: { value: "" } });
    await waitFor(() => expect(screen.getByText("终端 blk-b")).toBeTruthy());
  });
});

describe("任务详情按绑定隔离终端", () => {
  it("绑定到本任务的会话展示在页面上", async () => {
    const { client } = detailClient(sessionView("中文任务终端", "task-9"));
    render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);

    await waitFor(() => expect(screen.getByText("中文任务终端")).toBeTruthy());
    expect(screen.getByText("四类状态")).toBeTruthy();
    expect(screen.getByText("阻塞")).toBeTruthy();
  });

  it("绑定到别的任务的会话不展示，也不被当成本任务的终端", async () => {
    const { client, getTerminalSession } = detailClient(sessionView("别人的终端", "task-other"));
    render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);

    // 任务本身照常显示，但那个会话不属于这个任务：宁可不显示。
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-a"));
    expect(screen.queryByText("别人的终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    expect(screen.queryByText("状态历史")).toBeNull();
  });

  it("未绑定执行的会话不展示、不读它的四类状态，也不挂载终端面板", async () => {
    const { client, getTerminalSession } = detailClient(sessionView("还没绑定的终端"));
    const getFacts = (client as unknown as { getFacts: ReturnType<typeof vi.fn> }).getFacts;
    const terminalTicket = (client as unknown as { terminalTicket: ReturnType<typeof vi.fn> })
      .terminalTicket;
    render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);

    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-a"));
    expect(screen.queryByText("还没绑定的终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    // 未绑定的会话不属于任何任务：facts 不读，终端面板也不挂载，因此不去要票据。
    expect(getFacts).not.toHaveBeenCalled();
    expect(terminalTicket).not.toHaveBeenCalled();
  });

  it("换任务时清掉上一个任务的终端，不把旧数据留在页面上", async () => {
    const mine = sessionView("本任务的终端", "task-9");
    const { client } = detailClient(mine);
    const { rerender } = render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);
    await waitFor(() => expect(screen.getByText("本任务的终端")).toBeTruthy());

    // 换到另一个任务：同一个会话并不是那个任务的终端，页面不得继续显示它。
    rerender(<TaskDetailPage client={client} taskId="task-other" sessionId="ses-a" />);
    await waitFor(() => expect(screen.queryByText("本任务的终端")).toBeNull());
    expect(screen.queryByText("四类状态")).toBeNull();
  });
});

// 以下为 #51 追加：任务详情在未显式传 sessionId 时自动发现绑定到本任务的终端，
// 它必须沿用同一条安全边界——只认 binding.task_id === taskId，绝不串号，
// 也不从列表里借一个不属于这里的会话顶替。
describe("任务详情未传 sessionId 时的自动发现边界", () => {
  const boundSession = (id: string, name: string, taskID?: string): TerminalSessionView => {
    const base = sessionView(name, taskID);
    return {
      ...base,
      session_id: id,
      ...(taskID
        ? {
            binding: {
              session_id: id,
              run_id: "run-" + id,
              assignment_id: "asg-" + id,
              task_id: taskID,
              node_id: "node-1",
              process_address: "t1",
              bound_at: 1,
            },
          }
        : { binding: undefined }),
    };
  };

  function discoveryClient(sessions: TerminalSessionView[]) {
    const getTerminalSession = vi.fn(async (id: string) => {
      const found = sessions.find((item) => item.session_id === id);
      if (!found) throw new Error("no session " + id);
      return found;
    });
    const getFacts = vi.fn(async () => ({ facts, history: [] }));
    const terminalTicket = vi.fn(() => new Promise(() => undefined));
    const client = {
      getTask: vi.fn(async () => taskView),
      listTerminalSessions: vi.fn(async () => sessions),
      getTerminalSession,
      getFacts,
      terminalTicket,
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
    } as unknown as LuWuClient;
    return { client, getTerminalSession, getFacts, terminalTicket };
  }

  it("未传 sessionId 时自动挂载绑定到本任务的终端，并能在多个绑定终端之间切换", async () => {
    const mine = boundSession("ses-m1", "本任务终端甲", "task-9");
    const alsoMine = { ...boundSession("ses-m2", "本任务终端乙", "task-9"), pending_blocks: 1 };
    const other = boundSession("ses-other", "别人的终端", "task-other");
    const free = boundSession("ses-free", "未绑定终端");
    const { client, getTerminalSession, getFacts } = discoveryClient([mine, alsoMine, other, free]);
    render(<TaskDetailPage client={client} taskId="task-9" />);

    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-m1"));
    expect(getFacts).toHaveBeenCalledWith("ses-m1");
    await waitFor(() => expect(screen.getByText("四类状态")).toBeTruthy());
    expect(screen.queryByText("别人的终端")).toBeNull();
    expect(screen.queryByText("未绑定终端")).toBeNull();

    // 只有绑定到本任务的会话出现在切换条里。
    const switcher = screen.getByRole("group", { name: "本任务的终端会话" });
    expect(switcher.textContent).toContain("本任务终端甲");
    expect(switcher.textContent).toContain("本任务终端乙");
    expect(switcher.textContent).not.toContain("别人的终端");
    expect(switcher.textContent).not.toContain("未绑定终端");

    fireEvent.click(screen.getByRole("button", { name: /本任务终端乙/ }));
    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-m2"));
    await waitFor(() => expect(getFacts).toHaveBeenCalledWith("ses-m2"));
  });

  it("自动发现严格过滤：别的任务的终端与未绑定终端都不挂载、不读状态", async () => {
    const other = boundSession("ses-other", "别人的终端", "task-other");
    const free = boundSession("ses-free", "未绑定终端");
    const { client, getTerminalSession, getFacts, terminalTicket } = discoveryClient([other, free]);
    render(<TaskDetailPage client={client} taskId="task-9" />);

    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    await waitFor(() => expect(screen.getByText("这个任务还没有终端会话")).toBeTruthy());
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(getTerminalSession).not.toHaveBeenCalled();
    expect(getFacts).not.toHaveBeenCalled();
    expect(terminalTicket).not.toHaveBeenCalled();
    expect(screen.queryByText("别人的终端")).toBeNull();
    expect(screen.queryByText("未绑定终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    expect(screen.queryByText("状态历史")).toBeNull();
  });

  it("显式传入的会话绑定不符时，不从列表借一个本任务的合法终端来顶替", async () => {
    const explicit = boundSession("ses-explicit", "被拒的显式终端", "task-other");
    const legit = boundSession("ses-legit", "本任务的合法终端", "task-9");
    const { client, getTerminalSession, getFacts, terminalTicket } = discoveryClient([explicit, legit]);
    render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-explicit" />);

    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-explicit"));
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(getTerminalSession).not.toHaveBeenCalledWith("ses-legit");
    expect(getFacts).not.toHaveBeenCalled();
    expect(terminalTicket).not.toHaveBeenCalled();
    expect(screen.queryByText("被拒的显式终端")).toBeNull();
    expect(screen.queryByText("本任务的合法终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    expect(screen.queryByRole("group", { name: "本任务的终端会话" })).toBeNull();
  });
});

// 以下为 #54 追加：常驻终端停靠栏在任务详情里不断连，且沿用同一条绑定隔离边界。
describe("常驻终端停靠栏在任务详情里不断连（#54）", () => {
  it("切到「分工与验收」与切换停靠形态都不卸载终端：dispose 不增、票据只取一次", async () => {
    dockXtermSpy.created = 0;
    dockXtermSpy.disposed = 0;
    const { client } = detailClient(sessionView("中文任务终端", "task-9"));
    const terminalTicket = (client as unknown as { terminalTicket: ReturnType<typeof vi.fn> }).terminalTicket;
    const { container } = render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);

    await waitFor(() => expect(screen.getByLabelText("终端")).toBeTruthy());
    await waitFor(() => expect(screen.getByRole("group", { name: "终端停靠位置" })).toBeTruthy());
    await waitFor(() => expect(terminalTicket).toHaveBeenCalledTimes(1));
    expect(dockXtermSpy.created).toBe(1);

    // 切到「分工与验收」：终端停靠栏留在页面上，内嵌工作台不再重复挂第二个停靠栏。
    fireEvent.click(screen.getByRole("button", { name: "分工与验收" }));
    expect(await screen.findByLabelText("任务 跨模块任务")).toBeTruthy();
    expect(screen.getAllByLabelText("终端")).toHaveLength(1);
    expect(screen.getByText("四类状态")).toBeTruthy();
    expect(dockXtermSpy.disposed).toBe(0);
    expect(dockXtermSpy.created).toBe(1);
    expect(terminalTicket).toHaveBeenCalledTimes(1);

    // 停靠形态切换（右侧分屏 / 折叠终端）只换外层类名，不卸载终端。
    const modeGroup = screen.getByRole("group", { name: "终端停靠位置" });
    fireEvent.click(within(modeGroup).getByRole("button", { name: "右侧分屏" }));
    expect((container.querySelector(".workbench-with-dock") as HTMLElement).className).toContain(
      "workbench-with-dock--right",
    );
    fireEvent.click(within(modeGroup).getByRole("button", { name: "折叠终端" }));
    expect((container.querySelector(".terminal-dock") as HTMLElement).className).toContain(
      "terminal-dock--minimized",
    );
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(dockXtermSpy.disposed).toBe(0);
    expect(dockXtermSpy.created).toBe(1);
    expect(terminalTicket).toHaveBeenCalledTimes(1);
  });

  it("未绑定 / 绑定不符的显式会话不出现停靠栏工具条，也不挂载终端", async () => {
    dockXtermSpy.created = 0;
    dockXtermSpy.disposed = 0;
    const { client, getTerminalSession } = detailClient(sessionView("还没绑定的终端"));
    const terminalTicket = (client as unknown as { terminalTicket: ReturnType<typeof vi.fn> }).terminalTicket;
    render(<TaskDetailPage client={client} taskId="task-9" sessionId="ses-a" />);

    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledWith("ses-a"));
    expect(screen.queryByRole("group", { name: "终端停靠位置" })).toBeNull();
    expect(screen.getByText("这个任务还没有终端会话")).toBeTruthy();
    expect(screen.queryByRole("group", { name: "本任务的终端会话" })).toBeNull();
    expect(terminalTicket).not.toHaveBeenCalled();
    expect(dockXtermSpy.created).toBe(0);
  });
});
