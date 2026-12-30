# Issue #89（后端）：PR #89 审查意见修复

对应审查项：P1-1（归档父项目下的子对象写入与派发）、P1-2（预检未阻断归档节点/绑定/材料）、P2-3（分发信任来源释放别名漏审计）、P2-4（88-api.md 描述纠偏）。

## P1-1 归档父项目拦截子对象写入与派发

- `internal/httpapi/archived.go`
  - `liveRepository`：先调 `liveProject(projectID)`（项目不回调仓库，无递归）
  - `liveBinding`：自身归档判断后追加 `liveRepository(binding.ProjectID, binding.RepoID)`（连带项目）
  - `liveBot` / `liveMaterial`：追加 `liveProject(各自 ProjectID)`
  - `liveTask`：追加 `liveProject(task.ProjectID)`
  - 由此 `handleConfirmBinding` / `handleUpdateBindingPath` 等经 `liveBinding` 自动获得父项目与父仓库校验
- `internal/httpapi/lifecycle.go`
  - `handleDeleteRepositoryAlias`：补 `liveRepository`（归档仓库不能删别名，归档项目经其内部 `liveProject` 拦）
  - `handleUpdateRepository`：补 `liveProject`
- `internal/httpapi/credentials.go`
  - `handleListDistributionRefs`：`Store.Project` → `liveProject(ctx, Read, projectID)`，错误用 `asAPIError`
- `internal/dispatch/dispatch.go`
  - 新增 `RefuseProjectArchived = "PROJECT_ARCHIVED"`；`ReserveIn` 在 `taskStartable(task)` 之后检查 `projectArchived(ctx, tx, task.ProjectID)` → 拒绝「项目已归档，不能派发」；`RetryIn` 经 `ReserveIn` 覆盖
  - `internal/httpapi/dispatch_api.go` 的 `dispatchError` 映射 `RefuseProjectArchived` → 409 `CONFLICT`

## P1-2 预检阻断归档节点、归档绑定、归档材料

- `internal/preflight/types.go`：新增 `BlockerNodeArchived = "NODE_ARCHIVED"`、`BlockerBindingArchived = "BINDING_ARCHIVED"`、`BlockerMaterialArchived = "MATERIAL_ARCHIVED"`，及省略原因 `OmitArchived = "archived"`；`BindingInput`、`MaterialInput` 新增 `Archived bool`
- `internal/preflight/build.go`
  - 读取 `in.Node.Archived`（此前已传未用）→ `NODE_ARCHIVED`「节点已归档，不能用于新的分发」
  - `Binding.Archived` → `BINDING_ARCHIVED`「绑定已归档，不能用于新的分发」
  - `assembleMaterials`：归档材料先于授权分支处理 —— 不渲染、丢 Content、记 `OmitArchived` 省略、加 `MATERIAL_ARCHIVED`「材料已归档，不能用于新的分发」
- `internal/httpapi/preflight_api.go`
  - `BindingInput.Archived = binding.ArchivedAt != nil`
  - `resolveMaterials` 填 `Archived: material.ArchivedAt != nil`，仅 `authorized && !archived` 才读 blob（归档材料正文既不读也不进 InputSnapshot）

## P2-3 分发信任来源释放归档别名补审计

- `releaseArchivedAliases` 签名改为 `(ctx, tx, requestID, projectID, remote, actorID string, now int64)`，不再依赖 `*http.Request`
- `context.go`（确认别名）、`projects.go`（建仓库带 remote）改用 `requestID(r)`
- `provision.go` `trustDistributionSource` 新增 `requestID` 参数：`InsertRepositoryAlias` 之前先调 `releaseArchivedAliases`，释放归档仓库别名时记同一条 `repository.alias_release` 审计；store 内同事务释放随之空转，不重复审计

## P2-4 文档纠偏

- `docs/acceptance/88-api.md`：「`dispatch_api.go`：`handleDispatch` 补任务守卫」改为「`dispatch_api.go`：`handleCancelTask` 补 `liveTask`（`handleDispatch` / `handleRetry` 走 `dispatch.go` 既有 `TASK_ARCHIVED` 拒绝）」

## 测试（新增 6 个测试函数）

- `internal/httpapi/archived_parents_test.go`
  - `TestArchivedProjectClosesItsChildWrites`：归档项目下任务 PATCH / 建分工 / 建交付 / 生成预检 / 确认绑定 / 改绑定路径 / 更新仓库 / 删别名 → 均 409「…已归档」，无新任务产生
  - `TestArchivedRepositoryAliasDeleteRefused`：归档仓库删别名 409
  - `TestArchivedObjectsBlockPreflight`：归档材料 / 归档绑定 / 归档节点三子测 —— readiness 非 ready、新预检 verdict 非 ready 且含对应 blocker、归档材料正文未进预检记录
  - `TestArchivedProjectDispatchRefused`：预检就绪 → 归档项目 → 派发 409 `CONFLICT`「项目已归档，不能派发」且 runs = 0
  - `TestDistributionTrustAuditsReleasedArchivedAlias`：分发信任来源释放归档仓库别名恰好新增 1 条 `repository.alias_release` 审计
- `internal/preflight/archived_test.go`
  - `TestArchivedObjectsBlockTheAssembly`：4 子测（live 就绪；归档节点 → `NODE_ARCHIVED`；归档绑定 → `BINDING_ARCHIVED`；归档材料 → `MATERIAL_ARCHIVED` 且正文不进 `snapshot.Rendered`、列入 omissions）

验证：
- `~/sdk/go/bin/go test -p 2 ./... -count=1` → 26 包 1177 项通过（基线 1164，+13）
- `~/sdk/go/bin/go vet ./...` → 通过

### 负向自检（均恢复）
| 临时去掉 | 结果 |
| --- | --- |
| `liveTask` 里的 `liveProject(task.ProjectID)` | `TestArchivedProjectClosesItsChildWrites` 失败（归档项目下的任务 PATCH 返回 200） |
| `dispatch.ReserveIn` 的 `projectArchived` 拒绝判断 | `TestArchivedProjectDispatchRefused` 失败（归档项目派发返回 202） |

## 未覆盖 / 存疑
- `POST /api/v1/projects/{id}/distributions/refs` 的归档拒绝未单写断言（该端点走 `managedWriteGate`，需要 managed setup 夹具）；代码已改为 `liveProject`。
- 归档项目下 `handleCancelTask` / `handleRetireAssignment` 现在也会 409（走 `liveTask`）。按「归档=逻辑删除」一致处理；若产品希望归档项目仍允许取消/退役，需要单开口子。
- `handleArchiveTask/Bot/Material` 等幂等归档入口仍交给 store（与 #88 一致）。
- 归档节点子测用 `writeRaw` 直接置 `nodes.archived_at`（store 拒绝归档仍有 live binding 的节点），属夹具写法。
