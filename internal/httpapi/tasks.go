package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ---------------------------------------------------------------------------
// Views
// ---------------------------------------------------------------------------

type taskView struct {
	ID              string                  `json:"id"`
	ProjectID       string                  `json:"project_id"`
	Title           string                  `json:"title"`
	Goal            string                  `json:"goal"`
	State           string                  `json:"state"`
	Revision        int64                   `json:"revision"`
	ScopeRevision   int64                   `json:"scope_revision"`
	AcceptanceItems []acceptanceItemView    `json:"acceptance_items"`
	Assignments     []assignmentSummaryView `json:"assignments"`
	// ActiveRunCount is the number of runs of this task that have not been
	// proven ended (ListActiveRunsByTask). It is a read model only: nothing is
	// derived from it and it never releases a slot or an assignment.
	ActiveRunCount int    `json:"active_run_count"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	ArchivedAt     *int64 `json:"archived_at,omitempty"`
}

type acceptanceItemView struct {
	ItemID             string   `json:"item_id"`
	StableKey          string   `json:"stable_key"`
	Revision           int64    `json:"revision"`
	Text               string   `json:"text"`
	Required           bool     `json:"required"`
	VerificationMethod string   `json:"verification_method"`
	InputKind          string   `json:"input_kind"`
	RequiredRepos      []string `json:"required_repos"`
	RequiredMaterials  []string `json:"required_materials"`
}

type assignmentSummaryView struct {
	ID                string  `json:"id"`
	BotID             string  `json:"bot_id"`
	BindingID         *string `json:"binding_id"`
	Required          bool    `json:"required"`
	Goal              string  `json:"goal"`
	ExpectedDelivery  string  `json:"expected_delivery"`
	Revision          int64   `json:"revision"`
	ReviewState       string  `json:"review_state"`
	CurrentDeliveryID *string `json:"current_delivery_id,omitempty"`
}

type assignmentView struct {
	ID                string                     `json:"id"`
	TaskID            string                     `json:"task_id"`
	ProjectID         string                     `json:"project_id"`
	BotID             string                     `json:"bot_id"`
	BindingID         *string                    `json:"binding_id"`
	Required          bool                       `json:"required"`
	Goal              string                     `json:"goal"`
	ExpectedDelivery  string                     `json:"expected_delivery"`
	Revision          int64                      `json:"revision"`
	ReviewState       string                     `json:"review_state"`
	CurrentDeliveryID *string                    `json:"current_delivery_id,omitempty"`
	Prerequisites     []prerequisiteView         `json:"prerequisites"`
	Runs              []assignmentRunSummaryView `json:"runs"`
	Deliveries        []deliverySummaryView      `json:"deliveries"`
	CreatedAt         int64                      `json:"created_at"`
	UpdatedAt         int64                      `json:"updated_at"`
}

// assignmentRunSummaryView is the read-only summary of one attempt of an
// assignment. It is assembled from the existing runs and bot_slot_releases
// rows: an attempt stays listed after its run is no longer active, so a refresh
// never loses the history.
type assignmentRunSummaryView struct {
	RunID           string `json:"run_id"`
	AttemptNo       int64  `json:"attempt_no"`
	Active          bool   `json:"active"`
	Phase           string `json:"phase"`
	Isolated        bool   `json:"isolated"`
	BotSlotReleased bool   `json:"bot_slot_released"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// deliverySummaryView is the read-only summary of one delivery registered for
// an assignment.
type deliverySummaryView struct {
	ID              string `json:"id"`
	AssignmentID    string `json:"assignment_id"`
	TaskID          string `json:"task_id"`
	RepoID          string `json:"repo_id"`
	CommitAlgorithm string `json:"commit_algorithm"`
	CommitOID       string `json:"commit_oid"`
	Summary         string `json:"summary"`
	LocationRef     string `json:"location_ref"`
	State           string `json:"state"`
	CreatedAt       int64  `json:"created_at"`
}

type prerequisiteView struct {
	Kind                 string  `json:"kind"`
	UpstreamAssignmentID *string `json:"upstream_assignment_id,omitempty"`
	DeliveryID           *string `json:"delivery_id,omitempty"`
	RequiredOID          *string `json:"required_oid,omitempty"`
	TargetNodeID         *string `json:"target_node_id,omitempty"`
	Note                 string  `json:"note,omitempty"`
}

// ---------------------------------------------------------------------------
// Tasks
// ---------------------------------------------------------------------------

type acceptanceItemRequest struct {
	StableKey          string   `json:"stable_key"`
	Text               string   `json:"text"`
	Required           *bool    `json:"required"`
	VerificationMethod string   `json:"verification_method"`
	InputKind          string   `json:"input_kind"`
	RequiredRepos      []string `json:"required_repos"`
	RequiredMaterials  []string `json:"required_materials"`
	ChangeReason       string   `json:"change_reason"`
}

type createTaskRequest struct {
	Title           string                  `json:"title"`
	Goal            string                  `json:"goal"`
	AcceptanceItems []acceptanceItemRequest `json:"acceptance_items"`
}

// handleCreateTask creates a task with its acceptance items. A task without at
// least one required acceptance item is refused: it would not be a complete
// acceptance unit (§4.2 "至少一验收项").
func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req createTaskRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	title, apiErr := checkName("title", req.Title)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	goal := strings.TrimSpace(req.Goal)
	if goal == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "goal 不能为空").
			with("field", "goal"))
		return
	}
	items, apiErr := validateAcceptanceItems(req.AcceptanceItems)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	required := 0
	for _, item := range items {
		if item.Required == nil || *item.Required {
			required++
		}
	}
	if required == 0 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"任务至少需要一个必需的验收项").with("field", "acceptance_items"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "task.create", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		if _, err := s.liveProject(ctx, tx, projectID); err != nil {
			return result{}, err
		}
		now := s.nowMS()
		task := sqlite.Task{
			ID: uuid.NewString(), ProjectID: projectID, OwnerActorID: sc.actorID,
			Title: title, Goal: goal, State: "draft", Revision: 1, ScopeRevision: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := s.deps.Store.InsertTask(ctx, tx, task); err != nil {
			return result{}, err
		}
		views, apiErr := s.storeAcceptanceItems(ctx, tx, task.ID, sc.actorID, items, now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if apiErr := s.appendTaskRevision(ctx, tx, task, sc.actorID, "创建任务", now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
			Action: audit.ActionTaskCreate, Result: audit.ResultOK,
			Summary: "创建任务 " + title,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.created", task.ID,
			map[string]any{"task_id": task.ID, "project_id": projectID, "revision": 1}, now); err != nil {
			return result{}, err
		}
		revision := task.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"task": taskView{
				ID: task.ID, ProjectID: projectID, Title: task.Title, Goal: task.Goal,
				State: task.State, Revision: task.Revision, ScopeRevision: task.ScopeRevision,
				AcceptanceItems: views, Assignments: []assignmentSummaryView{},
				ActiveRunCount: 0,
				CreatedAt:      now, UpdatedAt: now,
			}},
			revision: &revision,
			location: "/api/v1/tasks/" + task.ID,
		}, nil
	})
}

type updateTaskRequest struct {
	Title           string                  `json:"title"`
	Goal            string                  `json:"goal"`
	AcceptanceItems []acceptanceItemRequest `json:"acceptance_items"`
	Reason          string                  `json:"reason"`
}

// handleUpdateTask edits a task. Changing the acceptance scope creates a new
// task revision and new item revisions; the old revisions stay readable.
func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req updateTaskRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "task.update", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.liveTask(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"修改任务必须带 If-Match").with("current_revision", task.Revision)
		}
		if *in.ifMatch != task.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"任务修订已变化，请重新读取后重试").
				with("current_revision", task.Revision).with("provided_revision", *in.ifMatch)
		}
		if apiErr := s.guardAcceptedTask(task, "调整验收范围"); apiErr != nil {
			return result{}, apiErr
		}
		title := task.Title
		if strings.TrimSpace(req.Title) != "" {
			title, apiErr = checkName("title", req.Title)
			if apiErr != nil {
				return result{}, apiErr
			}
		}
		goal := task.Goal
		if strings.TrimSpace(req.Goal) != "" {
			goal = strings.TrimSpace(req.Goal)
		}
		items, apiErr := validateAcceptanceItems(req.AcceptanceItems)
		if apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		if err := s.deps.Store.UpdateTask(ctx, tx, task.ID, title, goal, task.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"任务修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		if len(items) > 0 {
			if _, apiErr := s.storeAcceptanceItems(ctx, tx, task.ID, sc.actorID, items, now); apiErr != nil {
				return result{}, apiErr
			}
		}
		updated, err := s.deps.Store.Task(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		// A revised acceptance item or a revised required input invalidates
		// exactly the evidence that depended on the old revision (§7.3).
		invalidated, apiErr := s.recomputeEvidenceValidity(ctx, tx, *updated, "task_scope", now)
		if apiErr != nil {
			return result{}, apiErr
		}
		reason := firstNonEmpty(strings.TrimSpace(req.Reason), "修订任务")
		if len(invalidated) > 0 {
			reason += "（失效证据 " + itoa(int64(len(invalidated))) + " 项）"
		}
		if apiErr := s.appendTaskRevision(ctx, tx, *updated, sc.actorID, reason, now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
			Action: audit.ActionTaskUpdate, Result: audit.ResultOK,
			Summary: "修订任务 " + updated.Title + " revision=" + itoa(updated.Revision),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.updated", task.ID,
			map[string]any{"task_id": task.ID, "revision": updated.Revision}, now); err != nil {
			return result{}, err
		}
		view, apiErr := s.taskViewOf(ctx, tx, *updated)
		if apiErr != nil {
			return result{}, apiErr
		}
		revision := updated.Revision
		return result{status: http.StatusOK, data: map[string]any{"task": view}, revision: &revision}, nil
	})
}

// storeAcceptanceItems writes the given items. An item whose stable key already
// exists gets a new revision; an item with a new key is created. A retired item
// keeps its history.
func (s *Server) storeAcceptanceItems(ctx context.Context, tx *sql.Tx, taskID, actorID string, items []acceptanceDraft, now int64) ([]acceptanceItemView, *apiError) {
	existing, err := s.deps.Store.AcceptanceItems(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	rows, err := s.deps.Store.ListAcceptanceItems(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	keyOf := map[string]string{}
	byKey := map[string]sqlite.AcceptanceItemRevision{}
	for _, row := range rows {
		keyOf[row.ID] = row.StableKey
	}
	for _, rev := range existing {
		byKey[keyOf[rev.ItemID]] = rev
	}

	for _, draft := range items {
		required := true
		if draft.Required != nil {
			required = *draft.Required
		}
		itemID := ""
		revision := int64(1)
		if current, ok := byKey[draft.StableKey]; ok {
			// An unchanged requirement keeps its revision, so its evidence stays
			// current: only a substantive change invalidates the reports that
			// depended on the old revision (§7.3).
			if sameAcceptanceRequirement(current, draft, required) {
				continue
			}
			itemID = current.ItemID
			revision = current.Revision + 1
		} else {
			item := sqlite.AcceptanceItem{
				ID: uuid.NewString(), TaskID: taskID, StableKey: draft.StableKey,
				CurrentRevision: 1, CreatedAt: now,
			}
			if err := s.deps.Store.InsertAcceptanceItem(ctx, tx, item); err != nil {
				return nil, storeError(err)
			}
			itemID = item.ID
		}
		rev := sqlite.AcceptanceItemRevision{
			ID: uuid.NewString(), ItemID: itemID, TaskID: taskID, Revision: revision,
			Text: draft.Text, Required: required, VerificationMethod: draft.VerificationMethod,
			InputKind: draft.InputKind, ChangeReason: draft.ChangeReason,
			CreatedBy: actorID, CreatedAt: now,
			RequiredRepos: draft.RequiredRepos, RequiredMaterials: draft.RequiredMaterials,
		}
		if err := s.deps.Store.InsertAcceptanceItemRevision(ctx, tx, rev); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"验收项的必需输入引用不存在").with("stable_key", draft.StableKey)
			}
			return nil, storeError(err)
		}
	}
	current, err := s.deps.Store.AcceptanceItems(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	fresh, err := s.deps.Store.ListAcceptanceItems(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	keys := map[string]string{}
	for _, row := range fresh {
		keys[row.ID] = row.StableKey
	}
	views := make([]acceptanceItemView, 0, len(current))
	for _, rev := range current {
		views = append(views, acceptanceItemView{
			ItemID: rev.ItemID, StableKey: keys[rev.ItemID], Revision: rev.Revision,
			Text: rev.Text, Required: rev.Required, VerificationMethod: rev.VerificationMethod,
			InputKind: rev.InputKind, RequiredRepos: nonNilStrings(rev.RequiredRepos),
			RequiredMaterials: nonNilStrings(rev.RequiredMaterials),
		})
	}
	return views, nil
}

// sameAcceptanceRequirement reports whether a draft asks for exactly what the
// current revision already requires.
func sameAcceptanceRequirement(current sqlite.AcceptanceItemRevision, draft acceptanceDraft, required bool) bool {
	if current.Text != draft.Text || current.Required != required {
		return false
	}
	if current.VerificationMethod != draft.VerificationMethod || current.InputKind != draft.InputKind {
		return false
	}
	return sameStringSet(current.RequiredRepos, draft.RequiredRepos) &&
		sameStringSet(current.RequiredMaterials, draft.RequiredMaterials)
}

func sameStringSet(a, b []string) bool {
	left := append([]string{}, a...)
	right := append([]string{}, b...)
	sort.Strings(left)
	sort.Strings(right)
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// acceptanceDraft is a validated acceptance item request.
type acceptanceDraft struct {
	StableKey          string
	Text               string
	Required           *bool
	VerificationMethod string
	InputKind          string
	ChangeReason       string
	RequiredRepos      []string
	RequiredMaterials  []string
}

func validateAcceptanceItems(reqs []acceptanceItemRequest) ([]acceptanceDraft, *apiError) {
	out := make([]acceptanceDraft, 0, len(reqs))
	seen := map[string]bool{}
	for _, req := range reqs {
		key := strings.TrimSpace(req.StableKey)
		if key == "" {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"验收项需要 stable_key").with("field", "acceptance_items.stable_key")
		}
		if seen[key] {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"验收项的 stable_key 不能重复").with("stable_key", key)
		}
		seen[key] = true
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"验收项 text 不能为空").with("stable_key", key)
		}
		method := strings.ToLower(strings.TrimSpace(req.VerificationMethod))
		if method == "" {
			method = "automated_test"
		}
		switch method {
		case "automated_test", "manual_test", "manual_review", "mixed":
		default:
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"verification_method 取值不受支持").with("stable_key", key).with("value", req.VerificationMethod)
		}
		kind := strings.ToLower(strings.TrimSpace(req.InputKind))
		if kind == "" {
			kind = "code"
		}
		switch kind {
		case "code", "material", "none":
		default:
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"input_kind 取值不受支持").with("stable_key", key).with("value", req.InputKind)
		}
		out = append(out, acceptanceDraft{
			StableKey: key, Text: text, Required: req.Required,
			VerificationMethod: method, InputKind: kind,
			ChangeReason:      strings.TrimSpace(req.ChangeReason),
			RequiredRepos:     dedupeStrings(req.RequiredRepos),
			RequiredMaterials: dedupeStrings(req.RequiredMaterials),
		})
	}
	return out, nil
}

// handleListTasks lists the tasks of a project.
func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	projectID := r.PathValue("id")
	if _, err := s.deps.Store.Project(ctx, s.deps.Store.Read(), projectID); err != nil {
		writeError(w, r, storeError(err))
		return
	}
	tasks, err := s.deps.Store.ListTasks(ctx, s.deps.Store.Read(), projectID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]taskView, 0, len(tasks))
	for _, task := range tasks {
		view, apiErr := s.taskViewOf(ctx, s.deps.Store.Read(), task)
		if apiErr != nil {
			writeError(w, r, apiErr)
			return
		}
		views = append(views, view)
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"tasks": views, "project_id": projectID},
	}, false)
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	task, err := s.deps.Store.Task(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	view, apiErr := s.taskViewOf(ctx, s.deps.Store.Read(), *task)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := task.Revision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"task": view},
		revision: &revision,
	}, false)
}

func (s *Server) taskViewOf(ctx context.Context, q sqlite.Querier, task sqlite.Task) (taskView, *apiError) {
	items, err := s.deps.Store.AcceptanceItems(ctx, q, task.ID)
	if err != nil {
		return taskView{}, storeError(err)
	}
	rows, err := s.deps.Store.ListAcceptanceItems(ctx, q, task.ID)
	if err != nil {
		return taskView{}, storeError(err)
	}
	keys := map[string]string{}
	for _, row := range rows {
		keys[row.ID] = row.StableKey
	}
	view := taskView{
		ID: task.ID, ProjectID: task.ProjectID, Title: task.Title, Goal: task.Goal,
		State: task.State, Revision: task.Revision, ScopeRevision: task.ScopeRevision,
		CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt, ArchivedAt: task.ArchivedAt,
		AcceptanceItems: make([]acceptanceItemView, 0, len(items)),
		Assignments:     []assignmentSummaryView{},
	}
	for _, rev := range items {
		view.AcceptanceItems = append(view.AcceptanceItems, acceptanceItemView{
			ItemID: rev.ItemID, StableKey: keys[rev.ItemID], Revision: rev.Revision,
			Text: rev.Text, Required: rev.Required, VerificationMethod: rev.VerificationMethod,
			InputKind: rev.InputKind, RequiredRepos: nonNilStrings(rev.RequiredRepos),
			RequiredMaterials: nonNilStrings(rev.RequiredMaterials),
		})
	}
	assignments, err := s.deps.Store.ListAssignments(ctx, q, task.ID)
	if err != nil {
		return taskView{}, storeError(err)
	}
	for _, a := range assignments {
		view.Assignments = append(view.Assignments, assignmentSummaryView{
			ID: a.ID, BotID: a.BotID, BindingID: a.BindingID, Required: a.Required,
			Goal: a.Goal, ExpectedDelivery: a.ExpectedDelivery, Revision: a.Revision,
			ReviewState: a.ReviewState, CurrentDeliveryID: a.CurrentDeliveryID,
		})
	}
	activeRuns, err := s.deps.Store.ListActiveRunsByTask(ctx, q, task.ID)
	if err != nil {
		return taskView{}, storeError(err)
	}
	view.ActiveRunCount = len(activeRuns)
	return view, nil
}

// appendTaskRevision stores one immutable task revision snapshot.
func (s *Server) appendTaskRevision(ctx context.Context, tx *sql.Tx, task sqlite.Task, actorID, reason string, now int64) *apiError {
	view, apiErr := s.taskViewOf(ctx, tx, task)
	if apiErr != nil {
		return apiErr
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return newError(http.StatusInternalServerError, CodeInternal, "无法记录任务修订")
	}
	if err := s.deps.Store.InsertTaskRevision(ctx, tx, sqlite.TaskRevision{
		ID: uuid.NewString(), TaskID: task.ID, Revision: task.Revision,
		SnapshotJSON: string(raw), Reason: reason, CreatedBy: actorID, CreatedAt: now,
	}); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return newError(http.StatusConflict, CodeConflict, "任务修订已存在")
		}
		return storeError(err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Assignments
// ---------------------------------------------------------------------------

type prerequisiteRequest struct {
	Kind                 string `json:"kind"`
	UpstreamAssignmentID string `json:"upstream_assignment_id"`
	DeliveryID           string `json:"delivery_id"`
	RequiredOID          string `json:"required_oid"`
	TargetNodeID         string `json:"target_node_id"`
	Note                 string `json:"note"`
}

type createAssignmentRequest struct {
	BotID            string                `json:"bot_id"`
	BindingID        string                `json:"binding_id"`
	Required         *bool                 `json:"required"`
	Goal             string                `json:"goal"`
	ExpectedDelivery string                `json:"expected_delivery"`
	Prerequisites    []prerequisiteRequest `json:"prerequisites"`
}

// handleCreateAssignment creates one piece of work inside a task together with
// its start requirements. A self dependency or a cycle is refused here; the
// preflight checks the stored graph again.
func (s *Server) handleCreateAssignment(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req createAssignmentRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	goal := strings.TrimSpace(req.Goal)
	if goal == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "goal 不能为空").
			with("field", "goal"))
		return
	}
	prereqs, apiErr := validatePrerequisites(req.Prerequisites)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "assignment.create", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.liveTask(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		bot, err := s.liveBot(ctx, tx, req.BotID)
		if err != nil {
			return result{}, err
		}
		if bot.ProjectID != task.ProjectID {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"Bot 不属于该任务所在的项目").with("bot_id", req.BotID).with("project_id", task.ProjectID)
		}
		var bindingID *string
		if strings.TrimSpace(req.BindingID) != "" {
			binding, err := s.liveBinding(ctx, tx, strings.TrimSpace(req.BindingID))
			if err != nil {
				return result{}, err
			}
			if binding.ProjectID != task.ProjectID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"绑定不属于该任务所在的项目").with("binding_id", binding.ID)
			}
			bindingID = &binding.ID
		}
		now := s.nowMS()
		required := true
		if req.Required != nil {
			required = *req.Required
		}
		assignment := sqlite.Assignment{
			ID: uuid.NewString(), TaskID: task.ID, ProjectID: task.ProjectID, BotID: bot.ID,
			BindingID: bindingID, Required: required, Goal: goal,
			ExpectedDelivery: strings.TrimSpace(req.ExpectedDelivery), Revision: 1,
			ReviewState: "none", CreatedAt: now, UpdatedAt: now,
		}
		if err := s.deps.Store.InsertAssignment(ctx, tx, assignment); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"任务、Bot 或绑定不属于同一个项目")
			}
			return result{}, err
		}
		stored, apiErr := s.storePrerequisites(ctx, tx, assignment, prereqs, now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if cycle := preflight.CyclePath(assignment.ID, mustEdges(ctx, tx, s, task.ID)); len(cycle) > 0 {
			return result{}, newError(http.StatusConflict, CodeDependencyCycle,
				"分工之间存在循环依赖，已拒绝保存").with("cycle", cycle)
		}
		if apiErr := s.appendAssignmentRevision(ctx, tx, assignment, sc.actorID, "创建分工", now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: assignment.ID,
			Action: audit.ActionAssignmentCreate, Result: audit.ResultOK,
			Summary: "创建分工 " + goal,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "assignment.created", assignment.ID,
			map[string]any{"assignment_id": assignment.ID, "task_id": task.ID, "revision": 1}, now); err != nil {
			return result{}, err
		}
		revision := assignment.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"assignment": assignmentView{
				ID: assignment.ID, TaskID: task.ID, ProjectID: task.ProjectID, BotID: bot.ID,
				BindingID: bindingID, Required: assignment.Required, Goal: assignment.Goal,
				ExpectedDelivery: assignment.ExpectedDelivery, Revision: assignment.Revision,
				ReviewState: assignment.ReviewState, Prerequisites: stored,
				Runs: []assignmentRunSummaryView{}, Deliveries: []deliverySummaryView{},
				CreatedAt: now, UpdatedAt: now,
			}},
			revision: &revision,
			location: "/api/v1/assignments/" + assignment.ID,
		}, nil
	})
}

type updateAssignmentRequest struct {
	BotID            string `json:"bot_id"`
	BindingID        string `json:"binding_id"`
	Required         *bool  `json:"required"`
	Goal             string `json:"goal"`
	ExpectedDelivery string `json:"expected_delivery"`
	// Prerequisites 为 nil 表示请求体没有这个字段：保留既有前置条件，不静默
	// 清空。只有显式传 [] 才是“清空前置条件”。
	Prerequisites *[]prerequisiteRequest `json:"prerequisites"`
	Reason        string                 `json:"reason"`
}

// handleUpdateAssignment edits an assignment and, when the request names
// prerequisites, replaces its start requirements for the new revision.
// Omitting the field keeps the previous revision's prerequisites: a PATCH that
// only changes the goal must not quietly drop the dependencies.
func (s *Server) handleUpdateAssignment(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	assignmentID := r.PathValue("id")
	var req updateAssignmentRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var prereqs []prerequisiteRequest
	prereqsGiven := req.Prerequisites != nil
	if prereqsGiven {
		prereqs, apiErr = validatePrerequisites(*req.Prerequisites)
		if apiErr != nil {
			writeError(w, r, apiErr)
			return
		}
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "assignment.update", target: assignmentID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"修改分工必须带 If-Match").with("current_revision", assignment.Revision)
		}
		if *in.ifMatch != assignment.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"分工修订已变化，请重新读取后重试").
				with("current_revision", assignment.Revision).with("provided_revision", *in.ifMatch)
		}
		task, err := s.liveTask(ctx, tx, assignment.TaskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.guardAcceptedTask(task, "调整分工范围"); apiErr != nil {
			return result{}, apiErr
		}
		updated := *assignment
		if strings.TrimSpace(req.BotID) != "" {
			bot, err := s.liveBot(ctx, tx, strings.TrimSpace(req.BotID))
			if err != nil {
				return result{}, err
			}
			if bot.ProjectID != assignment.ProjectID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"Bot 不属于该分工所在的项目").with("bot_id", bot.ID)
			}
			updated.BotID = bot.ID
		}
		if strings.TrimSpace(req.BindingID) != "" {
			binding, err := s.liveBinding(ctx, tx, strings.TrimSpace(req.BindingID))
			if err != nil {
				return result{}, err
			}
			if binding.ProjectID != assignment.ProjectID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"绑定不属于该分工所在的项目").with("binding_id", binding.ID)
			}
			updated.BindingID = &binding.ID
		}
		if strings.TrimSpace(req.Goal) != "" {
			updated.Goal = strings.TrimSpace(req.Goal)
		}
		if req.ExpectedDelivery != "" {
			updated.ExpectedDelivery = strings.TrimSpace(req.ExpectedDelivery)
		}
		if req.Required != nil {
			updated.Required = *req.Required
		}
		now := s.nowMS()
		if err := s.deps.Store.UpdateAssignment(ctx, tx, updated, assignment.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"分工修订已变化，请重新读取后重试")
			}
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"Bot 或绑定不属于该项目")
			}
			return result{}, err
		}
		current, err := s.deps.Store.Assignment(ctx, tx, assignment.ID)
		if err != nil {
			return result{}, err
		}
		// 省略 prerequisites 字段时保留上一条修订的前置条件（复制到新修订
		// 名下）；显式给出（含 []）时按本次给出的内容写入，[] 即清空。
		toStore := prereqs
		if !prereqsGiven {
			previous, perr := s.deps.Store.Prerequisites(ctx, tx, assignment.ID, assignment.Revision)
			if perr != nil {
				return result{}, perr
			}
			toStore = prerequisiteRequestsOf(previous)
		}
		if len(toStore) > 0 {
			if _, apiErr := s.storePrerequisites(ctx, tx, *current, toStore, now); apiErr != nil {
				return result{}, apiErr
			}
		}
		if cycle := preflight.CyclePath(current.ID, mustEdges(ctx, tx, s, current.TaskID)); len(cycle) > 0 {
			return result{}, newError(http.StatusConflict, CodeDependencyCycle,
				"分工之间存在循环依赖，已拒绝保存").with("cycle", cycle)
		}
		if apiErr := s.appendAssignmentRevision(ctx, tx, *current, sc.actorID,
			firstNonEmpty(strings.TrimSpace(req.Reason), "修订分工"), now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: current.ID,
			Action: audit.ActionAssignmentUpdate, Result: audit.ResultOK,
			Summary: "修订分工 revision=" + itoa(current.Revision),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "assignment.updated", current.ID,
			map[string]any{"assignment_id": current.ID, "revision": current.Revision}, now); err != nil {
			return result{}, err
		}
		view, apiErr := s.assignmentViewOf(ctx, tx, *current)
		if apiErr != nil {
			return result{}, apiErr
		}
		revision := current.Revision
		return result{status: http.StatusOK, data: map[string]any{"assignment": view}, revision: &revision}, nil
	})
}

func (s *Server) handleGetAssignment(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	assignment, err := s.deps.Store.Assignment(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	view, apiErr := s.assignmentViewOf(ctx, s.deps.Store.Read(), *assignment)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := assignment.Revision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"assignment": view},
		revision: &revision,
	}, false)
}

func (s *Server) assignmentViewOf(ctx context.Context, q sqlite.Querier, a sqlite.Assignment) (assignmentView, *apiError) {
	prereqs, err := s.deps.Store.Prerequisites(ctx, q, a.ID, a.Revision)
	if err != nil {
		return assignmentView{}, storeError(err)
	}
	view := assignmentView{
		ID: a.ID, TaskID: a.TaskID, ProjectID: a.ProjectID, BotID: a.BotID,
		BindingID: a.BindingID, Required: a.Required, Goal: a.Goal,
		ExpectedDelivery: a.ExpectedDelivery, Revision: a.Revision,
		ReviewState: a.ReviewState, CurrentDeliveryID: a.CurrentDeliveryID,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		Prerequisites: make([]prerequisiteView, 0, len(prereqs)),
		Runs:          []assignmentRunSummaryView{},
		Deliveries:    []deliverySummaryView{},
	}
	for _, p := range prereqs {
		view.Prerequisites = append(view.Prerequisites, prerequisiteView{
			Kind: p.Kind, UpstreamAssignmentID: p.UpstreamAssignmentID, DeliveryID: p.DeliveryID,
			RequiredOID: p.RequiredOID, TargetNodeID: p.TargetNodeID, Note: p.Note,
		})
	}
	runs, err := s.deps.Store.ListRunsByAssignment(ctx, q, a.ID)
	if err != nil {
		return assignmentView{}, storeError(err)
	}
	for _, run := range runs {
		released, apiErr := s.botSlotReleasedForRun(ctx, q, run.ID)
		if apiErr != nil {
			return assignmentView{}, apiErr
		}
		view.Runs = append(view.Runs, assignmentRunSummaryView{
			RunID: run.ID, AttemptNo: run.AttemptNo, Active: run.Active, Phase: run.Phase,
			Isolated: run.Isolated, BotSlotReleased: released,
			CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
		})
	}
	deliveries, err := s.deps.Store.ListDeliveriesByAssignment(ctx, q, a.ID)
	if err != nil {
		return assignmentView{}, storeError(err)
	}
	for _, d := range deliveries {
		view.Deliveries = append(view.Deliveries, deliverySummaryView{
			ID: d.ID, AssignmentID: d.AssignmentID, TaskID: d.TaskID, RepoID: d.RepoID,
			CommitAlgorithm: d.CommitAlgorithm, CommitOID: d.CommitOID, Summary: d.Summary,
			LocationRef: d.LocationRef, State: d.State, CreatedAt: d.CreatedAt,
		})
	}
	return view, nil
}

// botSlotReleasedForRun reports whether the separately confirmed bot slot
// release of one run exists. A missing row simply means "not released": the
// run still holds its slot, and isolation never releases it on its own.
func (s *Server) botSlotReleasedForRun(ctx context.Context, q sqlite.Querier, runID string) (bool, *apiError) {
	if _, err := s.deps.Store.BotSlotReleaseForRun(ctx, q, runID); err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return false, nil
		}
		return false, storeError(err)
	}
	return true, nil
}

func (s *Server) storePrerequisites(ctx context.Context, tx *sql.Tx, assignment sqlite.Assignment, prereqs []prerequisiteRequest, now int64) ([]prerequisiteView, *apiError) {
	out := make([]prerequisiteView, 0, len(prereqs))
	for _, req := range prereqs {
		row := sqlite.Prerequisite{
			ID: uuid.NewString(), AssignmentID: assignment.ID, AssignmentRevision: assignment.Revision,
			Kind: req.Kind, Note: strings.TrimSpace(req.Note), CreatedAt: now,
		}
		switch req.Kind {
		case sqlite.PrereqUpstreamDelivered:
			id := strings.TrimSpace(req.UpstreamAssignmentID)
			row.UpstreamAssignmentID = &id
		case sqlite.PrereqDeliveryConfirmed:
			id := strings.TrimSpace(req.DeliveryID)
			row.DeliveryID = &id
		case sqlite.PrereqVersionAvailable:
			oid := strings.ToLower(strings.TrimSpace(req.RequiredOID))
			node := strings.TrimSpace(req.TargetNodeID)
			row.RequiredOID = &oid
			row.TargetNodeID = &node
		}
		if err := s.deps.Store.InsertPrerequisite(ctx, tx, row); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return nil, newError(http.StatusConflict, CodeConflict,
					"前置条件无法保存："+err.Error()).with("kind", req.Kind)
			}
			return nil, storeError(err)
		}
		out = append(out, prerequisiteView{
			Kind: row.Kind, UpstreamAssignmentID: row.UpstreamAssignmentID,
			DeliveryID: row.DeliveryID, RequiredOID: row.RequiredOID,
			TargetNodeID: row.TargetNodeID, Note: row.Note,
		})
	}
	return out, nil
}

// prerequisiteRequestsOf converts stored prerequisites of an earlier revision
// back into the request shape, so an update that does not name prerequisites
// can carry them over to its new revision unchanged.
func prerequisiteRequestsOf(rows []sqlite.Prerequisite) []prerequisiteRequest {
	out := make([]prerequisiteRequest, 0, len(rows))
	for _, p := range rows {
		req := prerequisiteRequest{Kind: p.Kind, Note: p.Note}
		if p.UpstreamAssignmentID != nil {
			req.UpstreamAssignmentID = *p.UpstreamAssignmentID
		}
		if p.DeliveryID != nil {
			req.DeliveryID = *p.DeliveryID
		}
		if p.RequiredOID != nil {
			req.RequiredOID = *p.RequiredOID
		}
		if p.TargetNodeID != nil {
			req.TargetNodeID = *p.TargetNodeID
		}
		out = append(out, req)
	}
	return out
}

func validatePrerequisites(reqs []prerequisiteRequest) ([]prerequisiteRequest, *apiError) {
	out := make([]prerequisiteRequest, 0, len(reqs))
	for _, req := range reqs {
		kind := strings.ToLower(strings.TrimSpace(req.Kind))
		switch kind {
		case sqlite.PrereqUpstreamDelivered:
			if strings.TrimSpace(req.UpstreamAssignmentID) == "" {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"upstream_delivered 需要 upstream_assignment_id").with("field", "prerequisites")
			}
		case sqlite.PrereqDeliveryConfirmed:
			if strings.TrimSpace(req.DeliveryID) == "" {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"delivery_confirmed 需要 delivery_id").with("field", "prerequisites")
			}
		case sqlite.PrereqVersionAvailable:
			oid := strings.ToLower(strings.TrimSpace(req.RequiredOID))
			if _, err := preflight.ParseOID("sha1", oid); err != nil {
				if _, err2 := preflight.ParseOID("sha256", oid); err2 != nil {
					return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"version_available 需要完整的 required_oid").with("field", "prerequisites.required_oid")
				}
			}
			if strings.TrimSpace(req.TargetNodeID) == "" {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"version_available 需要 target_node_id").with("field", "prerequisites.target_node_id")
			}
		default:
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"前置条件类型不受支持").with("kind", req.Kind)
		}
		req.Kind = kind
		out = append(out, req)
	}
	return out, nil
}

func mustEdges(ctx context.Context, tx *sql.Tx, s *Server, taskID string) map[string][]string {
	edges, err := s.deps.Store.AssignmentPrerequisiteEdges(ctx, tx, taskID)
	if err != nil {
		return map[string][]string{}
	}
	return edges
}

func (s *Server) appendAssignmentRevision(ctx context.Context, tx *sql.Tx, a sqlite.Assignment, actorID, reason string, now int64) *apiError {
	view, apiErr := s.assignmentViewOf(ctx, tx, a)
	if apiErr != nil {
		return apiErr
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return newError(http.StatusInternalServerError, CodeInternal, "无法记录分工修订")
	}
	if err := s.deps.Store.InsertAssignmentRevision(ctx, tx, sqlite.AssignmentRevision{
		ID: uuid.NewString(), AssignmentID: a.ID, Revision: a.Revision,
		SnapshotJSON: string(raw), Reason: reason, CreatedBy: actorID, CreatedAt: now,
	}); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return newError(http.StatusConflict, CodeConflict, "分工修订已存在")
		}
		return storeError(err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Deliveries and availability (the subset prerequisites need)
// ---------------------------------------------------------------------------

type createDeliveryRequest struct {
	RepoID          string `json:"repo_id"`
	CommitAlgorithm string `json:"commit_algorithm"`
	CommitOID       string `json:"commit_oid"`
	Summary         string `json:"summary"`
	LocationRef     string `json:"location_ref"`
}

// handleCreateDelivery records a delivery for one assignment. It never commits
// or pushes anything: the operator publishes the code with their own tools and
// registers the version here (§7.2).
func (s *Server) handleCreateDelivery(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	assignmentID := r.PathValue("id")
	var req createDeliveryRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	oid, oidErr := preflight.ParseOID(req.CommitAlgorithm, req.CommitOID)
	if oidErr != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"commit_oid 必须是完整的提交对象 ID").with("field", "commit_oid"))
		return
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "summary 不能为空").
			with("field", "summary"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "delivery.create", target: assignmentID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
		if err != nil {
			return result{}, err
		}
		repo, err := s.liveRepository(ctx, tx, assignment.ProjectID, req.RepoID)
		if err != nil {
			return result{}, err
		}
		task, err := s.liveTask(ctx, tx, assignment.TaskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.guardAcceptedTask(task, "登记新的交付"); apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		delivery := sqlite.Delivery{
			ID: uuid.NewString(), AssignmentID: assignment.ID, TaskID: assignment.TaskID,
			ProjectID: assignment.ProjectID, RepoID: repo.ID,
			CommitAlgorithm: oid.Algorithm, CommitOID: oid.Value, Summary: summary,
			LocationRef: strings.TrimSpace(req.LocationRef), State: "submitted",
			CreatedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertDelivery(ctx, tx, delivery); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"交付无法登记："+err.Error())
			}
			return result{}, err
		}
		// A new delivery changes the source of any candidate built from an older
		// delivery of this assignment and repository: those candidates wait for a
		// human re-confirmation instead of switching version silently (§7.2).
		if _, err := s.deps.Store.MarkCandidatesReviewDue(ctx, tx, task.ID, assignment.ID, repo.ID,
			"来源交付新增了更新的版本，需要人工重新确认采纳"); err != nil {
			return result{}, err
		}
		updatedTask, apiErr := s.bumpTaskRevision(ctx, tx, task.ID, sc.actorID,
			"登记交付 "+oid.String(), now)
		if apiErr != nil {
			return result{}, apiErr
		}
		invalidated, apiErr := s.recomputeEvidenceValidity(ctx, tx, *updatedTask, "delivery", now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: delivery.ID,
			Action: audit.ActionDeliveryCreate, Result: audit.ResultOK,
			Summary: "登记交付 " + oid.String(),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "delivery.created", delivery.ID,
			map[string]any{"delivery_id": delivery.ID, "assignment_id": assignment.ID, "commit": oid.String()}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusCreated,
			data: map[string]any{"delivery": map[string]any{
				"id": delivery.ID, "assignment_id": assignment.ID, "task_id": task.ID,
				"repo_id": repo.ID, "commit_algorithm": oid.Algorithm, "commit_oid": oid.Value,
				"summary": delivery.Summary, "state": delivery.State, "created_at": now,
			}, "task_revision": updatedTask.Revision,
				"invalidated_evidence_ids": nonNilStrings(invalidated)},
			location: "/api/v1/deliveries/" + delivery.ID,
		}, nil
	})
}

type deliveryReviewRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// handleDeliveryReview records a human confirmation or rejection of one
// delivery version. The review names the revisions it was made against.
func (s *Server) handleDeliveryReview(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	deliveryID := r.PathValue("id")
	var req deliveryReviewRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	if decision != "pass" && decision != "reject" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"decision 必须是 pass 或 reject").with("field", "decision"))
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "reason 不能为空").
			with("field", "reason"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "delivery.review", target: deliveryID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		delivery, err := s.deps.Store.Delivery(ctx, tx, deliveryID)
		if err != nil {
			return result{}, err
		}
		task, err := s.liveTask(ctx, tx, delivery.TaskID)
		if err != nil {
			return result{}, err
		}
		assignment, err := s.deps.Store.Assignment(ctx, tx, delivery.AssignmentID)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		review := sqlite.DeliveryReview{
			ID: uuid.NewString(), DeliveryID: delivery.ID, Decision: decision,
			ActorID: sc.actorID, TaskRevision: task.Revision,
			AssignmentRevision: assignment.Revision, Reason: reason, CreatedAt: now,
		}
		if err := s.deps.Store.InsertDeliveryReview(ctx, tx, review); err != nil {
			return result{}, err
		}
		// The review binds to the delivery version: the assignment now names the
		// confirmed (or rejected) delivery and the revision it was judged at.
		reviewState := "rejected"
		if decision == "pass" {
			reviewState = "passed"
		}
		if err := s.deps.Store.SetAssignmentReviewState(ctx, tx, assignment.ID, reviewState,
			&delivery.ID, assignment.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"分工修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		if updatedTask, apiErr := s.bumpTaskRevision(ctx, tx, task.ID, sc.actorID,
			"交付复核 "+decision, now); apiErr == nil {
			task = updatedTask
		} else {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: delivery.ID,
			Action: audit.ActionDeliveryReview, Result: audit.ResultOK,
			Summary: "交付复核 " + decision + "：" + reason,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "delivery.reviewed", delivery.ID,
			map[string]any{"delivery_id": delivery.ID, "decision": decision}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusCreated,
			data: map[string]any{"review": map[string]any{
				"id": review.ID, "delivery_id": delivery.ID, "decision": decision,
				"reason": reason, "reviewed_by": sc.actorID, "reviewed_at": now,
				"task_revision": task.Revision, "assignment_revision": assignment.Revision,
			}, "assignment_review_state": reviewState,
				"task_revision": task.Revision},
			revision: &task.Revision,
		}, nil
	})
}

type availabilityCheckRequest struct {
	TargetNodeID     string `json:"target_node_id"`
	CommitAlgorithm  string `json:"commit_algorithm"`
	CommitOID        string `json:"commit_oid"`
	LocationRevision string `json:"location_revision"`
	Method           string `json:"method"`
	Result           string `json:"result"`
	ProofRef         string `json:"proof_ref"`
	Source           string `json:"source"`
}

// handleAvailabilityCheck records whether a commit can be obtained on a node.
// The source and the method are checked against each other: a client claim is
// stored as a client report and can never satisfy a `version_available`
// prerequisite (§7.2).
func (s *Server) handleAvailabilityCheck(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	deliveryID := r.PathValue("id")
	var req availabilityCheckRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	oid, oidErr := preflight.ParseOID(req.CommitAlgorithm, req.CommitOID)
	if oidErr != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"commit_oid 必须是完整的提交对象 ID").with("field", "commit_oid"))
		return
	}
	method := strings.ToLower(strings.TrimSpace(req.Method))
	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		if method == sqlite.MethodClientClaim {
			source = sqlite.SourceClientReport
		} else {
			source = sqlite.SourceNodeObserved
		}
	}
	if method == sqlite.MethodClientClaim && source != sqlite.SourceClientReport {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"client_claim 只能作为 client_report 记录").with("field", "source"))
		return
	}
	if method != sqlite.MethodClientClaim && source != sqlite.SourceNodeObserved {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"只有节点观测可以作为可用性证据").with("field", "source"))
		return
	}
	checkResult := strings.ToLower(strings.TrimSpace(req.Result))
	switch checkResult {
	case "available", "blocked", "unknown":
	default:
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"result 必须是 available、blocked 或 unknown").with("field", "result"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "availability.check", target: deliveryID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		delivery, err := s.deps.Store.Delivery(ctx, tx, deliveryID)
		if err != nil {
			return result{}, err
		}
		if _, err := s.liveNode(ctx, tx, req.TargetNodeID); err != nil {
			return result{}, err
		}
		now := s.nowMS()
		check := sqlite.AvailabilityCheck{
			ID: uuid.NewString(), DeliveryID: &delivery.ID, TargetNodeID: req.TargetNodeID,
			CommitAlgorithm: oid.Algorithm, CommitOID: oid.Value,
			LocationRevision: strings.TrimSpace(req.LocationRevision), Method: method,
			Result: checkResult, Source: source, ProofRef: strings.TrimSpace(req.ProofRef),
			RecordedBy: sc.actorID, CheckedAt: now,
		}
		if err := s.deps.Store.InsertAvailabilityCheck(ctx, tx, check); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"可用性检查无法记录："+err.Error())
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: delivery.ID,
			Action: audit.ActionAvailabilityCheck, Result: audit.ResultOK,
			Summary: "可用性检查 " + checkResult + " (" + source + "/" + method + ") " + oid.String(),
		}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusCreated,
			data:   map[string]any{"availability_check": viewOfAvailabilityCheck(check)},
		}, nil
	})
}

func itoa(v int64) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "0"
	}
	return string(raw)
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}
