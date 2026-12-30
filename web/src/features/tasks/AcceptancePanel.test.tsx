import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type {
  AcceptanceReviewView,
  AvailabilityCheckView,
  CandidateSetView,
  CandidateView,
  DeliveryView,
  EvidenceConflictView,
  EvidenceSummaryView,
  EvidenceView,
  LuWuClient,
  MaterialView,
  NodeView,
  RepositoryView,
  TaskView,
} from "../../api/client";
import { clearToasts } from "../ui/controls";
import { AcceptancePanel, type AcceptancePanelProps } from "./AcceptancePanel";

beforeEach(() => {
  clearToasts();
});

const OID_A = "a".repeat(40);
const OID_B = "b".repeat(40);

const task: TaskView = {
  id: "task-1",
  project_id: "proj-1",
  title: "多仓联测",
  goal: "多仓任务人工验收闭环",
  state: "draft",
  revision: 9,
  scope_revision: 1,
  acceptance_items: [
    {
      item_id: "item-auto",
      stable_key: "auto-pass",
      text: "自动化测试全部通过",
      required: true,
      verification_method: "automated_test",
      revision: 1,
      input_kind: "code",
      required_repos: ["repo-1"],
    },
    {
      item_id: "item-review",
      stable_key: "doc-review",
      text: "人工评审设计说明",
      required: true,
      verification_method: "manual_review",
      revision: 1,
      input_kind: "material",
      required_materials: ["mat-1"],
    },
  ],
  assignments: [{ id: "asg-1", bot_id: "bot-1", required: true, goal: "实现联测", review_state: "passed" }],
};

const repositories: RepositoryView[] = [
  { id: "repo-1", project_id: "proj-1", logical_key: "luwu-core", revision: 1, created_at: 1, updated_at: 1 },
];

const materials: MaterialView[] = [
  {
    id: "mat-1",
    project_id: "proj-1",
    scope: "project",
    name: "设计说明",
    sensitivity: "internal",
    current_revision: 3,
    created_at: 1,
    updated_at: 1,
  },
];

const nodes: NodeView[] = [
  {
    id: "node-1",
    workspace_id: "ws-1",
    display_name: "值班机",
    identity_state: "trusted",
    os: "linux",
    allowed_root: "/srv",
    revision: 1,
    created_at: 1,
    updated_at: 1,
    endpoints: [],
  },
];

const delivery: DeliveryView = {
  id: "del-1",
  assignment_id: "asg-1",
  task_id: "task-1",
  repo_id: "repo-1",
  commit_algorithm: "sha1",
  commit_oid: OID_A,
  summary: "实现联测",
  state: "passed",
  created_at: 1,
};

const candidate = (over: Partial<CandidateView> = {}): CandidateView => ({
  repo_id: "repo-1",
  candidate_id: "cand-1",
  revision: 1,
  commit_algorithm: "sha1",
  commit_oid: OID_A,
  origin: "direct_delivery",
  review_due: false,
  sources: [{ delivery_id: "del-1", adoption: "full" }],
  ...over,
});

const evidenceSummary = (over: Partial<EvidenceSummaryView> = {}): EvidenceSummaryView => ({
  id: "ev-3",
  result: "pass",
  verification_method: "automated_test",
  source_kind: "automation_run",
  validity: "current",
  confirmed_by: "act-1",
  confirmed_at: 1_700_000_000_000,
  items: [{ item_id: "item-auto", item_revision: 2 }],
  repos: [],
  materials: [],
  ...over,
});

const evidenceRecord = (over: Partial<EvidenceView> = {}): EvidenceView => ({
  id: "ev-3",
  task_id: "task-1",
  source_kind: "automation_run",
  verification_method: "automated_test",
  checked_object_ref: "",
  result: "pass",
  validity: "current",
  confirmed_by: "act-1",
  confirmed_at: 1_700_000_000_000,
  items: [{ item_id: "item-auto", item_revision: 2 }],
  materials: [],
  ...over,
});

const availabilityCheck = (over: Partial<AvailabilityCheckView> = {}): AvailabilityCheckView => ({
  id: "chk-1",
  candidate_id: "cand-1",
  target_node_id: "node-1",
  commit_algorithm: "sha1",
  commit_oid: OID_A,
  method: "node_git_cat_file",
  result: "available",
  source: "node_observed",
  checked_at: 1,
  proves_availability: true,
  ...over,
});

const conflict: EvidenceConflictView = {
  id: "conf-1",
  item_id: "item-auto",
  item_revision: 1,
  scope_ref: "scope-auto",
  state: "open",
  members: ["ev-1", "ev-2"],
};

const candidateSetView: CandidateSetView = {
  id: "cs-1",
  task_id: "task-1",
  revision: 2,
  task_revision: 10,
  reason: "联测前固定版本",
  created_at: 1,
  entries: [
    {
      repo_id: "repo-1",
      candidate_id: "cand-1",
      revision: 1,
      commit_algorithm: "sha1",
      commit_oid: OID_A,
      origin: "direct_delivery",
      sources: [{ delivery_id: "del-1", adoption: "full" }],
    },
  ],
};

const baseReview = (): AcceptanceReviewView => ({
  review: {
    task_id: "task-1",
    task_revision: 9,
    scope_revision: 1,
    candidate_set_revision: 1,
    items: [
      { item_id: "item-auto", revision: 1, required: true, satisfied: false, evidence_ids: [] },
      { item_id: "item-review", revision: 1, required: true, satisfied: false, evidence_ids: [] },
    ],
    blockers: [{ code: "ITEM_UNSATISFIED", message: "自动化测试项还没有有效证据" }],
    acceptable: false,
    stale_evidence_ids: [],
    changed_inputs: [],
    review_token: "tok-1",
    sections: {},
  },
  review_token: "tok-1",
  task_revision: 9,
  task_state: "draft",
  snapshots: { count: 0, ids: [] },
  decisions: [],
  candidates: [],
  evidence: [],
  open_conflicts: [],
});

const suggestions = [
  {
    item_id: "item-auto",
    stable_key: "auto-pass",
    revision: 2,
    verification_method: "automated_test",
    input_kind: "code",
    required_repos: ["repo-1"],
    required_materials: [],
    recommended_repos: ["repo-1"],
    basis: "docs",
  },
  {
    item_id: "item-review",
    stable_key: "doc-review",
    revision: 1,
    verification_method: "manual_review",
    input_kind: "material",
    required_repos: [],
    required_materials: ["mat-1"],
    recommended_repos: [],
    basis: "docs",
  },
];

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    getTask: vi.fn(async () => task),
    listRepositories: vi.fn(async () => repositories),
    listMaterials: vi.fn(async () => materials),
    listNodes: vi.fn(async () => nodes),
    getAssignment: vi.fn(async () => ({
      id: "asg-1",
      task_id: "task-1",
      project_id: "proj-1",
      bot_id: "bot-1",
      required: true,
      goal: "实现联测",
      expected_delivery: "联测提交",
      revision: 2,
      review_state: "passed",
      current_delivery_id: "del-1",
      prerequisites: [],
      deliveries: [delivery],
      created_at: 1,
      updated_at: 1,
    })),
    acceptanceReview: vi.fn(async () => baseReview()),
    acceptanceInputSuggestions: vi.fn(async () => ({ suggestions, taskRevision: 9, basis: "docs" })),
    createCandidateSet: vi.fn(async () => candidateSetView),
    checkCandidateAvailability: vi.fn(async () => availabilityCheck()),
    createEvidence: vi.fn(async () => ({ evidence: evidenceRecord(), conflictIds: [], taskRevision: 10 })),
    reviewEvidenceConflict: vi.fn(async () => ({ ...conflict, state: "resolved", resolved_at: 99 })),
    decideAcceptance: vi.fn(async () => ({
      acceptance: {
        task_id: "task-1",
        task_revision: 13,
        reason: "",
        snapshot_id: "snap-acc-1",
      },
      taskState: "accepted",
    })),
    reopenTask: vi.fn(async () => ({ task: { ...task, state: "draft", revision: 13 }, preservedSnapshotIds: [] })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

function renderPanel(client: LuWuClient, props: Partial<AcceptancePanelProps> = {}) {
  const onChanged = vi.fn(async () => {});
  render(
    <AcceptancePanel
      client={client}
      taskId="task-1"
      taskRevision={9}
      taskState="draft"
      onChanged={onChanged}
      {...props}
    />,
  );
  return { onChanged };
}

describe("人工验收面板：可读验收项与读模型（#67）", () => {
  it("展示 stable_key + 可读描述、验证方式、缺失仓库、候选 review_due、证据摘要与未决冲突", async () => {
    const view = baseReview();
    view.review.items = [
      {
        item_id: "item-auto",
        revision: 1,
        required: true,
        satisfied: true,
        evidence_ids: ["ev-1"],
        missing_repos: ["repo-2"],
      },
      { item_id: "item-review", revision: 1, required: false, satisfied: false, evidence_ids: [] },
    ];
    view.candidates = [candidate({ review_due: true, review_note: "新交付已登记" })];
    view.evidence = [
      evidenceSummary({
        id: "ev-1",
        verification_method: "manual_review",
        source_kind: "human_review",
        repos: [{ repo_id: "repo-1", commit_algorithm: "sha1", commit_oid: OID_A, pinned: true, proof_ok: true }],
      }),
    ];
    view.open_conflicts = [conflict];

    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);

    await waitFor(() => expect(screen.getByText("仍有阻塞，不能通过")).toBeTruthy());

    const items = screen.getByLabelText("验收项判定");
    expect(within(items).getByText("auto-pass")).toBeTruthy();
    expect(within(items).getByText("自动化测试全部通过")).toBeTruthy();
    expect(within(items).getByText(/必需 · 自动化测试 · 已满足 · 有效证据 1 条（ev-1）/)).toBeTruthy();
    expect(within(items).getByText(/缺少候选仓库：repo-2/)).toBeTruthy();
    expect(within(items).getByText("doc-review")).toBeTruthy();
    expect(within(items).getByText("人工评审设计说明")).toBeTruthy();
    expect(within(items).getByText(/可选 · 人工评审 · 未满足 · 暂无有效证据/)).toBeTruthy();
    // 裸 item_id 仍保留在次级文本里，便于核对。
    expect(within(items).getByText("· item-auto")).toBeTruthy();

    const candidates = screen.getByLabelText("当前候选版本");
    expect(within(candidates).getByText("luwu-core")).toBeTruthy();
    expect(within(candidates).getByText("待人工重新确认")).toBeTruthy();
    expect(within(candidates).getByText(/来源交付已变化：新交付已登记/)).toBeTruthy();
    expect(within(candidates).getByText(`sha1 · ${OID_A}`)).toBeTruthy();
    expect(within(candidates).getByText("来源交付：del-1（完全采纳）")).toBeTruthy();

    const evidence = screen.getByLabelText("已登记验收证据");
    expect(within(evidence).getByText("ev-1")).toBeTruthy();
    expect(within(evidence).getByText("通过")).toBeTruthy();
    expect(within(evidence).getByText(/人工评审 · 来源 人工评审记录/)).toBeTruthy();
    expect(within(evidence).getByText("有效性：当前有效")).toBeTruthy();
    expect(within(evidence).getByText(/关联验收项：auto-pass · 自动化测试全部通过/)).toBeTruthy();

    const conflicts = screen.getByLabelText("未决证据冲突");
    expect(within(conflicts).getByText("conf-1")).toBeTruthy();
    expect(within(conflicts).getByText(/验收项 auto-pass · 自动化测试全部通过/)).toBeTruthy();
    expect(within(conflicts).getByText(/互相矛盾的证据：ev-1、ev-2/)).toBeTruthy();
  });

  it("读不到任务时回退显示裸 item_id，旧客户端也不显示装配 / 登记入口", async () => {
    const client = makeClient({
      getTask: vi.fn(async () => {
        throw new Error("not found");
      }),
      listRepositories: undefined,
      listMaterials: undefined,
      listNodes: undefined,
      getAssignment: undefined,
      createCandidateSet: undefined,
      checkCandidateAvailability: undefined,
      createEvidence: undefined,
      reviewEvidenceConflict: undefined,
    });
    renderPanel(client);

    await waitFor(() => expect(screen.getByText("仍有阻塞，不能通过")).toBeTruthy());
    const items = screen.getByLabelText("验收项判定");
    expect(within(items).getByText("item-auto")).toBeTruthy();
    expect(within(items).getByText("item-review")).toBeTruthy();

    expect(screen.queryByRole("button", { name: "装配候选版本清单" })).toBeNull();
    expect(screen.queryByRole("button", { name: "登记验收证据" })).toBeNull();
    expect(screen.getByText("还没有候选版本清单")).toBeTruthy();
    expect(screen.getByText("还没有登记验收证据")).toBeTruthy();
  });

  it("任务已验收时不提供装配候选按钮（证据入口保留到归档前）", async () => {
    const view = baseReview();
    view.task_state = "accepted";
    view.task_revision = 7;
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client, { taskState: "accepted", taskRevision: 7 });

    await waitFor(() => expect(screen.getByText("仍有阻塞，不能通过")).toBeTruthy());
    expect(screen.queryByRole("button", { name: "装配候选版本清单" })).toBeNull();
    expect(screen.getByRole("button", { name: "登记验收证据" })).toBeTruthy();
  });
});

describe("候选版本清单装配（#67）", () => {
  it("从分工交付一键带入并提交候选版本清单", async () => {
    const client = makeClient();
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
    const drawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });

    fireEvent.change(within(drawer).getByLabelText("装配原因"), { target: { value: "联测前固定版本" } });
    const deliverySelect = await within(drawer).findByLabelText("候选 1 从交付带入");
    fireEvent.change(deliverySelect, { target: { value: "del-1" } });

    expect((within(drawer).getByLabelText("候选 1 逻辑仓库") as HTMLSelectElement).value).toBe("repo-1");
    expect((within(drawer).getByLabelText("候选 1 提交算法") as HTMLSelectElement).value).toBe("sha1");
    expect((within(drawer).getByLabelText("候选 1 提交对象 ID") as HTMLInputElement).value).toBe(OID_A);
    expect((within(drawer).getByLabelText("候选 1 来源类型") as HTMLSelectElement).value).toBe("direct_delivery");
    expect((within(drawer).getByLabelText("候选 1 来源 1 交付 ID") as HTMLSelectElement).value).toBe("del-1");
    expect((within(drawer).getByLabelText("候选 1 来源 1 采纳程度") as HTMLSelectElement).value).toBe("full");

    fireEvent.click(within(drawer).getByRole("button", { name: "提交候选版本清单" }));

    await waitFor(() =>
      expect(client.createCandidateSet).toHaveBeenCalledWith(
        "task-1",
        {
          reason: "联测前固定版本",
          entries: [
            {
              repo_id: "repo-1",
              commit_algorithm: "sha1",
              commit_oid: OID_A,
              origin: "direct_delivery",
              sources: [{ delivery_id: "del-1", adoption: "full" }],
            },
          ],
        },
        9,
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "装配候选版本清单" })).toBeNull());
  });

  it("Bot 集成必须关联集成交付且列在来源里，部分采纳必须写明原因与复核依据", async () => {
    const client = makeClient();
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
    const drawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });
    await within(drawer).findByLabelText("候选 1 从交付带入");

    fireEvent.change(within(drawer).getByLabelText("候选 1 逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(drawer).getByLabelText("候选 1 提交对象 ID"), { target: { value: OID_B } });
    fireEvent.change(within(drawer).getByLabelText("候选 1 来源类型"), { target: { value: "bot_integration" } });

    fireEvent.click(within(drawer).getByRole("button", { name: "提交候选版本清单" }));
    expect(await within(drawer).findByText(/必须关联集成分工的交付/)).toBeTruthy();
    expect(client.createCandidateSet).not.toHaveBeenCalled();

    fireEvent.change(within(drawer).getByLabelText("候选 1 集成交付 ID"), { target: { value: "del-1" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "添加来源交付（候选 1）" }));
    await within(drawer).findByLabelText("候选 1 来源 1 交付 ID");
    fireEvent.change(within(drawer).getByLabelText("候选 1 来源 1 交付 ID"), { target: { value: "del-1" } });
    fireEvent.change(within(drawer).getByLabelText("候选 1 来源 1 采纳程度"), { target: { value: "partial" } });

    fireEvent.click(within(drawer).getByRole("button", { name: "提交候选版本清单" }));
    expect(await within(drawer).findByText(/部分采纳，必须写明原因与复核依据/)).toBeTruthy();
    expect(client.createCandidateSet).not.toHaveBeenCalled();

    fireEvent.change(within(drawer).getByLabelText("候选 1 来源 1 部分采纳原因"), {
      target: { value: "只采纳该模块改动" },
    });
    fireEvent.change(within(drawer).getByLabelText("候选 1 来源 1 复核依据"), {
      target: { value: "reviews/del-1#1" },
    });
    fireEvent.click(within(drawer).getByRole("button", { name: "提交候选版本清单" }));

    await waitFor(() =>
      expect(client.createCandidateSet).toHaveBeenCalledWith(
        "task-1",
        {
          entries: [
            {
              repo_id: "repo-1",
              commit_algorithm: "sha1",
              commit_oid: OID_B,
              origin: "bot_integration",
              integration_delivery_id: "del-1",
              sources: [
                {
                  delivery_id: "del-1",
                  adoption: "partial",
                  reason: "只采纳该模块改动",
                  review_ref: "reviews/del-1#1",
                },
              ],
            },
          ],
        },
        9,
      ),
    );
  });

  it("服务端因任务修订变化拒绝时在抽屉里显示错误，不关闭抽屉", async () => {
    const client = makeClient({
      createCandidateSet: vi.fn(async () => {
        throw { error: { code: "REVISION_MISMATCH", message: "任务修订已变化，请重新读取后重试" } };
      }),
    });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
    const drawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });
    const deliverySelect = await within(drawer).findByLabelText("候选 1 从交付带入");
    fireEvent.change(deliverySelect, { target: { value: "del-1" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "提交候选版本清单" }));

    expect(
      await within(drawer).findByText("任务修订已变化，请重新读取后重试（REVISION_MISMATCH）"),
    ).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "装配候选版本清单" })).toBeTruthy();
  });

  it("记录节点可用性：严格区分节点观测与客户端自报", async () => {
    const view = baseReview();
    view.candidates = [candidate()];
    const client = makeClient({
      acceptanceReview: vi.fn(async () => view),
      checkCandidateAvailability: vi.fn(async (_candidateId: string, input: { method: string; result: string }) => {
        const source = input.method === "client_claim" ? "client_report" : "node_observed";
        return availabilityCheck({
          method: input.method,
          result: input.result,
          source,
          proves_availability: source === "node_observed" && input.result === "available",
        });
      }),
    });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    const candList = await screen.findByLabelText("当前候选版本");
    fireEvent.click(within(candList).getByRole("button", { name: "记录节点可用性" }));
    let dialog = await screen.findByRole("dialog", { name: "记录节点可用性" });

    expect((within(dialog).getByLabelText("目标节点") as HTMLSelectElement).value).toBe("node-1");
    expect(within(dialog).getByText(/节点观测（node_observed） · 可作为可用性证据/)).toBeTruthy();

    // 切到客户端自报：口径提示明确它不能当证据。
    fireEvent.change(within(dialog).getByLabelText("检查方式"), { target: { value: "client_claim" } });
    expect(within(dialog).getByText(/客户端自报（client_report） · 仅记录，不能作为可用性证据/)).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "记录可用性检查" }));

    await waitFor(() =>
      expect(client.checkCandidateAvailability).toHaveBeenCalledWith("cand-1", {
        target_node_id: "node-1",
        commit_algorithm: "sha1",
        commit_oid: OID_A,
        method: "client_claim",
        result: "available",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "记录节点可用性" })).toBeNull());
    expect(await screen.findByText(/已记录可用性检查/)).toBeTruthy();
    expect(screen.getByText(/available · client_report · 不能作为可用性证据/)).toBeTruthy();

    // 再开一次，用默认的 node_git_cat_file。
    fireEvent.click(within(screen.getByLabelText("当前候选版本")).getByRole("button", { name: "记录节点可用性" }));
    dialog = await screen.findByRole("dialog", { name: "记录节点可用性" });
    fireEvent.change(within(dialog).getByLabelText("检查结果"), { target: { value: "blocked" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "记录可用性检查" }));

    await waitFor(() =>
      expect(client.checkCandidateAvailability).toHaveBeenLastCalledWith("cand-1", {
        target_node_id: "node-1",
        commit_algorithm: "sha1",
        commit_oid: OID_A,
        method: "node_git_cat_file",
        result: "blocked",
      }),
    );
  });
});

describe("验收证据登记（#67）", () => {
  it("验证方式与证据来源智能联动，勾选验收项带精确修订并提交证据", async () => {
    const view = baseReview();
    view.candidates = [candidate()];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");
    await screen.findByText("auto-pass");

    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    const drawer = await screen.findByRole("dialog", { name: "登记验收证据" });

    const methodSelect = within(drawer).getByLabelText("验证方式") as HTMLSelectElement;
    const sourceSelect = within(drawer).getByLabelText("证据来源") as HTMLSelectElement;
    const optionValues = (select: HTMLSelectElement) =>
      Array.from(select.options).map((option) => option.value);

    expect(methodSelect.value).toBe("automated_test");
    expect(sourceSelect.value).toBe("automation_run");
    expect(optionValues(sourceSelect)).toEqual(["automation_run"]);

    fireEvent.change(methodSelect, { target: { value: "manual_review" } });
    expect((within(drawer).getByLabelText("证据来源") as HTMLSelectElement).value).toBe("human_review");
    expect(optionValues(within(drawer).getByLabelText("证据来源") as HTMLSelectElement)).toEqual([
      "human_review",
    ]);

    fireEvent.change(within(drawer).getByLabelText("验证方式"), { target: { value: "mixed" } });
    expect(optionValues(within(drawer).getByLabelText("证据来源") as HTMLSelectElement)).toEqual([
      "automation_run",
      "human_execution",
      "human_review",
      "mixed",
    ]);

    fireEvent.change(within(drawer).getByLabelText("验证方式"), { target: { value: "manual_test" } });
    expect((within(drawer).getByLabelText("证据来源") as HTMLSelectElement).value).toBe("human_execution");

    fireEvent.change(within(drawer).getByLabelText("验证方式"), { target: { value: "automated_test" } });
    expect((within(drawer).getByLabelText("证据来源") as HTMLSelectElement).value).toBe("automation_run");

    // 建议里的验收项修订（2）优先于任务里的旧修订（1）。
    await within(drawer).findByText(/修订 2/);

    // 打开抽屉后按验收输入建议带入推荐仓库，并挂上当前候选版本。
    await waitFor(() =>
      expect((within(drawer).getByLabelText("证据仓库 1 逻辑仓库") as HTMLSelectElement).value).toBe("repo-1"),
    );
    expect((within(drawer).getByLabelText("证据仓库 1 提交对象 ID") as HTMLInputElement).value).toBe(OID_A);
    expect((within(drawer).getByLabelText("证据仓库 1 版本来源") as HTMLSelectElement).value).toBe(
      "candidate:cand-1",
    );

    // 没勾选验收项不能提交。
    fireEvent.click(within(drawer).getByRole("button", { name: "提交验收证据" }));
    expect(await within(drawer).findByText("证据至少要回答一个验收项")).toBeTruthy();
    expect(client.createEvidence).not.toHaveBeenCalled();

    fireEvent.click(within(drawer).getByRole("checkbox", { name: /auto-pass/ }));

    // 选定仓库后自动带入当前候选的 candidate_id 与提交版本。
    fireEvent.change(within(drawer).getByLabelText("证据仓库 1 逻辑仓库"), { target: { value: "repo-1" } });
    expect((within(drawer).getByLabelText("证据仓库 1 版本来源") as HTMLSelectElement).value).toBe(
      "candidate:cand-1",
    );
    expect((within(drawer).getByLabelText("证据仓库 1 提交对象 ID") as HTMLInputElement).value).toBe(OID_A);

    fireEvent.change(within(drawer).getByLabelText("执行命令"), {
      target: { value: "npm test\nnpm run build" },
    });
    fireEvent.change(within(drawer).getByLabelText("复核报告正文"), { target: { value: "测试全部通过" } });

    fireEvent.click(within(drawer).getByRole("button", { name: "提交验收证据" }));

    await waitFor(() =>
      expect(client.createEvidence).toHaveBeenCalledWith("task-1", {
        source_kind: "automation_run",
        verification_method: "automated_test",
        result: "pass",
        items: [{ item_id: "item-auto", item_revision: 2 }],
        repos: [
          {
            repo_id: "repo-1",
            candidate_id: "cand-1",
            commit_algorithm: "sha1",
            commit_oid: OID_A,
          },
        ],
        commands: ["npm test", "npm run build"],
        report: "测试全部通过",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记验收证据" })).toBeNull());
  });
});

describe("证据冲突裁决（#67）", () => {
  it("以复测替代必须指明同验收项的替代证据（冲突成员不能当替代）", async () => {
    const view = baseReview();
    view.open_conflicts = [conflict];
    view.evidence = [
      evidenceSummary({ id: "ev-1", result: "fail", items: [{ item_id: "item-auto", item_revision: 1 }] }),
      evidenceSummary({ id: "ev-2", result: "pass", items: [{ item_id: "item-auto", item_revision: 1 }] }),
      evidenceSummary({ id: "ev-3", result: "pass", items: [{ item_id: "item-auto", item_revision: 2 }] }),
      evidenceSummary({
        id: "ev-4",
        result: "fail",
        items: [{ item_id: "item-auto", item_revision: 2 }],
      }),
    ];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    const section = await screen.findByLabelText("未决证据冲突");
    fireEvent.click(within(section).getByRole("button", { name: "裁决冲突" }));
    const dialog = await screen.findByRole("dialog", { name: "裁决证据冲突" });

    const replacementSelect = within(dialog).getByLabelText("替代证据 ID") as HTMLSelectElement;
    const optionValues = Array.from(replacementSelect.options).map((option) => option.value);
    expect(optionValues).toContain("ev-3");
    expect(optionValues).not.toContain("ev-1");
    expect(optionValues).not.toContain("ev-2");
    expect(optionValues).not.toContain("ev-4");

    fireEvent.change(within(dialog).getByLabelText("裁决原因"), { target: { value: "重跑后覆盖旧结论" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "提交裁决" }));
    expect(await within(dialog).findByText("以复测替代必须指明同验收项的替代证据")).toBeTruthy();
    expect(client.reviewEvidenceConflict).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText("替代证据 ID"), { target: { value: "ev-3" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "提交裁决" }));

    await waitFor(() =>
      expect(client.reviewEvidenceConflict).toHaveBeenCalledWith(
        "task-1",
        "conf-1",
        { decision: "superseded_by_retest", reason: "重跑后覆盖旧结论", replacement_evidence_id: "ev-3" },
        9,
      ),
    );
  });

  it("环境问题决策不需要替代证据，但必须写明原因", async () => {
    const view = baseReview();
    view.open_conflicts = [conflict];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    const section = await screen.findByLabelText("未决证据冲突");
    fireEvent.click(within(section).getByRole("button", { name: "裁决冲突" }));
    const dialog = await screen.findByRole("dialog", { name: "裁决证据冲突" });

    fireEvent.change(within(dialog).getByLabelText("裁决结论"), { target: { value: "environment_issue" } });
    expect(within(dialog).queryByLabelText("替代证据 ID")).toBeNull();

    fireEvent.click(within(dialog).getByRole("button", { name: "提交裁决" }));
    expect(await within(dialog).findByText("必须写明裁决原因")).toBeTruthy();
    expect(client.reviewEvidenceConflict).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText("裁决原因"), { target: { value: "测试机磁盘写满导致误报" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "提交裁决" }));

    await waitFor(() =>
      expect(client.reviewEvidenceConflict).toHaveBeenCalledWith(
        "task-1",
        "conf-1",
        { decision: "environment_issue", reason: "测试机磁盘写满导致误报" },
        9,
      ),
    );
  });

  it("旧报告不再适用", async () => {
    const view = baseReview();
    view.open_conflicts = [conflict];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    const section = await screen.findByLabelText("未决证据冲突");
    fireEvent.click(within(section).getByRole("button", { name: "裁决冲突" }));
    const dialog = await screen.findByRole("dialog", { name: "裁决证据冲突" });

    fireEvent.change(within(dialog).getByLabelText("裁决结论"), {
      target: { value: "report_no_longer_applicable" },
    });
    expect(within(dialog).queryByLabelText("替代证据 ID")).toBeNull();
    fireEvent.change(within(dialog).getByLabelText("裁决原因"), { target: { value: "旧报告针对旧接口" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "提交裁决" }));

    await waitFor(() =>
      expect(client.reviewEvidenceConflict).toHaveBeenCalledWith(
        "task-1",
        "conf-1",
        { decision: "report_no_longer_applicable", reason: "旧报告针对旧接口" },
        9,
      ),
    );
  });
});

describe("人工验收闭环（#67）", () => {
  it(
    "装配候选 → 记录可用性 → 登记证据 → 裁决冲突 → 带 review_token 验收通过",
    async () => {
      let currentView: AcceptanceReviewView = baseReview();
      const viewAfterCandidate: AcceptanceReviewView = {
        ...baseReview(),
        task_revision: 10,
        candidates: [candidate({ review_due: true, review_note: "新交付已登记" })],
      };
      const viewAfterEvidence: AcceptanceReviewView = {
        ...baseReview(),
        task_revision: 11,
        candidates: [candidate()],
        evidence: [evidenceSummary({ id: "ev-3", items: [{ item_id: "item-auto", item_revision: 2 }] })],
        open_conflicts: [conflict],
      };
      const satisfiedReview = baseReview();
      const viewAfterConflict: AcceptanceReviewView = {
        ...baseReview(),
        task_revision: 12,
        review_token: "tok-final",
        candidates: [candidate()],
        evidence: [evidenceSummary({ id: "ev-3", items: [{ item_id: "item-auto", item_revision: 2 }] })],
        open_conflicts: [],
        review: {
          ...satisfiedReview.review,
          task_revision: 12,
          candidate_set_revision: 2,
          items: [
            { item_id: "item-auto", revision: 2, required: true, satisfied: true, evidence_ids: ["ev-3"] },
            { item_id: "item-review", revision: 1, required: true, satisfied: false, evidence_ids: [] },
          ],
          blockers: [],
          acceptable: true,
          review_token: "tok-final",
        },
      };

      const client = makeClient({
        acceptanceReview: vi.fn(async () => currentView),
        createCandidateSet: vi.fn(async () => {
          currentView = viewAfterCandidate;
          return candidateSetView;
        }),
        checkCandidateAvailability: vi.fn(async () => availabilityCheck()),
        createEvidence: vi.fn(async () => {
          currentView = viewAfterEvidence;
          return { evidence: evidenceRecord(), conflictIds: [], taskRevision: 11 };
        }),
        reviewEvidenceConflict: vi.fn(async () => {
          currentView = viewAfterConflict;
          return { ...conflict, state: "resolved", resolved_at: 99 };
        }),
      });
      const { onChanged } = renderPanel(client);

      await screen.findByText("仍有阻塞，不能通过");
      await screen.findByText("auto-pass");

      // 1. 装配候选版本清单。
      fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
      const candidateDrawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });
      const deliverySelect = await within(candidateDrawer).findByLabelText("候选 1 从交付带入");
      fireEvent.change(deliverySelect, { target: { value: "del-1" } });
      fireEvent.click(within(candidateDrawer).getByRole("button", { name: "提交候选版本清单" }));
      await waitFor(() =>
        expect(client.createCandidateSet).toHaveBeenCalledWith(
          "task-1",
          {
            entries: [
              {
                repo_id: "repo-1",
                commit_algorithm: "sha1",
                commit_oid: OID_A,
                origin: "direct_delivery",
                sources: [{ delivery_id: "del-1", adoption: "full" }],
              },
            ],
          },
          9,
        ),
      );
      await screen.findByText("待人工重新确认");
      expect(await screen.findByText("luwu-core")).toBeTruthy();
      expect(onChanged).toHaveBeenCalledTimes(1);

      // 2. 记录候选版本的节点可用性。
      fireEvent.click(within(screen.getByLabelText("当前候选版本")).getByRole("button", { name: "记录节点可用性" }));
      const availabilityDialog = await screen.findByRole("dialog", { name: "记录节点可用性" });
      fireEvent.click(within(availabilityDialog).getByRole("button", { name: "记录可用性检查" }));
      await waitFor(() =>
        expect(client.checkCandidateAvailability).toHaveBeenCalledWith("cand-1", {
          target_node_id: "node-1",
          commit_algorithm: "sha1",
          commit_oid: OID_A,
          method: "node_git_cat_file",
          result: "available",
        }),
      );
      expect(await screen.findByText(/已记录可用性检查/)).toBeTruthy();

      // 3. 登记验收证据（自动带入候选与最近一次可用性检查）。
      fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
      const evidenceDrawer = await screen.findByRole("dialog", { name: "登记验收证据" });
      await within(evidenceDrawer).findByText(/修订 2/);
      fireEvent.click(within(evidenceDrawer).getByRole("checkbox", { name: /auto-pass/ }));
      fireEvent.change(within(evidenceDrawer).getByLabelText("证据仓库 1 逻辑仓库"), {
        target: { value: "repo-1" },
      });
      expect((within(evidenceDrawer).getByLabelText("证据仓库 1 提交对象 ID") as HTMLInputElement).value).toBe(
        OID_A,
      );
      expect(
        (within(evidenceDrawer).getByLabelText("证据仓库 1 目标节点") as HTMLSelectElement).value,
      ).toBe("node-1");
      expect(
        (within(evidenceDrawer).getByLabelText("证据仓库 1 可用性检查 ID") as HTMLInputElement).value,
      ).toBe("chk-1");
      fireEvent.change(within(evidenceDrawer).getByLabelText("复核报告正文"), {
        target: { value: "全部测试通过" },
      });
      fireEvent.click(within(evidenceDrawer).getByRole("button", { name: "提交验收证据" }));

      await waitFor(() =>
        expect(client.createEvidence).toHaveBeenCalledWith("task-1", {
          source_kind: "automation_run",
          verification_method: "automated_test",
          result: "pass",
          items: [{ item_id: "item-auto", item_revision: 2 }],
          repos: [
            {
              repo_id: "repo-1",
              candidate_id: "cand-1",
              commit_algorithm: "sha1",
              commit_oid: OID_A,
              target_node_id: "node-1",
              availability_check_id: "chk-1",
            },
          ],
          report: "全部测试通过",
        }),
      );

      // 4. 裁决未决证据冲突。
      const conflictSection = await screen.findByLabelText("未决证据冲突");
      fireEvent.click(within(conflictSection).getByRole("button", { name: "裁决冲突" }));
      const conflictDialog = await screen.findByRole("dialog", { name: "裁决证据冲突" });
      fireEvent.change(within(conflictDialog).getByLabelText("裁决原因"), {
        target: { value: "复测通过，采纳新报告" },
      });
      fireEvent.change(within(conflictDialog).getByLabelText("替代证据 ID"), { target: { value: "ev-3" } });
      fireEvent.click(within(conflictDialog).getByRole("button", { name: "提交裁决" }));

      await waitFor(() =>
        expect(client.reviewEvidenceConflict).toHaveBeenCalledWith(
          "task-1",
          "conf-1",
          { decision: "superseded_by_retest", reason: "复测通过，采纳新报告", replacement_evidence_id: "ev-3" },
          11,
        ),
      );

      // 5. 视图已刷新为可验收，带 review_token 验收通过。
      await screen.findByText("验收条件已满足");
      expect(screen.getByText("tok-final")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "验收通过" }));

      await waitFor(() =>
        expect(client.decideAcceptance).toHaveBeenCalledWith(
          "task-1",
          { decision: "pass", reason: "", review_token: "tok-final" },
          9,
        ),
      );
      expect(await screen.findByText(/已通过，快照 snap-acc-1，任务状态 已验收/)).toBeTruthy();
    },
    20000,
  );
});

describe("盲审修复（二）#72：验收面板的脏表单守卫与无障碍角色", () => {
  it("验收视图结果块带 role=region（P2-06）", async () => {
    const client = makeClient();
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");
    const viewBox = screen.getByRole("region", { name: "验收视图" });
    expect(viewBox).toBeTruthy();
  });

  it("证据登记抽屉：推荐仓库自动带入不算脏；键入后 Escape 先弹确认条，放弃后关闭", async () => {
    const view = baseReview();
    view.candidates = [candidate()];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    let drawer = await screen.findByRole("dialog", { name: "登记验收证据" });
    // 验收输入建议自动带入推荐仓库（初始值）：等它落定后按 Escape 应直接关闭，不误弹确认条。
    await waitFor(() =>
      expect((within(drawer).getByLabelText("证据仓库 1 逻辑仓库") as HTMLSelectElement).value).toBe("repo-1"),
    );
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "登记验收证据" })).toBeNull();

    // 重新打开并键入：此时是用户改动，Escape 必须先出现「表单有未保存的改动」确认条。
    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    drawer = await screen.findByRole("dialog", { name: "登记验收证据" });
    fireEvent.change(within(drawer).getByLabelText("证据备注"), { target: { value: "写了一半的备注" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "登记验收证据" })).toBeTruthy();
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "登记验收证据" })).toBeNull();
    expect(client.createEvidence).not.toHaveBeenCalled();
  });

  it("候选集装配抽屉与冲突裁决弹窗：键入后 Escape 先弹确认条，放弃后关闭", async () => {
    const view = baseReview();
    view.open_conflicts = [conflict];
    view.evidence = [
      evidenceSummary({ id: "ev-1", result: "fail" }),
      evidenceSummary({ id: "ev-2", result: "pass" }),
    ];
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client);
    await screen.findByText("仍有阻塞，不能通过");

    // 装配候选版本清单抽屉。
    fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
    const drawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });
    fireEvent.change(within(drawer).getByLabelText("装配原因"), { target: { value: "联测前固定版本" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "装配候选版本清单" })).toBeNull();
    expect(client.createCandidateSet).not.toHaveBeenCalled();

    // 证据冲突裁决弹窗。
    const section = await screen.findByLabelText("未决证据冲突");
    fireEvent.click(within(section).getByRole("button", { name: "裁决冲突" }));
    const dialog = await screen.findByRole("dialog", { name: "裁决证据冲突" });
    fireEvent.change(within(dialog).getByLabelText("裁决原因"), { target: { value: "重跑后覆盖旧结论" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "裁决证据冲突" })).toBeNull();
    expect(client.reviewEvidenceConflict).not.toHaveBeenCalled();
  });
});

// ---------------------------------------------------------------- #90：重开写入口

describe("显式重开也是写入口（#90）：归档任务 / 归档项目下不渲染", () => {
  const acceptedView = (): AcceptanceReviewView => {
    const view = baseReview();
    view.task_state = "accepted";
    return view;
  };

  it("未归档的已验收任务照旧有「显式重开」", async () => {
    const client = makeClient({ acceptanceReview: vi.fn(async () => acceptedView()) });
    renderPanel(client, { taskState: "accepted" });
    await screen.findByText("仍有阻塞，不能通过");

    expect(screen.getByRole("button", { name: "显式重开" })).toBeTruthy();
    expect(screen.getByLabelText("重开原因")).toBeTruthy();
  });

  it("归档项目下的已验收任务不渲染「显式重开」，改为只读说明", async () => {
    const client = makeClient({ acceptanceReview: vi.fn(async () => acceptedView()) });
    renderPanel(client, { taskState: "accepted", projectArchived: true });
    await screen.findByText("仍有阻塞，不能通过");

    expect(screen.queryByRole("button", { name: "显式重开" })).toBeNull();
    expect(screen.queryByLabelText("重开原因")).toBeNull();
    expect(screen.getByText(/项目已归档：验收视图只读/)).toBeTruthy();
  });

  it("已打回且任务本身归档时也不渲染「显式重开」", async () => {
    const view = baseReview();
    view.task_state = "rejected";
    const client = makeClient({ acceptanceReview: vi.fn(async () => view) });
    renderPanel(client, { taskState: "rejected", taskArchived: true });
    await screen.findByText("仍有阻塞，不能通过");

    expect(screen.queryByRole("button", { name: "显式重开" })).toBeNull();
    expect(screen.getByText(/任务已归档：验收视图只读/)).toBeTruthy();
  });
});
