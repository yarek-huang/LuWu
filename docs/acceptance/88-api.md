# Issue #88（后端）：归档即逻辑删除，写入口一律拒绝归档对象

## 原则

用户定调：移除 = 删除，分为物理删除与逻辑删除，目前都是逻辑删除（归档，`archived_at`；任务为 `state='archived'`）。逻辑删除对应用来说要几乎等于物理删除：除「显示已归档列表 / 归档详情只读查看 / 恢复 / 幂等归档」外，归档对象不可作为操作目标、不可作为父级继续写、不参与业务判定。

统一拒绝形态：`409 CONFLICT`，文案「<对象>已归档，请先恢复后再操作」（对象词：节点 / 项目 / 逻辑仓库 / 绑定 / Bot / 材料 / 任务），与 store 既有 `仓库已归档，请先恢复再修改`（ErrConflict）同一口径。`Idempotency-Key` 事务闭包返回的 `*apiError` 原样透出。

## 改动

### 新增 `internal/httpapi/archived.go`
- `archivedConflict(object)`、`asAPIError(err)`、`taskArchived(task)`
- `liveNode` / `liveProject` / `liveRepository` / `liveBinding` / `liveBot` / `liveMaterial` / `liveTask`：按 id 读取，不存在走 404，归档走 409。
- 删除旧的 `repositoryInProject`（只认在用仓库、归档报 404），调用方改用 `liveRepository`。

### 接入点（按文件）
- `nodes.go`：`handleUpdateNode`、`handleAddNodeEndpoint`、`handleNodeCheck`（probe 预读 + 事务内两次）
- `projects.go`：`handleRenameProject`、`handleCreateRepository`
- `context.go`：`handleCreateBinding`（项目/节点/仓库）、`handleConfirmBinding`（绑定+节点）、`handleCreateRepositoryAlias`、`handleCreateMaterial`、`handleCreateBot`、`handleCreateMaterialVersion`、`handleMaterialAuthorization`、`handleCreateBotVersion`、`handleUpdateBot`
- `provision.go`：`handleNodeProvision`、`handleProjectDistribution`（项目/节点/仓库）、`handleRetryProvisionJob`、`recheckDistribution`（项目/仓库）
- `lifecycle.go`：`handleDeleteNodeEndpoint`、`handleUpdateNodeManagedProfile`、`handleUpdateBindingPath`（绑定+节点）
- `tasks.go`：`handleCreateTask`（项目）、`handleUpdateTask`、`handleCreateAssignment`（任务+节点/绑定链路）、`handleUpdateAssignment`、`handleCreateDelivery`（任务+仓库）、`handleDeliveryReview`、`handleRetireAssignment`、`handleCancelTask`
- `acceptance.go`：`handleCreateCandidateSet`（任务+仓库）、`handleCreateEvidence`（任务+仓库，替换原 REQUIRE_REOPEN 文本为统一「任务已归档…」）、`handleConflictReview`、`handleAcceptance`、`handleReopen`、`handleAvailabilityCheck`、`handleCandidateAvailabilityCheck`
- `preflight_api.go`：`handleCreatePreflight`；`dispatch_api.go`：`handleCancelTask` 补 `liveTask`（`handleDispatch` / `handleRetry` 走 `dispatch.go` 既有 `TASK_ARCHIVED` 拒绝，`dispatch.go` 仍是最后一道）

### 不拦（设计如此）
restore、归档/删除本身（幂等）、`GET` 只读详情、`include_archived=1` 列表、`handleCancelProvisionJob`、`handleDeleteManagedSSHKey` 现有语义、store 已自带拒绝的 `UpdateRepository` / `UpdateBotMeta` / `UpdateMaterialMeta`。

## 测试

`internal/httpapi/archived_test.go` 新增 5 条：
- `TestArchivedNodeWritesRefused`
- `TestArchivedProjectWritesRefused`
- `TestArchivedProjectDistributionRefused`
- `TestArchivedBindingMaterialBotWritesRefused`
- `TestArchivedTaskWritesRefused`

每条都断言「409 + 文案含已归档 + 对象未被改动 + 未归档仍正常」。

命令与结果：
- `~/sdk/go/bin/go test ./internal/httpapi/ -run TestArchived -count=1` → 通过
- `~/sdk/go/bin/go test -p 2 ./... -count=1` → 26 包 1164 项通过（基线 1159，新增 5 项）
- `~/sdk/go/bin/go vet ./...` → 通过

### 负向自检（均恢复）
| 临时去掉 | 结果 |
| --- | --- |
| `handleUpdateTask` 的 `liveTask` 换回 `Store.Task` | `TestArchivedTaskWritesRefused` 失败（归档任务 PATCH 变成别的拒绝码，断言不符） |
| `handleRenameProject` 的 `liveProject` 换回 `Store.Project` | `TestArchivedProjectWritesRefused` 失败（归档项目改名返回 200） |

## 未覆盖 / 存疑
- `handleDeleteRepositoryAlias`、`handleDeleteRepository`、`handleDeleteBinding`、`handleArchiveBot/Material/Task` 交给 store（幂等归档或 store 自带拒绝）。
- 材料/Bot 子写入口只查自身归档，不再追查父项目是否归档（父项目归档时新建入口已拒）。
- 托管凭据轮换、作业重试两条守卫有实现，未单独写 HTTP 回归（被其它归档守卫测试间接触及）。
