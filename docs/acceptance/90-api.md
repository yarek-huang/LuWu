# Issue #90（后端）：PR #90 第二轮审查修复

对应审查项：

- **P2-1** 材料改名漏检父项目归档 —— 归档项目下既有（未归档的）材料仍可 `PATCH` 改名。
- **P2-2** 恢复接口未校验父级归档 —— 恢复绑定不查节点/仓库/项目；恢复仓库/Bot/材料/任务不查父项目。

两者是同一个判据的两面：归档 = 逻辑删除（见 `docs/acceptance/88-api.md`、`89-api.md`），父级归档后，其子对象既不可写（P2-1），也不可通过「恢复」重新变成活对象（P2-2）。

## P2-1 材料改名补 `liveMaterial`

- 文件：`internal/httpapi/lifecycle.go`
- 函数：`handleUpdateMaterial`
- 修法：在 `Store.UpdateMaterialMeta` 之前调用 `s.liveMaterial(ctx, tx, materialID)`，错误经 `lifecycleError(err)` 透出。`liveMaterial` 自身已附带 `liveProject(material.ProjectID)`（见 `internal/httpapi/archived.go`，由 #89 引入），因此这一处同时覆盖「材料自身已归档」与「父项目已归档」两种状态：前者 409「材料已归档，请先恢复后再操作」，后者 409「项目已归档，请先恢复后再操作」。
- 错误映射：`liveMaterial` 返回的是 `*apiError`，`lifecycleError` 的 `errors.As(err, &apiErr)` 分支原样透出（状态码 409 / `CONFLICT` / `with("material_id"|"project_id")` 细节保留），不落到 store 的 `ErrConflict` 文案，与本文件其他已接入 `live*` 的 handler（`handleUpdateBindingPath`、`handleRetireAssignment`、`handleDeleteRepositoryAlias`）一致。

## P2-2 恢复接口校验父级归档

原则：恢复对象本身是归档态，所以**不能**用 `liveBinding` / `liveMaterial` / `liveTask` 这类「自身归档即拒绝」的守卫（会把合法恢复也拒掉）；要查的是它的**父级**。所有拒绝都走统一形态 409 `CONFLICT`「<对象>已归档，请先恢复后再操作」，且拒绝发生在 `If-Match` 校验之前 —— 归档父级下重试多少次都不会变成别的原因码。

| 接口 | 文件:函数 | 补的守卫 |
| --- | --- | --- |
| `POST /api/v1/projects/{id}/repositories/{repoID}/restore` | `internal/httpapi/lifecycle.go:handleRestoreRepository` | `liveProject(projectID)`（在 `repositoryByIDIn` 之后、`requireIfMatch` 之前） |
| `POST /api/v1/bindings/{id}/restore` | `internal/httpapi/lifecycle.go:handleRestoreBinding` | `liveNode(binding.NodeID)` + `liveRepository(binding.ProjectID, binding.RepoID)` |
| `POST /api/v1/bots/{id}/restore` | `internal/httpapi/lifecycle.go:handleRestoreBot` | `liveProject(bot.ProjectID)` |
| `POST /api/v1/materials/{id}/restore` | `internal/httpapi/lifecycle.go:handleRestoreMaterial` | 先读 `Store.Material`（原来无读取，直接调 `RestoreMaterial`），再 `liveProject(material.ProjectID)` |
| `POST /api/v1/tasks/{id}/restore` | `internal/httpapi/lifecycle.go:handleRestoreTask` | `liveProject(task.ProjectID)` |

细节：

- `liveRepository` 内部先调 `liveProject`，所以「归档项目下恢复绑定」由它拦（文案「项目已归档」），「归档仓库下恢复绑定」由它拦（「逻辑仓库已归档」）；`liveNode` 拦「归档节点下恢复绑定」。
- 五处守卫都在事务内（`runIdempotent` 闭包）调用，读取用同一个 `tx`，与 handler 原本读对象的方式一致（绑定/Bot/任务原本就在事务内读；材料补了一次事务内读）。
- 读对象仍在守卫之前：对象不存在仍是原来的 404（`Store.Binding` / `Store.Material` / `repositoryByIDIn` 等返回 `ErrNotFound`，经 `lifecycleError` 映射 `404 NOT_FOUND`），归档父级值得 409 的语义不影响 404。
- **不拦**：`handleRestoreProject` / `handleRestoreNode`，二者没有父级；归档本身、只读详情、`include_archived=1` 列表按 #88 设计不变。

## 测试

文件：`internal/httpapi/archived_parents_test.go`（延续 #89 的写法，追加在文件末尾）。

新增测试函数 3 个、用例 11 项（3 个顶层 + 8 个子测）：

| 测试 | 覆盖 |
| --- | --- |
| `TestArchivedProjectRefusesMaterialRename` | 活项目下材料改名 200（正常路径）→ 归档项目 → 同一 `PATCH /api/v1/materials/{id}` 409 `CONFLICT` 且 detail 含「已归档」→ `include_archived=1` 列表回读材料名仍是上次成功改的「约定-未归档」（改名未落地） |
| `TestRestoreBindingRequiresLiveParents`（4 子测） | `an archived node`：先归档绑定、再归档其节点 → restore 409 且 detail 含「节点已归档」，绑定仍归档；`an archived repository`：归档绑定 + 归档仓库 → 409「逻辑仓库已归档」且绑定仍归档；`an archived project`：归档绑定 + 归档项目 → 409「项目已归档」且绑定仍归档；`live parents restore it`：父级都活 → restore 200 且 `archived_at` 清空 |
| `TestArchivedProjectRefusesChildRestores`（4 子测） | 归档项目下恢复仓库 / Bot / 材料 / 任务 → 各自 409 且 detail 含「项目已归档」，并回读断言子对象仍归档（仓库：默认列表仍不出现、归档列表仍在；Bot/材料：`include_archived=1` 列表 `archived_at != nil`；任务：`GET /tasks/{id}` 仍 `state=archived`） |

新增测试辅助（同文件）：`itemOf`（按 id 读列表项）、`mustStayArchived`、`mustBeHiddenFromLive`（仓库视图不带 `archived_at`，改用「默认列表仍消失 + 归档列表仍在」判定）、`mustNameArchived`（409 + 文案必须点名归档的**父级**）、`archiveProjectForTest`、`archiveBindingForTest`。

夹具说明：

- 绑定的归档用例复用 `newReadyFixture`：绑定被作业/分工引用（`assignments.binding_id`）时 `DELETE` 才会归档而非物理删除，fixture 的分工正好提供了这层引用；归档绑定后节点/仓库上已无 live 绑定，才能继续归档节点或仓库（store 侧 `RemoveOrArchiveNode` / `RemoveOrArchiveRepository` 对 live 绑定报 `RESOURCE_BUSY`）。
- 仓库归档用既有 `insertFinishedJob` 给仓库历史，使 `DELETE` 走归档分支而不是物理删除。

既有测试无一依赖「归档项目仍能恢复子对象」，未做改动（全量跑过确认）。

### 运行结果

- `~/sdk/go/bin/go test -p 2 ./... -count=1` → 全绿（26 个包，其中 20 个有测试并 `ok`、6 个无测试文件；`go test -v` 的 `--- PASS` 计数 1188，基线 1177，新增 11）
- `~/sdk/go/bin/go vet ./...` → 通过

### 负向自检（均恢复）

| 临时去掉 | 结果 |
| --- | --- |
| `handleUpdateMaterial` 里的 `s.liveMaterial(ctx, tx, materialID)` 守卫 | `TestArchivedProjectRefusesMaterialRename` 失败：归档项目下材料改名返回 `status=200`，名称被改成「约定-已归档」 |
| `handleRestoreBinding` 里的 `s.liveNode(ctx, tx, binding.NodeID)` 守卫 | `TestRestoreBindingRequiresLiveParents/an_archived_node` 失败：归档节点下的绑定恢复返回 `status=200`，绑定复活（`revision=3`，无 `archived_at`） |

## 未覆盖 / 存疑

- `RestoreBinding` 的 `liveRepository` 与其余四处 `liveProject` 只靠同一组用例间接覆盖（去掉 `liveRepository` 会让「归档仓库」「归档项目」两个子测失败，去掉任一 `liveProject` 会让对应子测失败），未为每一处单独做负向自检。
- 材料 `PATCH` 仍然没有 `If-Match` 前置条件（本轮不改契约）；因此新增的归档拒绝是该调用唯一的前置校验，未归档路径不受影响。
- 「归档节点下恢复绑定」用例里节点是 `DELETE` 归档而来的（归档绑定仍被 FK 引用，无法物理删除），并非所有可能的归档来源都构造到了。
- 恢复绑定成功后 store 侧对路径键冲突的 409（`CONFLICT`「绑定路径已被占用」之类）仍与归档拒绝共用 409 + `CONFLICT`，客户端区分靠 detail 文案，本轮未改。
- `handleArchiveBot` / `handleArchiveMaterial` / `handleArchiveTask`（幂等归档入口）与 `handleRetireAssignment` 的父级判定沿用 #88/#89 结论，未在本轮新增断言。
- 归档项目下 `handleDispatch` 走 `dispatch.go` 的 `PROJECT_ARCHIVED`（#89 已覆盖），本轮未重复测试。
