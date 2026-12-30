// 跨对象速览抽屉：#52 新增的共用速览原语。验证四类对象（Bot / 节点 / 绑定 /
// 逻辑仓库）各自展示关键事实，节点能就地发起 probe 观测检查并刷新速览，
// 替身客户端缺方法或找不到对象时优雅降级。

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { BotView, CapabilityView, LuWuClient, NodeView, RepositoryView } from "../../api/client";
import { EntityPeekDrawer } from "./EntityPeekDrawer";

const bot: BotView = {
  id: "bot-1",
  project_id: "proj-1",
  name: "实现 Bot",
  enabled: true,
  max_concurrency: 2,
  current_version_id: "bv-1",
  revision: 3,
  current_version: {
    id: "bv-1",
    bot_id: "bot-1",
    number: 2,
    content_digest: "sha256:abc",
    created_by: "act-1",
    created_at: 1,
    config: {
      role: "实现者",
      scope: ["repo", "docs"],
      tool: { name: "claude-code", mode: "write" },
      allowed_tools: ["shell", "edit"],
      cost_source: { category: "subscription", known: true },
      budget: { input_limit_bytes: 1024, reserved_output_bytes: 256, reserved_system_bytes: 128 },
      materials: [],
    },
  },
  created_at: 1,
  updated_at: 1,
};

const node: NodeView = {
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "本机节点",
  identity_state: "confirmed",
  os: "linux",
  allowed_root: "/srv/luwu",
  trusted_capability_snapshot_id: "cap-1",
  revision: 2,
  created_at: 1,
  updated_at: 1,
  endpoints: [{ id: "ep-1", connection_ref: "ssh://node-1", state: "healthy", revision: 1 }],
};

const repo: RepositoryView = {
  id: "repo-1",
  project_id: "proj-1",
  logical_key: "luwu/core",
  default_baseline: "main",
  revision: 4,
  created_at: 1,
  updated_at: 1,
};

function capability(id: string, observedAt: number, decision: string): CapabilityView {
  return {
    id,
    node_id: "node-1",
    source: "node_probe",
    trusted: true,
    connection_ref: "ssh://node-1",
    connection_epoch: "e1",
    generation: 2,
    version: "1.0.0",
    decision,
    result: "ok",
    schema_matches: true,
    missing: [],
    degradations: [],
    tools: [
      { name: "claude-code", version: "1.0", available: true },
      { name: "git", version: "2.0", available: false },
    ],
    observed_at: observedAt,
    recorded_at: observedAt,
  };
}

describe("EntityPeekDrawer", () => {
  it("不传目标时什么都不渲染", () => {
    const client = { listBots: vi.fn() } as unknown as LuWuClient;
    const { container } = render(<EntityPeekDrawer client={client} target={null} onClose={vi.fn()} />);
    expect(container.innerHTML).toBe("");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(client.listBots).not.toHaveBeenCalled();
  });

  it("Bot 速览：名称、带复制按钮的 ID、启用状态、并发上限、修订与当前版本配置摘要", async () => {
    const client = { listBots: vi.fn(async () => [bot]) } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "bot", projectId: "proj-1", botId: "bot-1" }}
        onClose={vi.fn()}
      />,
    );
    const dialog = await screen.findByRole("dialog", { name: "Bot 速览" });
    await waitFor(() => expect(within(dialog).getByText("实现 Bot")).toBeTruthy());
    // #95：连归档一起读，归档的 Bot 同样能速览到。
    expect(client.listBots).toHaveBeenCalledWith("proj-1", true);
    expect(within(dialog).getByText("已启用")).toBeTruthy();
    expect(within(dialog).getByText("2")).toBeTruthy();
    expect(within(dialog).getByText("3")).toBeTruthy();
    expect(within(dialog).getByText("第 2 版")).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "复制 bot-1 ID" })).toBeTruthy();

    // 当前版本配置摘要
    expect(within(dialog).getByText("实现者")).toBeTruthy();
    expect(within(dialog).getByText("claude-code · write")).toBeTruthy();
    expect(within(dialog).getByText("shell、edit")).toBeTruthy();
    expect(within(dialog).getByText("repo、docs")).toBeTruthy();
    expect(within(dialog).getByText("subscription")).toBeTruthy();
    expect(within(dialog).getByText(/输入 1024 B/)).toBeTruthy();
  });

  it("节点速览：端点与最新能力快照，并可就地发起 probe 观测检查刷新速览", async () => {
    let caps: CapabilityView[] = [capability("cap-old", 100, "degraded")];
    const listNodeCapabilities = vi.fn(async () => caps);
    const nodeCheck = vi.fn(async () => {
      caps = [capability("cap-new", 200, "usable"), capability("cap-old", 100, "degraded")];
      return { check: capability("cap-new", 200, "usable"), trusted: true, identity_state: "confirmed" };
    });
    const onChanged = vi.fn();
    const client = {
      listNodes: vi.fn(async () => [node]),
      listNodeCapabilities,
      nodeCheck,
    } as unknown as LuWuClient;

    render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "node", nodeId: "node-1" }}
        onClose={vi.fn()}
        onChanged={onChanged}
      />,
    );
    const dialog = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(dialog).getByText("本机节点")).toBeTruthy());
    expect(within(dialog).getByRole("button", { name: "复制 node-1 ID" })).toBeTruthy();
    expect(within(dialog).getByText("confirmed")).toBeTruthy();
    expect(within(dialog).getByText("linux")).toBeTruthy();
    expect(within(dialog).getByText("/srv/luwu")).toBeTruthy();
    expect(within(dialog).getByText("ssh://node-1")).toBeTruthy();
    // 旧快照是最新一条（只有一条）。
    expect(within(dialog).getByText("cap-old")).toBeTruthy();
    expect(within(dialog).getByText("1 / 2 可用")).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: "发起观测检查" }));
    await waitFor(() => expect(nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));
    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1));
    // 速览重新读取，切换到更新的一条快照。
    await waitFor(() => expect(within(dialog).getByText("cap-new")).toBeTruthy());
    expect(within(dialog).getByText(/usable · ok/)).toBeTruthy();
    expect(listNodeCapabilities.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("节点速览：替身客户端缺能力读取与检查方法时降级展示、检查按钮不可点", async () => {
    const client = { listNodes: vi.fn(async () => [node]) } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer client={client} target={{ kind: "node", nodeId: "node-1" }} onClose={vi.fn()} />,
    );
    const dialog = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(dialog).getByText("还没有能力观测快照。")).toBeTruthy());
    const probe = within(dialog).getByRole("button", { name: "发起观测检查" }) as HTMLButtonElement;
    expect(probe.disabled).toBe(true);
  });

  it("归档节点的速览不渲染「发起观测检查」，只留只读快照与说明（#89）", async () => {
    const archivedNode: NodeView = { ...node, archived_at: Date.UTC(2026, 2, 2, 12, 0, 0) };
    const nodeCheck = vi.fn();
    // #95：默认清单里没有归档节点，只有带 include_archived 读才拿得到它。
    const listNodes = vi.fn(async (includeArchived = false) => (includeArchived ? [archivedNode] : []));
    const client = {
      listNodes,
      listNodeCapabilities: vi.fn(async () => [capability("cap-old", 100, "degraded")]),
      nodeCheck,
    } as unknown as LuWuClient;
    render(<EntityPeekDrawer client={client} target={{ kind: "node", nodeId: "node-1" }} onClose={vi.fn()} />);
    const dialog = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(dialog).getByText("本机节点")).toBeTruthy());
    expect(listNodes).toHaveBeenCalledWith(true);

    expect(within(dialog).getByText("已归档")).toBeTruthy();
    expect(within(dialog).queryByRole("button", { name: "发起观测检查" })).toBeNull();
    expect(within(dialog).getByText(/节点已归档：观测检查已收起/)).toBeTruthy();
    // 只读快照还在。
    expect(within(dialog).getByText("cap-old")).toBeTruthy();
    expect(nodeCheck).not.toHaveBeenCalled();
  });

  it("节点不存在时给出交代而不是空白", async () => {
    const client = { listNodes: vi.fn(async () => []) } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer client={client} target={{ kind: "node", nodeId: "node-x" }} onClose={vi.fn()} />,
    );
    const dialog = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(dialog).getByText("没有找到这个节点。")).toBeTruthy());
  });

  it("绑定速览：路径、确认状态、观测到的 HEAD、未提交改动与解析出的仓库/节点名", async () => {
    const binding = {
      id: "bind-1",
      project_id: "proj-1",
      repo_id: "repo-1",
      node_id: "node-1",
      canonical_path: "/srv/luwu/repo",
      path_key: "/srv/luwu/repo",
      state: "confirmed",
      observed_head: "abc123",
      observed_dirty: true,
      observed_at: Date.UTC(2026, 2, 1, 12, 0, 0),
      revision: 2,
      created_at: 1,
      updated_at: 1,
    };
    const client = {
      listBindings: vi.fn(async () => [binding]),
      listRepositories: vi.fn(async () => [repo]),
      listNodes: vi.fn(async () => [node]),
    } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "binding", projectId: "proj-1", bindingId: "bind-1" }}
        onClose={vi.fn()}
      />,
    );
    const dialog = await screen.findByRole("dialog", { name: "绑定速览" });
    await waitFor(() => expect(within(dialog).getByText("/srv/luwu/repo")).toBeTruthy());
    expect(within(dialog).getByText("luwu/core")).toBeTruthy();
    expect(within(dialog).getByText("本机节点")).toBeTruthy();
    expect(within(dialog).getByText("confirmed")).toBeTruthy();
    expect(within(dialog).getByText("abc123")).toBeTruthy();
    expect(within(dialog).getByText("有未提交改动")).toBeTruthy();
    // #95：绑定、逻辑仓库与节点都连归档一起读。
    expect(client.listBindings).toHaveBeenCalledWith("proj-1", true);
    expect(client.listRepositories).toHaveBeenCalledWith("proj-1", true);
    expect(client.listNodes).toHaveBeenCalledWith(true);
  });

  it("已归档的 Bot / 绑定 / 逻辑仓库 / 节点在速览里能查到，并显示「已归档」（#95）", async () => {
    const archivedBot: BotView = { ...bot, archived_at: 11 };
    const archivedNode: NodeView = { ...node, archived_at: 12 };
    const archivedRepo = { ...repo, archived_at: 13 };
    const archivedBinding = {
      id: "bind-1",
      project_id: "proj-1",
      repo_id: "repo-1",
      node_id: "node-1",
      canonical_path: "/srv/luwu/repo",
      path_key: "/srv/luwu/repo",
      state: "confirmed",
      observed_head: null,
      observed_dirty: null,
      observed_at: null,
      revision: 2,
      created_at: 1,
      updated_at: 1,
      archived_at: 14,
    };
    // 替身按真实接口语义：不带 includeArchived 时归档对象不在清单里。
    const client = {
      listBots: vi.fn(async (_projectId: string, includeArchived = false) =>
        includeArchived ? [archivedBot] : [],
      ),
      listNodes: vi.fn(async (includeArchived = false) => (includeArchived ? [archivedNode] : [])),
      listNodeCapabilities: vi.fn(async () => []),
      listBindings: vi.fn(async (_projectId: string, includeArchived = false) =>
        includeArchived ? [archivedBinding] : [],
      ),
      listRepositories: vi.fn(async (_projectId: string, includeArchived = false) =>
        includeArchived ? [archivedRepo] : [],
      ),
    } as unknown as LuWuClient;
    const view = render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "bot", projectId: "proj-1", botId: "bot-1" }}
        onClose={vi.fn()}
      />,
    );
    let dialog = await screen.findByRole("dialog", { name: "Bot 速览" });
    await waitFor(() => expect(within(dialog).getByText("实现 Bot")).toBeTruthy());
    expect(within(dialog).getByText("已归档")).toBeTruthy();
    expect(within(dialog).queryByText("没有找到这个 Bot。")).toBeNull();

    view.rerender(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "node", nodeId: "node-1" }}
        onClose={vi.fn()}
      />,
    );
    dialog = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(dialog).getByText("本机节点")).toBeTruthy());
    expect(within(dialog).getByText("已归档")).toBeTruthy();
    expect(within(dialog).queryByText("没有找到这个节点。")).toBeNull();
    // 归档节点不出现观测检查写入口。
    expect(within(dialog).queryByRole("button", { name: "发起观测检查" })).toBeNull();

    view.rerender(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "binding", projectId: "proj-1", bindingId: "bind-1" }}
        onClose={vi.fn()}
      />,
    );
    dialog = await screen.findByRole("dialog", { name: "绑定速览" });
    await waitFor(() => expect(within(dialog).getByText("/srv/luwu/repo")).toBeTruthy());
    // 归档绑定同样解析出逻辑仓库与节点名（不是裸 ID），并标明已归档。
    expect(within(dialog).getByText("luwu/core")).toBeTruthy();
    expect(within(dialog).getByText("本机节点")).toBeTruthy();
    expect(within(dialog).getByText("已归档")).toBeTruthy();
    expect(within(dialog).queryByText("没有找到这个绑定。")).toBeNull();

    view.rerender(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "repo", projectId: "proj-1", repoId: "repo-1" }}
        onClose={vi.fn()}
      />,
    );
    dialog = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    await waitFor(() => expect(within(dialog).getByText("luwu/core")).toBeTruthy());
    expect(within(dialog).getByText("已归档")).toBeTruthy();
    expect(within(dialog).queryByText("没有找到这个逻辑仓库。")).toBeNull();
  });

  it("逻辑仓库速览：逻辑键、默认基线与修订", async () => {
    const client = { listRepositories: vi.fn(async () => [repo]) } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "repo", projectId: "proj-1", repoId: "repo-1" }}
        onClose={vi.fn()}
      />,
    );
    const dialog = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    await waitFor(() => expect(within(dialog).getByText("luwu/core")).toBeTruthy());
    expect(within(dialog).getByText("main")).toBeTruthy();
    expect(within(dialog).getByText("4")).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "复制 repo-1 ID" })).toBeTruthy();
  });

  it("关闭按钮把关闭交给 onClose", async () => {
    const onClose = vi.fn();
    const client = { listRepositories: vi.fn(async () => [repo]) } as unknown as LuWuClient;
    render(
      <EntityPeekDrawer
        client={client}
        target={{ kind: "repo", projectId: "proj-1", repoId: "repo-1" }}
        onClose={onClose}
      />,
    );
    const dialog = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    fireEvent.click(within(dialog).getByRole("button", { name: "关闭" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
