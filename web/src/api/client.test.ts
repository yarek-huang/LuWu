import { describe, expect, it } from "vitest";

import { ApiFailure, LuWuClient } from "./client";

// 这一组用例只验证客户端外壳的安全边界：写动作一定带 CSRF 与幂等键，修订只在
// 调用方给出时才发 If-Match（没有修订的写就是盲写，服务端会拒），并且不改写
// 服务端返回的字段。

type Call = { url: string; init: RequestInit & { headers: Record<string, string> } };

function fakeFetch(data: unknown, calls: Call[]): typeof fetch {
  return (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), init: init as Call["init"] });
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ data, request_id: "req-1" }),
    } as unknown as Response;
  }) as unknown as typeof fetch;
}

function clientWith(data: unknown): { client: LuWuClient; calls: Call[] } {
  const calls: Call[] = [];
  const client = new LuWuClient({ fetchImpl: fakeFetch(data, calls) });
  client.setCSRF("csrf-1");
  return { client, calls };
}

describe("客户端的写边界", () => {
  it("改名带 If-Match、CSRF 与幂等键", async () => {
    const { client, calls } = clientWith({ project: { id: "p1", name: "新名字", revision: 8 } });
    await client.renameProject("p1", "新名字", 7);

    expect(calls[0]?.url).toBe("/api/v1/projects/p1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("7");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ name: "新名字" });
  });

  it("没有修订的写不发 If-Match：不冒充带修订的请求", async () => {
    const { client, calls } = clientWith({ dispatch: { run_id: "run-1" } });
    await client.dispatch("asg-1", { preflight_id: "pf-1", plan_digest: "dig", confirmed: true });

    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      preflight_id: "pf-1",
      plan_digest: "dig",
      confirmed: true,
    });
  });

  it("预检带分工修订，路径与既有接口一致", async () => {
    const { client, calls } = clientWith({ preflight: { preflight_id: "pf-1" } });
    await client.createPreflight("asg-1", { note: "第一次" }, 4);

    expect(calls[0]?.url).toBe("/api/v1/assignments/asg-1/preflights");
    expect(calls[0]?.init.headers["If-Match"]).toBe("4");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ note: "第一次" });
  });

  it("读动作不带幂等键与 If-Match", async () => {
    const { client, calls } = clientWith({ run: { run_id: "run-1" } });
    await client.getRun("run-1");

    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
  });

  it("节点自报的请求体如实带上自报内容", async () => {
    const { client, calls } = clientWith({ check: { id: "cap-1" }, trusted: false, identity_state: "unverified" });
    await client.nodeCheck("node-1", {
      mode: "self_report",
      self_report: {
        claimed_version: "0.4.0",
        claimed_generation: 3,
        claimed_tools: [{ name: "codex", version: "1.2", available: true }],
      },
    });

    expect(calls[0]?.url).toBe("/api/v1/nodes/node-1/checks");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      mode: "self_report",
      self_report: {
        claimed_version: "0.4.0",
        claimed_generation: 3,
        claimed_tools: [{ name: "codex", version: "1.2", available: true }],
      },
    });
  });

  it("验收通过带 review_token 与任务修订", async () => {
    const { client, calls } = clientWith({ acceptance: { task_id: "task-1" }, task_state: "accepted" });
    await client.decideAcceptance("task-1", { decision: "pass", reason: "核对过", review_token: "tok-1" }, 5);

    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/acceptance");
    expect(calls[0]?.init.headers["If-Match"]).toBe("5");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      decision: "pass",
      reason: "核对过",
      review_token: "tok-1",
    });
  });
});

describe("管理员口令登录与口令管理", () => {
  const sessionInfo = {
    session_id: "ses-1",
    actor_id: "act-1",
    csrf_token: "csrf-from-login",
    expires_at: 2_000_000,
    mode: "active",
    read_only: false,
    password_enabled: true,
  };

  it("sessionMethods 走 GET，不带 CSRF 与幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: true, mode: "active", read_only: false });
    const methods = await client.sessionMethods();

    expect(methods).toEqual({ password_enabled: true, mode: "active", read_only: false });
    expect(calls[0]?.url).toBe("/api/v1/session/methods");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
  });

  it("loginWithPassword 走正文 POST，不带 CSRF 与幂等键，成功后保存返回的 CSRF", async () => {
    const calls: Call[] = [];
    const client = new LuWuClient({ fetchImpl: fakeFetch(sessionInfo, calls) });
    // 即便客户端手里已有旧令牌，口令登录也不该带 CSRF。
    client.setCSRF("stale-csrf");

    const info = await client.loginWithPassword("correct horse battery");

    expect(info.csrf_token).toBe("csrf-from-login");
    expect(calls[0]?.url).toBe("/api/v1/session/password");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ password: "correct horse battery" });

    // 之后的写动作带上刚换回来的 CSRF 令牌。
    await client.logout();
    expect(calls[1]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-from-login");
  });

  it("setPassword 首次设置只传新口令，带 CSRF、不带幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: true, updated_at: 123 });
    const result = await client.setPassword("a-long-enough-password");

    expect(result).toEqual({ password_enabled: true, updated_at: 123 });
    expect(calls[0]?.url).toBe("/api/v1/session/password");
    expect(calls[0]?.init.method).toBe("PUT");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ new_password: "a-long-enough-password" });
  });

  it("setPassword 修改已有口令时同时传当前口令", async () => {
    const { client, calls } = clientWith({ password_enabled: true, updated_at: 456 });
    await client.setPassword("new-password-123", "old-password-123");

    expect(calls[0]?.init.method).toBe("PUT");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      current_password: "old-password-123",
      new_password: "new-password-123",
    });
  });

  it("clearPassword 走 POST /clear，带 CSRF、不带幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: false });
    const result = await client.clearPassword("old-password-123");

    expect(result).toEqual({ password_enabled: false });
    expect(calls[0]?.url).toBe("/api/v1/session/password/clear");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ current_password: "old-password-123" });
  });
});

describe("#65 闲置后端接口补齐：路径、动词、If-Match 与响应解包", () => {
  it("health 走 GET，不带 CSRF 与幂等键，直接返回健康报告", async () => {
    const report = {
      status: "ok",
      mode: "active",
      read_only: false,
      installation_id: "inst-1",
      schema_version: 10,
      version: "0.2.1",
    };
    const { client, calls } = clientWith(report);

    const got = await client.health();

    expect(got).toEqual(report);
    expect(calls[0]?.url).toBe("/api/v1/health");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
  });

  it("activateInstallation 走 POST /control/activation，正文带 confirm 与 reason", async () => {
    const activated = { installation_id: "inst-1", mode: "active", read_only: false, activated_at: 11 };
    const { client, calls } = clientWith(activated);

    const got = await client.activateInstallation("现场已核对");

    expect(got).toEqual(activated);
    expect(calls[0]?.url).toBe("/api/v1/control/activation");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ confirm: true, reason: "现场已核对" });
  });

  it("updateNode 走 PATCH /nodes/{id}，带 If-Match 与展示字段", async () => {
    const { client, calls } = clientWith({ node: { id: "node-1", revision: 3 } });

    const got = await client.updateNode("node-1", { display_name: "新名字", allowed_root: "/srv/x" }, 2);

    expect(got).toEqual({ id: "node-1", revision: 3 });
    expect(calls[0]?.url).toBe("/api/v1/nodes/node-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("2");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ display_name: "新名字", allowed_root: "/srv/x" });
  });

  it("updateBot 只发送给出的字段，带 If-Match", async () => {
    const { client, calls } = clientWith({ bot: { id: "bot-1", revision: 5 } });

    const got = await client.updateBot("bot-1", { enabled: false }, 4);

    expect(got).toEqual({ id: "bot-1", revision: 5 });
    expect(calls[0]?.url).toBe("/api/v1/bots/bot-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("4");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ enabled: false });
  });

  it("updateTask 走 PATCH /tasks/{id}，带 If-Match 并解包 task", async () => {
    const updated = { id: "task-1", title: "改过的标题", revision: 4 };
    const { client, calls } = clientWith({ task: updated });

    const got = await client.updateTask(
      "task-1",
      {
        title: "改过的标题",
        goal: "新目标",
        acceptance_items: [
          { stable_key: "k1", text: "验收项一", required: true, verification_method: "automated_test", change_reason: "补充" },
        ],
        reason: "补验收项",
      },
      3,
    );

    expect(got).toEqual(updated);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("3");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      title: "改过的标题",
      goal: "新目标",
      acceptance_items: [
        { stable_key: "k1", text: "验收项一", required: true, verification_method: "automated_test", change_reason: "补充" },
      ],
      reason: "补验收项",
    });
  });

  it("updateAssignment 走 PATCH /assignments/{id}，带 If-Match 与前置条件", async () => {
    const updated = { id: "asg-1", revision: 3 };
    const { client, calls } = clientWith({ assignment: updated });

    const got = await client.updateAssignment(
      "asg-1",
      {
        binding_id: "bind-1",
        goal: "补绑后继续",
        prerequisites: [{ kind: "upstream_delivered", upstream_assignment_id: "asg-0" }],
        reason: "补绑仓库",
      },
      2,
    );

    expect(got).toEqual(updated);
    expect(calls[0]?.url).toBe("/api/v1/assignments/asg-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("2");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      binding_id: "bind-1",
      goal: "补绑后继续",
      prerequisites: [{ kind: "upstream_delivered", upstream_assignment_id: "asg-0" }],
      reason: "补绑仓库",
    });
  });

  it("releaseBotSlot 走 POST /runs/{id}/bot-slot-releases，正文带计费风险确认", async () => {
    const release = {
      release_id: "rel-1",
      run_id: "run-1",
      isolation_id: "iso-1",
      reason: "用户确认释放",
      released_at: 99,
      assignment_still_occupied: true,
      old_process_risk: true,
    };
    const { client, calls } = clientWith({ bot_slot_release: release });

    const got = await client.releaseBotSlot("run-1", { reason: "用户确认释放", billing_risk_acknowledged: true });

    expect(got).toEqual(release);
    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/bot-slot-releases");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      reason: "用户确认释放",
      billing_risk_acknowledged: true,
    });
  });

  it("listMaterials 与 createMaterial 对准项目材料接口", async () => {
    const { client, calls } = clientWith({
      materials: [{ id: "mat-1", name: "约定", current_revision: 1 }],
      project_id: "proj-1",
    });

    const list = await client.listMaterials("proj-1");
    expect(list).toHaveLength(1);
    expect(list[0]?.id).toBe("mat-1");
    expect(calls[0]?.url).toBe("/api/v1/projects/proj-1/materials");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();

    const second = clientWith({ material: { id: "mat-1", name: "约定", current_revision: 1 } });
    const created = await second.client.createMaterial("proj-1", {
      name: "约定",
      scope: "project",
      sensitivity: "normal",
      content: "内容",
    });
    expect(created.id).toBe("mat-1");
    expect(second.calls[0]?.url).toBe("/api/v1/projects/proj-1/materials");
    expect(second.calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(second.calls[0]?.init.body))).toEqual({
      name: "约定",
      scope: "project",
      sensitivity: "normal",
      content: "内容",
    });
  });

  it("createMaterialVersion 带 If-Match，解包新版本与修订", async () => {
    const version = {
      revision: 2,
      content_digest: "sha256:abc",
      byte_size: 10,
      blob_ref: "blob:sha256:abc",
      confirmed_by: "act-1",
      created_at: 5,
      authorized: false,
    };
    const { client, calls } = clientWith({
      material: { id: "mat-1", current_revision: 2, sensitivity: "sensitive" },
      version,
    });

    const got = await client.createMaterialVersion("mat-1", { content: "新内容", note: "补充" }, 1);

    expect(got).toEqual({ materialId: "mat-1", currentRevision: 2, version });
    expect(calls[0]?.url).toBe("/api/v1/materials/mat-1/versions");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("1");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ content: "新内容", note: "补充" });
  });

  it("authorizeMaterialVersion 对准版本级授权路由", async () => {
    const auth = { material_id: "mat-1", revision: 2, authorized: true, content_digest: "sha256:abc", authorized_by: "act-1" };
    const { client, calls } = clientWith(auth);

    const got = await client.authorizeMaterialVersion("mat-1", 2, { granted: true, reason: "本轮联测需要" });

    expect(got).toEqual(auth);
    expect(calls[0]?.url).toBe("/api/v1/materials/mat-1/versions/2/authorization");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ granted: true, reason: "本轮联测需要" });
  });

  it("acceptanceInputSuggestions 走 GET，解包建议、修订与依据", async () => {
    const { client, calls } = clientWith({
      suggestions: [{ item_id: "item-1", stable_key: "k1", recommended_repos: ["repo-1"] }],
      task_revision: 6,
      basis: "all_project_repos",
    });

    const got = await client.acceptanceInputSuggestions("task-1");

    expect(got.suggestions).toHaveLength(1);
    expect(got.taskRevision).toBe(6);
    expect(got.basis).toBe("all_project_repos");
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/acceptance-input-suggestions");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
  });

  it("createCandidateSet 带任务 If-Match 并解包 candidate_set", async () => {
    const set = { id: "set-1", task_id: "task-1", revision: 1, task_revision: 7, entries: [] };
    const { client, calls } = clientWith({ candidate_set: set });

    const got = await client.createCandidateSet(
      "task-1",
      {
        reason: "首版候选",
        entries: [
          {
            repo_id: "repo-1",
            commit_algorithm: "sha1",
            commit_oid: "a".repeat(40),
            origin: "direct_delivery",
            sources: [{ delivery_id: "del-1", adoption: "full" }],
          },
        ],
      },
      6,
    );

    expect(got).toEqual(set);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/candidate-sets");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("6");
    expect(JSON.parse(String(calls[0]?.init.body)).entries[0]).toEqual({
      repo_id: "repo-1",
      commit_algorithm: "sha1",
      commit_oid: "a".repeat(40),
      origin: "direct_delivery",
      sources: [{ delivery_id: "del-1", adoption: "full" }],
    });
  });

  it("checkCandidateAvailability 与 checkDeliveryAvailability 分别对准候选与交付路由", async () => {
    const input = {
      target_node_id: "node-1",
      commit_algorithm: "sha1",
      commit_oid: "a".repeat(40),
      method: "node_git_cat_file",
      source: "node_observed",
      result: "available",
      proof_ref: "sim:cat-file",
    };
    const candidateCheck = { id: "chk-1", candidate_id: "cand-1", proves_availability: true };
    const { client, calls } = clientWith({ availability_check: candidateCheck });

    const got = await client.checkCandidateAvailability("cand-1", input);
    expect(got).toEqual(candidateCheck);
    expect(calls[0]?.url).toBe("/api/v1/candidates/cand-1/availability-checks");
    expect(calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual(input);

    const deliveryCheck = { id: "chk-2", delivery_id: "del-1", proves_availability: true };
    const second = clientWith({ availability_check: deliveryCheck });
    const gotDelivery = await second.client.checkDeliveryAvailability("del-1", input);
    expect(gotDelivery).toEqual(deliveryCheck);
    expect(second.calls[0]?.url).toBe("/api/v1/deliveries/del-1/availability-checks");
    expect(second.calls[0]?.init.method).toBe("POST");
  });

  it("createEvidence 解包证据、冲突 ID 与任务修订", async () => {
    const evidence = { id: "ev-1", result: "fail", validity: "current", items: [], materials: [] };
    const { client, calls } = clientWith({ evidence, conflict_ids: ["cf-1"], task_revision: 9 });

    const got = await client.createEvidence("task-1", {
      source_kind: "automation_run",
      verification_method: "automated_test",
      result: "fail",
      items: [{ item_id: "item-1" }],
      repos: [{ repo_id: "repo-1", commit_algorithm: "sha1", commit_oid: "b".repeat(40) }],
    });

    expect(got.evidence).toEqual(evidence);
    expect(got.conflictIds).toEqual(["cf-1"]);
    expect(got.taskRevision).toBe(9);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/evidence");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body)).items).toEqual([{ item_id: "item-1" }]);
  });

  it("reviewEvidenceConflict 带任务 If-Match 并解包已复核的冲突", async () => {
    const conflict = { id: "cf-1", item_id: "item-1", state: "resolved", members: ["ev-1", "ev-2"] };
    const { client, calls } = clientWith({ conflict });

    const got = await client.reviewEvidenceConflict(
      "task-1",
      "cf-1",
      { decision: "superseded_by_retest", reason: "复测通过", replacement_evidence_id: "ev-3" },
      8,
    );

    expect(got).toEqual(conflict);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/evidence-conflicts/cf-1/reviews");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("8");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      decision: "superseded_by_retest",
      reason: "复测通过",
      replacement_evidence_id: "ev-3",
    });
  });

  it("eventsTicket 走 POST /streams/tickets，kind 为 events，可带 signal", async () => {
    const ticket = { ticket_id: "tkt-1", ticket: "secret", kind: "events", expires_at: 5, path: "/api/v1/events/ws" };
    const { client, calls } = clientWith({ ticket });
    const controller = new AbortController();

    const got = await client.eventsTicket(controller.signal);

    expect(got).toEqual(ticket);
    expect(calls[0]?.url).toBe("/api/v1/streams/tickets");
    expect(calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ kind: "events" });
    expect(calls[0]?.init.signal).toBe(controller.signal);
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
  });
});

describe("#97 v0.2.5 运行控制与受管包接口：路径、动词、头、正文与响应解析", () => {
  const stopResult = {
    run_id: "run-1",
    stop_intent_id: "si-1",
    action: "terminate",
    state: "requested",
    released: false,
    detail: "已记录停止意图，等待远端确认",
  };

  it("stopRun 走 POST /runs/{id}/stop，带 If-Match、CSRF 与幂等键，正文只含 action 与 reason", async () => {
    const { client, calls } = clientWith(stopResult);

    const got = await client.stopRun("run-1", { action: "terminate", reason: "用户确认终止", revision: 7 });

    expect(got).toEqual(stopResult);
    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/stop");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("7");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ action: "terminate", reason: "用户确认终止" });
  });

  it("stopRun 不带 revision 时不发 If-Match（不冒充带修订的写），仍带幂等键；interrupt 原样发送", async () => {
    const { client, calls } = clientWith({ ...stopResult, action: "interrupt", state: "confirmed", released: true });
    const got = await client.stopRun("run/2", { action: "interrupt", reason: "只中断输入" });

    expect(got.state).toBe("confirmed");
    expect(got.released).toBe(true);
    expect(calls[0]?.url).toBe("/api/v1/runs/run%2F2/stop");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ action: "interrupt", reason: "只中断输入" });
  });

  it("stopRun 把 409 冲突按 ApiFailure 原样抛出，带上服务端错误码与说明", async () => {
    const calls: Call[] = [];
    const client = new LuWuClient({
      fetchImpl: rejectingFetch(
        409,
        { code: "RUN_STATE_CONFLICT", message: "执行已隔离，不能再发停止请求", retryable: false },
        calls,
      ),
    });
    client.setCSRF("csrf-1");

    const failure = await client.stopRun("run-1", { action: "terminate", reason: "重试", revision: 3 }).then(
      () => null,
      (err: unknown) => err,
    );

    expect(failure).toBeInstanceOf(ApiFailure);
    expect((failure as ApiFailure).status).toBe(409);
    expect((failure as ApiFailure).error.code).toBe("RUN_STATE_CONFLICT");
    expect((failure as ApiFailure).error.retryable).toBe(false);
    expect((failure as ApiFailure).message).toBe("执行已隔离，不能再发停止请求");
    expect(calls[0]?.init.headers["If-Match"]).toBe("3");
  });

  it("inspectRunWorktree 走 POST /runs/{id}/worktree-inspect，无请求体字段，原样返回工作树现场", async () => {
    const inspect = {
      run_id: "run-1",
      worktree: {
        canonical_path: "/srv/luwu/repo",
        branch: "luwu/run-1",
        head_oid: "a".repeat(40),
        head_algorithm: "sha1",
        head_subject: "初始提交",
        dirty: false,
        entries: [],
        checked: true,
        observed_at: 1700000000000,
        state: "present",
        cleaned_at: 0,
        cleaned: false,
      },
    };
    const { client, calls } = clientWith(inspect);

    const got = await client.inspectRunWorktree("run-1");

    expect(got).toEqual(inspect);
    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/worktree-inspect");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({});
  });

  it("cleanupRunWorktree 走 POST /runs/{id}/worktree-cleanup，带 If-Match 与幂等键，正文只含 reason", async () => {
    const cleaned = {
      run_id: "run-1",
      cleaned: true,
      canonical_path: "/srv/luwu/repo",
      branch: "luwu/run-1",
      head_oid: "b".repeat(40),
      branch_deleted: true,
    };
    const { client, calls } = clientWith(cleaned);

    const got = await client.cleanupRunWorktree("run-1", { reason: "现场已核对", revision: 4 });

    expect(got).toEqual(cleaned);
    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/worktree-cleanup");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("4");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ reason: "现场已核对" });
  });

  it("fetchManagedPackage 走 POST /managed-nodes/packages/fetch，带幂等键，正文五个字段一字不差", async () => {
    const fetched = {
      package: {
        name: "hc",
        os: "linux",
        arch: "amd64",
        version: "0.1.23",
        sha256: "c".repeat(64),
        path: "/managed/packages/linux-amd64/hc",
        size: 1024,
        available: true,
        source: "remote",
        source_url: "https://example.test/hc-linux-amd64",
        fetched_at: 1700000001000,
      },
      source_url: "https://example.test/hc-linux-amd64",
      fetched_at: 1700000001000,
      reused: false,
    };
    const { client, calls } = clientWith(fetched);
    const input = {
      name: "hc",
      arch: "amd64",
      version: "0.1.23",
      url: "https://example.test/hc-linux-amd64",
      sha256: "c".repeat(64),
    };

    const got = await client.fetchManagedPackage(input);

    expect(got).toEqual(fetched);
    expect(calls[0]?.url).toBe("/api/v1/managed-nodes/packages/fetch");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual(input);
  });

  it("fetchManagedPackage 解包 reused 提示与可选字段，并把 422/502 错误原样抛出", async () => {
    const { client } = clientWith({
      package: { name: "git", arch: "arm64", version: "2.45.0", available: true },
      source_url: "https://example.test/git-arm64",
      fetched_at: 1700000002000,
      reused: true,
    });
    const got = await client.fetchManagedPackage({
      name: "git",
      arch: "arm64",
      version: "2.45.0",
      url: "https://example.test/git-arm64",
      sha256: "d".repeat(64),
    });
    expect(got.reused).toBe(true);
    expect(got.package.name).toBe("git");
    expect(got.fetched_at).toBe(1700000002000);

    const calls: Call[] = [];
    const failing = new LuWuClient({
      fetchImpl: rejectingFetch(
        422,
        { code: "INVALID_PACKAGE_URL", message: "URL 必须是 https:// 且不含账号信息", retryable: false },
        calls,
      ),
    });
    const failure = await failing
      .fetchManagedPackage({ name: "hc", arch: "amd64", version: "0.1.23", url: "http://x", sha256: "e".repeat(64) })
      .then(() => null, (err: unknown) => err);
    expect(failure).toBeInstanceOf(ApiFailure);
    expect((failure as ApiFailure).status).toBe(422);
    expect((failure as ApiFailure).error.code).toBe("INVALID_PACKAGE_URL");
  });

  it("getManagedNodes 同时给出包名清单与完整目录项（来源、URL、抓取时间与可用性）", async () => {
    const packageRow = (over: Record<string, unknown>) => ({
      name: "hc",
      os: "linux",
      arch: "amd64",
      version: "0.1.23",
      sha256: "f".repeat(64),
      available: true,
      ...over,
    });
    const { client } = clientWith({
      enabled: true,
      profiles: [],
      jobs: [],
      packages: [
        packageRow({ source: "remote", source_url: "https://example.test/hc-amd64", fetched_at: 1700000000000 }),
        packageRow({ name: "git", arch: "amd64", available: false, detail: "预置包文件不存在" }),
        "codex",
      ],
    });

    const view = await client.getManagedNodes();

    expect(view.packages).toEqual(["hc", "git", "codex"]);
    expect(view.package_details).toHaveLength(3);
    expect(view.package_details?.[0]).toMatchObject({
      name: "hc",
      arch: "amd64",
      source: "remote",
      source_url: "https://example.test/hc-amd64",
      fetched_at: 1700000000000,
      available: true,
    });
    expect(view.package_details?.[1]).toMatchObject({ name: "git", available: false, detail: "预置包文件不存在" });
    expect(view.package_details?.[1]?.source).toBeUndefined();
    // 旧替身给的裸字符串只保留名字，不编造来源或可用性。
    expect(view.package_details?.[2]).toEqual({ name: "codex" });
  });

  it("acceptanceReview 原样带回可选 availability_checks，缺字段时不报错", async () => {
    const base = {
      review: {
        task_id: "task-1",
        task_revision: 3,
        scope_revision: 1,
        candidate_set_revision: 1,
        items: [],
        blockers: [],
        acceptable: true,
        stale_evidence_ids: [],
        changed_inputs: [],
        review_token: "tok-1",
        sections: {},
      },
      review_token: "tok-1",
      task_revision: 3,
      task_state: "open",
      snapshots: { count: 0, ids: [] },
      decisions: [],
    };
    const checks = [
      {
        id: "chk-1",
        delivery_id: "del-1",
        target_node_id: "node-1",
        commit_algorithm: "sha1",
        commit_oid: "a".repeat(40),
        method: "node_git_cat_file",
        result: "available",
        source: "node_observed",
        checked_at: 1700000000000,
        proves_availability: true,
      },
    ];
    const withChecks = clientWith({ ...base, availability_checks: checks });
    const got = await withChecks.client.acceptanceReview("task-1");
    expect(got.availability_checks).toEqual(checks);
    expect(withChecks.calls[0]?.url).toBe("/api/v1/tasks/task-1/acceptance-review");

    const withoutChecks = clientWith(base);
    const plain = await withoutChecks.client.acceptanceReview("task-1");
    expect(plain.availability_checks).toBeUndefined();
  });
});

describe("首条指令投递（#98）", () => {
  it("deliverFirstInstruction 走 POST 写约定（CSRF + 幂等键，不带 If-Match），原样带回归执", async () => {
    const delivery = {
      run_id: "run-1",
      claimed: false,
      already_claimed: false,
      state: "",
      verdict: "not_ready",
      reasons: ["status_not_reported"],
      refused_by: "",
      sent: false,
      work_started_reported: null,
      target_address: "node-1:pty/3",
      detail: "会话还没有自报就绪状态",
      may_redeliver: false,
    };
    const { client, calls } = clientWith({ run: { run_id: "run-1", revision: 5 }, instruction_delivery: delivery });
    const result = await client.deliverFirstInstruction("run-1");

    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/first-instruction-deliveries");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    // 回执的 verdict / reasons / detail 一字不改地交给页面。
    expect(result.delivery).toEqual(delivery);
    expect(result.run).toEqual({ run_id: "run-1", revision: 5 });
  });

  it("deliverFirstInstruction 对 runId 做路径转义，并把已投递回执原样带回", async () => {
    const delivery = {
      run_id: "run/1",
      claimed: true,
      already_claimed: false,
      state: "claimed",
      verdict: "ready",
      reasons: ["agent_reported_idle"],
      refused_by: "",
      sent: true,
      work_started_reported: false,
      target_address: "node-1:pty/1",
      detail: "",
      may_redeliver: false,
    };
    const { client, calls } = clientWith({ instruction_delivery: delivery });
    const result = await client.deliverFirstInstruction("run/1");

    expect(calls[0]?.url).toBe("/api/v1/runs/run%2F1/first-instruction-deliveries");
    expect(result.delivery.claimed).toBe(true);
    expect(result.delivery.verdict).toBe("ready");
    expect(result.run).toBeUndefined();
  });
});

/** rejectingFetch 模拟服务端错误信封：非 2xx 响应里带 error，客户端应抛出 ApiFailure。 */
function rejectingFetch(
  status: number,
  error: { code: string; message: string; retryable: boolean },
  calls: Call[],
): typeof fetch {
  return (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), init: init as Call["init"] });
    return {
      ok: false,
      status,
      text: async () => JSON.stringify({ error, request_id: "req-err" }),
    } as unknown as Response;
  }) as unknown as typeof fetch;
}
