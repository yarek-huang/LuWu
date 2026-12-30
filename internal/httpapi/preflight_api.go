package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// preflightView is the API shape of a recorded preflight. `stale` and
// `changes` are computed by re-assembling the plan from current state and
// comparing: a stale credential is reported, never patched.
type preflightView struct {
	PreflightID       string             `json:"preflight_id"`
	AssignmentID      string             `json:"assignment_id"`
	Verdict           string             `json:"verdict"`
	PlanDigest        string             `json:"plan_digest"`
	SnapshotID        string             `json:"snapshot_id"`
	ExpiresAt         int64              `json:"expires_at"`
	CreatedAt         int64              `json:"created_at"`
	ConsumedByRequest *string            `json:"consumed_by_request"`
	Expired           bool               `json:"expired"`
	Stale             bool               `json:"stale"`
	ReconfirmRequired bool               `json:"reconfirmation_required"`
	Changes           []preflight.Change `json:"changes"`
	AutoDispatch      bool               `json:"auto_dispatch"`
	Plan              preflight.Plan     `json:"plan"`
}

type baselineRequest struct {
	Algorithm string `json:"algorithm"`
	OID       string `json:"oid"`
}

type createPreflightRequest struct {
	Baseline     *baselineRequest `json:"baseline"`
	BotVersionID string           `json:"bot_version_id"`
	Note         string           `json:"note"`
}

// assembly is one assembled plan together with the object identities it was
// built from. It is what the preflight record and the readiness preview share.
type assembly struct {
	plan        preflight.Plan
	snapshot    preflight.Snapshot
	projectID   string
	assignment  *sqlite.Assignment
	task        *sqlite.Task
	bot         *sqlite.Bot
	botVersion  *sqlite.BotVersion
	nodeID      *string
	capSnapshot *string
	bindingID   *string
	bindingRev  *int64
	baseline    preflight.OID
}

type assembleOptions struct {
	baseline     *baselineRequest
	botVersionID string
}

// handleCreatePreflight assembles the context, stores it as an immutable
// snapshot and records the confirmation credential. It never starts a coding
// program and never dispatches (§4.2, §7.1).
func (s *Server) handleCreatePreflight(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	assignmentID := r.PathValue("id")
	var req createPreflightRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "preflight.create", target: assignmentID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"预检必须带 If-Match，绑定到所确认的分工修订").
				with("current_revision", assignment.Revision)
		}
		if *in.ifMatch != assignment.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"分工修订已变化，请重新读取后重试").
				with("current_revision", assignment.Revision).with("provided_revision", *in.ifMatch)
		}

		if _, err := s.liveTask(ctx, tx, assignment.TaskID); err != nil {
			return result{}, err
		}
		asm, apiErr := s.assemble(ctx, tx, assignment, assembleOptions{
			baseline: req.Baseline, botVersionID: req.BotVersionID,
		})
		if apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		plan := asm.plan
		preflightID := uuid.NewString()
		expiresAt := now + preflight.Expiry.Milliseconds()
		plan = plan.WithIdentity(preflightID, expiresAt)
		digest, err := plan.Digest()
		if err != nil {
			return result{}, newError(http.StatusInternalServerError, CodeInternal, "无法计算计划摘要")
		}
		planJSON, err := json.Marshal(plan)
		if err != nil {
			return result{}, newError(http.StatusInternalServerError, CodeInternal, "无法记录计划")
		}

		snapshotID := uuid.NewString()
		stored := asm.snapshot
		stored.ID = snapshotID
		stored.CreatedAt = now
		stored.RenderedDigest = plan.RenderedDigest
		stored.RenderedBytes = plan.RenderedBytes
		rows := make([]sqlite.SnapshotMaterial, 0, len(stored.Materials))
		for _, m := range stored.Materials {
			rows = append(rows, sqlite.SnapshotMaterial{
				ID: uuid.NewString(), SnapshotID: snapshotID, Ordinal: m.Ordinal,
				SourceRef: m.SourceRef, SourceRevision: m.SourceRevision,
				MaterialID: m.MaterialID, MaterialRevision: m.MaterialRevision,
				ContentDigest: m.ContentDigest, BlobRef: m.BlobRef, ByteSize: m.ByteSize,
				RenderedBytes: m.RenderedBytes, Required: m.Required, Sensitivity: m.Sensitivity,
				Authorized: m.Authorized, Included: m.Included, OmissionReason: m.OmissionReason,
			})
		}
		if apiErr := s.storeSnapshot(ctx, tx, stored, rows); apiErr != nil {
			return result{}, apiErr
		}

		var baselineAlgo, baselineOID string
		if plan.Baseline.Valid() {
			baselineAlgo, baselineOID = plan.Baseline.Algorithm, plan.Baseline.Value
		} else {
			// A blocked plan may have no baseline yet. The column is NOT NULL,
			// so record the placeholder that cannot be mistaken for a version.
			baselineAlgo, baselineOID = preflight.AlgorithmSHA1, strings.Repeat("0", 40)
		}
		record := sqlite.Preflight{
			ID: preflightID, ProjectID: asm.projectID, TaskID: asm.task.ID,
			AssignmentID: asm.assignment.ID, AssignmentRevision: asm.assignment.Revision,
			TaskRevision: asm.task.Revision, BotID: asm.bot.ID, BotVersionID: plan.Bot.VersionID,
			BindingID: asm.bindingID, BindingRevision: asm.bindingRev, NodeID: asm.nodeID,
			CapabilitySnapshotID: asm.capSnapshot, SnapshotID: snapshotID,
			BaselineAlgorithm: baselineAlgo, BaselineOID: baselineOID,
			Verdict: plan.Verdict, PlanJSON: string(planJSON), PlanDigest: digest,
			ExpiresAt: expiresAt, CreatedBy: sc.actorID, CreatedAt: now,
		}
		if plan.Bot.VersionID == "" {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"Bot 还没有可用的版本，无法生成预检")
		}
		if err := s.deps.Store.InsertPreflight(ctx, tx, record); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict, "预检无法记录："+err.Error())
			}
			return result{}, err
		}

		summary := "预检 " + plan.Verdict + " for 分工 " + asm.assignment.ID
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: preflightID,
			Action: audit.ActionPreflightCreate, Result: audit.ResultOK,
			Summary: summary,
		}, now); err != nil {
			return result{}, err
		}
		// Only a reminder: readiness never authorises a start. No run, no
		// launch intent and no dispatch request is created here.
		eventKind := "assignment.blocked"
		if plan.Ready() {
			eventKind = "assignment.ready"
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, eventKind, asm.assignment.ID,
			map[string]any{
				"assignment_id":    asm.assignment.ID,
				"preflight_id":     preflightID,
				"verdict":          plan.Verdict,
				"plan_digest":      digest,
				"blockers":         blockerCodes(plan.Blockers),
				"auto_dispatch":    false,
				"requires_user_ok": true,
			}, now); err != nil {
			return result{}, err
		}

		revision := asm.assignment.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"preflight": preflightView{
				PreflightID: preflightID, AssignmentID: asm.assignment.ID, Verdict: plan.Verdict,
				PlanDigest: digest, SnapshotID: snapshotID, ExpiresAt: expiresAt, CreatedAt: now,
				AutoDispatch: false, Changes: []preflight.Change{}, Plan: plan,
			}},
			revision: &revision,
			location: "/api/v1/preflights/" + preflightID,
		}, nil
	})
}

// handleGetPreflight returns a recorded preflight together with whether it is
// still exactly what the user confirmed.
func (s *Server) handleGetPreflight(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	record, err := s.deps.Store.Preflight(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	view, apiErr := s.preflightViewOf(ctx, s.deps.Store.Read(), *record)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := record.AssignmentRevision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"preflight": view},
		revision: &revision,
	}, false)
}

func (s *Server) preflightViewOf(ctx context.Context, q sqlite.Querier, record sqlite.Preflight) (preflightView, *apiError) {
	var plan preflight.Plan
	if err := json.Unmarshal([]byte(record.PlanJSON), &plan); err != nil {
		return preflightView{}, newError(http.StatusInternalServerError, CodeInternal, "预检记录无法解码")
	}
	view := preflightView{
		PreflightID: record.ID, AssignmentID: record.AssignmentID, Verdict: record.Verdict,
		PlanDigest: record.PlanDigest, SnapshotID: record.SnapshotID, ExpiresAt: record.ExpiresAt,
		CreatedAt: record.CreatedAt, ConsumedByRequest: record.ConsumedByRequest,
		Expired:      s.nowMS() >= record.ExpiresAt,
		Changes:      []preflight.Change{},
		AutoDispatch: false,
		Plan:         plan,
	}
	assignment, err := s.deps.Store.Assignment(ctx, q, record.AssignmentID)
	if err != nil {
		return view, nil
	}
	current, apiErr := s.assemble(ctx, q, assignment, assembleOptions{
		baseline: &baselineRequest{Algorithm: record.BaselineAlgorithm, OID: record.BaselineOID},
	})
	if apiErr != nil {
		// A reassembly failure is itself a reason the credential cannot be
		// trusted any more; it is reported instead of hiding the record.
		view.Stale = true
		view.ReconfirmRequired = true
		return view, nil
	}
	changes := preflight.Diff(plan.Digested(), current.plan.Digested())
	view.Changes = changes
	view.Stale = len(changes) > 0
	view.ReconfirmRequired = view.Stale || view.Expired
	return view, nil
}

// handleAssignmentReadiness previews what the preflight would say without
// recording anything. It is a reminder for the user; it never starts work.
func (s *Server) handleAssignmentReadiness(w http.ResponseWriter, r *http.Request) {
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
	asm, apiErr := s.assemble(ctx, s.deps.Store.Read(), assignment, assembleOptions{})
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := assignment.Revision
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: map[string]any{
			"readiness": map[string]any{
				"assignment_id":    assignment.ID,
				"verdict":          asm.plan.Verdict,
				"ready":            asm.plan.Ready(),
				"auto_dispatch":    false,
				"requires_user_ok": true,
				"note":             "就绪只用于提醒；启动必须由用户确认，服务不会自动派发",
				"blockers":         asm.plan.Blockers,
				"prerequisites":    asm.plan.Prerequisites,
				"plan":             asm.plan,
			},
		},
		revision: &revision,
	}, false)
}

func blockerCodes(blockers []preflight.Blocker) []string {
	out := make([]string, 0, len(blockers))
	for _, b := range blockers {
		out = append(out, b.Code)
	}
	return out
}

// storeSnapshot records the immutable input set and archives the rendered
// context in the local blob store.
//
// The bytes written are the document the plan was assembled from, never a
// restatement of its digest: the digest and the size are re-checked here, and
// any mismatch aborts the surrounding transaction, so a snapshot that does not
// describe what the user was shown is not persisted. A failed store is an
// error, not a silently missing context (§7.1).
//
// Nothing here reads a material body back. Whether an unauthorised material
// stayed out of the document is decided where it is decided in the first
// place: the authorisation flag at the entry (resolveMaterials never opens an
// unauthorised object) and the same flag at assembly (preflight.Build skips
// it). Only the recorded decisions are cross-checked, so a document that
// legitimately repeats the words of a secret is not mistaken for a leak.
func (s *Server) storeSnapshot(ctx context.Context, tx *sql.Tx, snap preflight.Snapshot, rows []sqlite.SnapshotMaterial) *apiError {
	record := sqlite.InputSnapshot{
		ID: snap.ID, ProjectID: snap.ProjectID, TaskID: snap.TaskID,
		AssignmentID: snap.AssignmentID, AssignmentRevision: snap.AssignmentRevision,
		TaskRevision: snap.TaskRevision, BotID: snap.BotID, BotVersionID: snap.BotVersionID,
		ConfigJSON: snap.ConfigJSON, ManifestJSON: snap.ManifestJSON,
		RenderedDigest: snap.RenderedDigest, RenderedBytes: snap.RenderedBytes,
		BudgetJSON: snap.BudgetJSON, OmissionsJSON: snap.OmissionsJSON, CreatedAt: snap.CreatedAt,
	}
	rendered := snap.Rendered
	if int64(len(rendered)) != snap.RenderedBytes {
		return newError(http.StatusInternalServerError, CodeInternal,
			"渲染上下文长度与快照不一致，预检未记录").
			with("rendered_bytes", snap.RenderedBytes).with("actual_bytes", len(rendered))
	}
	sum := sha256.Sum256(rendered)
	if digest := hex.EncodeToString(sum[:]); digest != snap.RenderedDigest {
		return newError(http.StatusInternalServerError, CodeInternal,
			"渲染上下文摘要与快照不一致，预检未记录").
			with("expected_digest", snap.RenderedDigest).with("actual_digest", digest)
	}
	if apiErr := refuseContradictoryRows(rows); apiErr != nil {
		return apiErr
	}
	if s.deps.Blobs == nil {
		return newError(http.StatusServiceUnavailable, CodeMaterialUnavailable,
			"本地材料存储不可用，无法保存渲染上下文")
	}
	digest, ref, size, putErr := s.deps.Blobs.Put(rendered)
	if putErr != nil {
		if errors.Is(putErr, blob.ErrTooLarge) {
			return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"渲染上下文超过本地存储上限，请精简材料或降低预算后再预检").
				with("limit_bytes", blob.MaxBytes)
		}
		return newError(http.StatusServiceUnavailable, CodeMaterialUnavailable, "渲染上下文写入失败")
	}
	// The stored object must be exactly the document the digest names, in the
	// place the manifest records.
	if digest != snap.RenderedDigest || ref != snap.RenderedBlobRef || size != snap.RenderedBytes {
		return newError(http.StatusInternalServerError, CodeInternal,
			"渲染上下文写入后与摘要不一致，预检未记录").
			with("expected_ref", snap.RenderedBlobRef).with("actual_ref", ref)
	}
	if err := s.deps.Store.InsertInputSnapshot(ctx, tx, record, rows); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return newError(http.StatusConflict, CodeConflict, "上下文快照无法记录："+err.Error())
		}
		return storeError(err)
	}
	return nil
}

// refuseContradictoryRows checks the recorded material decisions for
// contradictions instead of comparing text.
//
// The renderer decides by the structured authorisation flag: an unauthorised
// material is never read in (resolveMaterials does not call the blob store for
// it) and never rendered (preflight.Build skips it). There is no need to read a
// material back to look for its body inside the document — a body that happens
// to read like a legitimate line of the plan is not evidence of a leak, and an
// unreadable object is not evidence of anything either. What is worth refusing
// is a snapshot whose own rows say a material was rendered although it was
// never authorised: that is a decision contradicting itself, and it is visible
// without touching any content.
func refuseContradictoryRows(rows []sqlite.SnapshotMaterial) *apiError {
	for _, row := range rows {
		if !row.Included || row.Authorized {
			continue
		}
		return newError(http.StatusInternalServerError, CodeInternal,
			"快照记入了一份未获授权材料的正文，预检未记录").
			with("material_id", row.MaterialID).with("revision", row.MaterialRevision)
	}
	return nil
}

// assemble builds the plan from the current state inside the caller's
// transaction or read snapshot. Nothing here writes.
func (s *Server) assemble(ctx context.Context, q sqlite.Querier, assignment *sqlite.Assignment, opts assembleOptions) (*assembly, *apiError) {
	task, err := s.deps.Store.Task(ctx, q, assignment.TaskID)
	if err != nil {
		return nil, storeError(err)
	}
	itemRevs, err := s.deps.Store.AcceptanceItems(ctx, q, task.ID)
	if err != nil {
		return nil, storeError(err)
	}
	items := make([]preflight.AcceptanceInput, 0, len(itemRevs))
	for _, rev := range itemRevs {
		items = append(items, preflight.AcceptanceInput{
			ItemID: rev.ItemID, Revision: rev.Revision, Text: rev.Text, Required: rev.Required,
			VerificationMethod: rev.VerificationMethod, InputKind: rev.InputKind,
			RequiredRepos: rev.RequiredRepos, RequiredMaterials: rev.RequiredMaterials,
		})
	}

	bot, err := s.deps.Store.Bot(ctx, q, assignment.BotID)
	if err != nil {
		return nil, storeError(err)
	}
	botInput := preflight.BotInput{
		ID: bot.ID, Name: bot.Name, Enabled: bot.Enabled, Archived: bot.ArchivedAt != nil,
		MaxConcurrency: int(bot.MaxConcurrency), CurrentVersionID: derefString(bot.CurrentVersionID),
	}
	versionID := derefString(bot.CurrentVersionID)
	if strings.TrimSpace(opts.botVersionID) != "" {
		versionID = strings.TrimSpace(opts.botVersionID)
	}
	var (
		version   *sqlite.BotVersion
		config    preflight.BotConfig
		versionIn preflight.BotVersionInput
	)
	if versionID != "" {
		loaded, err := s.deps.Store.BotVersion(ctx, q, versionID)
		if err != nil {
			if !errors.Is(err, sqlite.ErrNotFound) {
				return nil, storeError(err)
			}
		} else if loaded.BotID != bot.ID {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"bot_version_id 不属于该分工的 Bot").with("bot_version_id", versionID)
		} else {
			version = loaded
			if err := json.Unmarshal([]byte(loaded.ConfigJSON), &config); err != nil {
				return nil, newError(http.StatusInternalServerError, CodeInternal, "Bot 版本配置无法解码")
			}
			versionIn = preflight.BotVersionInput{
				ID: loaded.ID, Number: loaded.Number, Role: config.Role, Scope: config.Scope,
				AllowedTools: config.AllowedTools, Conventions: config.Conventions,
				Tool:       preflight.ToolChoice{Name: config.Tool.Name, Mode: config.Tool.Mode},
				CostSource: config.CostSource, Budget: config.Budget,
				ContentDigest: loaded.ContentDigest,
			}
			for _, selection := range config.Selection() {
				versionIn.Materials = append(versionIn.Materials,
					preflight.BotMaterial{MaterialID: selection.MaterialID, Required: selection.Required, Ordinal: selection.Ordinal})
			}
		}
	}

	// --- node, binding, occupancy ---------------------------------------
	var (
		nodeInput   *preflight.NodeInput
		bindingIn   *preflight.BindingInput
		nodeID      *string
		capSnapshot *string
		bindingID   *string
		bindingRev  *int64
		occupied    []preflight.PathRow
		activity    []preflight.ActivityRow
	)
	if assignment.BindingID != nil {
		binding, err := s.deps.Store.Binding(ctx, q, *assignment.BindingID)
		if err != nil {
			return nil, storeError(err)
		}
		node, err := s.deps.Store.Node(ctx, q, binding.NodeID)
		if err != nil {
			return nil, storeError(err)
		}
		endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, q, node.ID)
		if err != nil {
			return nil, storeError(err)
		}
		secs := make([]preflight.EndpointSection, 0, len(endpoints))
		for _, e := range endpoints {
			var verified int64
			if e.VerifiedAt != nil {
				verified = *e.VerifiedAt
			}
			secs = append(secs, preflight.EndpointSection{
				EndpointID: e.ID, ConnectionRef: e.ConnectionRef, State: e.State,
				VerifiedAt: verified, IdentityEvidenceRef: e.IdentityEvidenceRef,
			})
		}
		nodeInput = &preflight.NodeInput{
			ID: node.ID, DisplayName: node.DisplayName, OS: node.OS,
			AllowedRoot: node.AllowedRoot, IdentityState: node.IdentityState,
			Archived: node.ArchivedAt != nil, Endpoints: secs,
		}
		// The trusted capability is the snapshot the node points at, and only
		// a node observation can be one (the schema enforces it).
		if node.CapabilitySnapshotID != nil {
			snapshot, err := s.deps.Store.CapabilitySnapshotByID(ctx, q, *node.CapabilitySnapshotID)
			if err != nil {
				return nil, storeError(err)
			}
			nodeInput.Capability = capabilitySection(*snapshot)
			id := snapshot.ID
			capSnapshot = &id
		}
		if report, err := s.deps.Store.LatestCapabilitySnapshot(ctx, q, node.ID, sqlite.SourceClientReport); err == nil {
			nodeInput.SelfReport = capabilitySection(*report)
		} else if !errors.Is(err, sqlite.ErrNotFound) {
			return nil, storeError(err)
		}

		bindingID = &binding.ID
		bindingRev = &binding.Revision
		nodeID = &node.ID
		bindingIn = &preflight.BindingInput{
			ID: binding.ID, Revision: binding.Revision, RepoID: binding.RepoID,
			LogicalKey:    s.logicalKeyOf(ctx, q, binding.ProjectID, binding.RepoID),
			CanonicalPath: binding.CanonicalPath, PathKey: binding.PathKey, State: binding.State,
			ObservedHead: derefString(binding.ObservedHead), ObservedDirty: binding.ObservedDirty,
			ObservedAt: derefInt64(binding.ObservedAt), Archived: binding.ArchivedAt != nil,
		}

		// Every entry point of the node shares the same bound paths: the list
		// is per node, not per entry point (§5.5).
		bindings, err := s.deps.Store.ListBindingsByNode(ctx, q, node.ID)
		if err != nil {
			return nil, storeError(err)
		}
		for _, b := range bindings {
			occupied = append(occupied, preflight.PathRow{
				BindingID: b.ID, RepoID: b.RepoID, CanonicalPath: b.CanonicalPath, PathKey: b.PathKey,
			})
		}

		assignments, err := s.deps.Store.ListAssignments(ctx, q, assignment.TaskID)
		if err != nil {
			return nil, storeError(err)
		}
		for _, other := range assignments {
			if other.ID == assignment.ID || other.BindingID == nil {
				continue
			}
			otherBinding, err := s.deps.Store.Binding(ctx, q, *other.BindingID)
			if err != nil {
				continue
			}
			if otherBinding.RepoID != binding.RepoID && otherBinding.NodeID != node.ID {
				continue
			}
			note := "同一仓库的前端/后端分工并行写入需自行协调共享资源"
			if otherBinding.RepoID != binding.RepoID {
				note = "同一节点上另有分工"
			}
			activity = append(activity, preflight.ActivityRow{
				AssignmentID: other.ID, BotID: other.BotID, RepoID: otherBinding.RepoID,
				NodeID: otherBinding.NodeID, BindingPath: otherBinding.CanonicalPath, Note: note,
			})
		}
		slices.SortFunc(activity, func(a, b preflight.ActivityRow) int {
			return strings.Compare(a.AssignmentID, b.AssignmentID)
		})
	}

	// --- baseline --------------------------------------------------------
	baseline, apiErr := s.resolveBaseline(opts.baseline, bindingIn)
	if apiErr != nil {
		return nil, apiErr
	}

	// --- materials -------------------------------------------------------
	materials, apiErr := s.resolveMaterials(ctx, q, assignment.ProjectID, version, config, items)
	if apiErr != nil {
		return nil, apiErr
	}

	// --- prerequisites ---------------------------------------------------
	prereqRows, err := s.deps.Store.Prerequisites(ctx, q, assignment.ID, assignment.Revision)
	if err != nil {
		return nil, storeError(err)
	}
	prereqs := make([]preflight.PrerequisiteInput, 0, len(prereqRows))
	for _, row := range prereqRows {
		input, err := s.evaluatePrerequisite(ctx, q, row)
		if err != nil {
			return nil, storeError(err)
		}
		prereqs = append(prereqs, input)
	}

	edges, err := s.deps.Store.AssignmentPrerequisiteEdges(ctx, q, assignment.TaskID)
	if err != nil {
		return nil, storeError(err)
	}
	cycle := preflight.CyclePath(assignment.ID, edges)

	in := preflight.Input{
		Now:           s.nowMS(),
		ProjectID:     assignment.ProjectID,
		Task:          preflight.TaskInput{ID: task.ID, Title: task.Title, Goal: task.Goal, State: task.State, Revision: task.Revision},
		Acceptance:    items,
		Assignment:    preflight.AssignmentInput{ID: assignment.ID, Revision: assignment.Revision, Required: assignment.Required, Goal: assignment.Goal, ExpectedDelivery: assignment.ExpectedDelivery, ReviewState: assignment.ReviewState},
		Bot:           botInput,
		BotVersion:    versionOrDefault(version, versionIn),
		Materials:     materials,
		Prerequisites: prereqs,
		Cycle:         cycle,
		Node:          nodeInput,
		Binding:       bindingIn,
		OccupiedPaths: occupied,
		Activity:      activity,
		Baseline:      baseline,
	}
	plan, snapshot := preflight.Build(in)
	return &assembly{
		plan: plan, snapshot: snapshot, projectID: assignment.ProjectID,
		assignment: assignment, task: task, bot: bot, botVersion: version,
		nodeID: nodeID, capSnapshot: capSnapshot, bindingID: bindingID, bindingRev: bindingRev,
		baseline: baseline,
	}, nil
}

func versionOrDefault(version *sqlite.BotVersion, in preflight.BotVersionInput) *preflight.BotVersionInput {
	if version == nil {
		return nil
	}
	return &in
}

func (s *Server) resolveBaseline(req *baselineRequest, binding *preflight.BindingInput) (preflight.OID, *apiError) {
	if req != nil && (strings.TrimSpace(req.OID) != "" || strings.TrimSpace(req.Algorithm) != "") {
		algorithm := strings.TrimSpace(req.Algorithm)
		if algorithm == "" {
			if len(strings.TrimSpace(req.OID)) == 64 {
				algorithm = preflight.AlgorithmSHA256
			} else {
				algorithm = preflight.AlgorithmSHA1
			}
		}
		oid, err := preflight.ParseOID(algorithm, req.OID)
		if err != nil {
			return preflight.OID{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"baseline 必须是完整的提交对象 ID（SHA-1 40 位或 SHA-256 64 位）").
				with("field", "baseline")
		}
		return oid, nil
	}
	if binding != nil && binding.ObservedHead != "" {
		algorithm := preflight.AlgorithmSHA1
		if len(binding.ObservedHead) == 64 {
			algorithm = preflight.AlgorithmSHA256
		}
		if oid, err := preflight.ParseOID(algorithm, binding.ObservedHead); err == nil {
			return oid, nil
		}
	}
	return preflight.OID{}, nil
}

// resolveMaterials collects the material selection of a bot version plus the
// materials a required acceptance item names.
//
// This is the one place where a material body is read in, and it reads one
// only when the authorisation the store records for that exact version is
// live: an unauthorised material reaches the plan as a name, a revision and a
// digest, and the blob store is not asked for it at all. Because of that, an
// unauthorised body that happens to be missing or unreadable cannot change the
// verdict — it is neither a read error nor a reason to block, it is simply not
// opened.
func (s *Server) resolveMaterials(ctx context.Context, q sqlite.Querier, projectID string, version *sqlite.BotVersion, config preflight.BotConfig, items []preflight.AcceptanceInput) ([]preflight.MaterialInput, *apiError) {
	type selection struct {
		required bool
		ordinal  int
	}
	selected := map[string]selection{}
	order := []string{}
	if version != nil {
		for _, m := range config.Selection() {
			selected[m.MaterialID] = selection{required: m.Required, ordinal: m.Ordinal}
			order = append(order, m.MaterialID)
		}
	}
	nextOrdinal := len(order) + 1
	for _, item := range items {
		if !item.Required {
			continue
		}
		for _, materialID := range item.RequiredMaterials {
			if existing, ok := selected[materialID]; ok {
				existing.required = true
				selected[materialID] = existing
				continue
			}
			selected[materialID] = selection{required: true, ordinal: nextOrdinal}
			nextOrdinal++
			order = append(order, materialID)
		}
	}

	out := make([]preflight.MaterialInput, 0, len(order))
	for _, materialID := range order {
		sel := selected[materialID]
		material, err := s.deps.Store.Material(ctx, q, materialID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"选中的材料不存在").with("material_id", materialID)
			}
			return nil, storeError(err)
		}
		if material.ProjectID != projectID {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"材料不属于该分工所在的项目").with("material_id", materialID)
		}
		ver, err := s.deps.Store.MaterialVersion(ctx, q, material.ID, material.CurrentRevision)
		if err != nil {
			return nil, storeError(err)
		}
		authorized := material.Sensitivity != "sensitive"
		if material.Sensitivity == "sensitive" {
			auth, err := s.deps.Store.MaterialAuthorization(ctx, q, material.ID, ver.Revision)
			switch {
			case err == nil:
				authorized = auth.RevokedAt == nil && auth.ContentDigest == ver.ContentDigest
			case errors.Is(err, sqlite.ErrNotFound):
				authorized = false
			default:
				return nil, storeError(err)
			}
		}
		input := preflight.MaterialInput{
			MaterialID: material.ID, Name: material.Name, SourceRef: material.SourceRef,
			Sensitivity: material.Sensitivity, Revision: ver.Revision,
			ContentDigest: ver.ContentDigest, BlobRef: ver.BlobRef, ByteSize: ver.ByteSize,
			Required: sel.required, Authorized: authorized,
			Archived: material.ArchivedAt != nil, Ordinal: sel.ordinal,
		}
		// An archived material is a deleted one (#88): its body is not opened
		// here at all, and the assembly records MATERIAL_ARCHIVED instead.
		if authorized && material.ArchivedAt == nil {
			content, err := s.deps.Blobs.GetByRef(ver.BlobRef)
			if err != nil {
				input.ContentErr = err.Error()
			} else {
				input.Content = content
			}
		}
		// Not authorised: no body is fetched, so no body can travel on from
		// here. The input keeps the id, the revision, the size and the digest.
		out = append(out, input)
	}
	return out, nil
}

// evaluatePrerequisite checks one start requirement against what is recorded.
// A satisfied prerequisite is evidence for the reminder; it is not a start
// authorisation.
func (s *Server) evaluatePrerequisite(ctx context.Context, q sqlite.Querier, row sqlite.Prerequisite) (preflight.PrerequisiteInput, error) {
	input := preflight.PrerequisiteInput{
		Kind:                 row.Kind,
		UpstreamAssignmentID: derefString(row.UpstreamAssignmentID),
		DeliveryID:           derefString(row.DeliveryID),
		RequiredOID:          derefString(row.RequiredOID),
		TargetNodeID:         derefString(row.TargetNodeID),
		Source:               preflight.SourceNone,
	}
	switch row.Kind {
	case sqlite.PrereqUpstreamDelivered:
		deliveries, err := s.deps.Store.ListDeliveriesByAssignment(ctx, q, input.UpstreamAssignmentID)
		if err != nil {
			return input, err
		}
		for _, d := range deliveries {
			if d.State == "rejected" {
				continue
			}
			input.Satisfied = true
			input.Evidence = "delivery:" + d.ID + "@" + d.CommitAlgorithm + ":" + d.CommitOID
			input.Source = preflight.SourceClientReport
			input.Reason = "上游分工已登记交付（" + d.State + "）"
			return input, nil
		}
		input.Reason = "上游分工还没有已登记的交付"
		return input, nil
	case sqlite.PrereqDeliveryConfirmed:
		review, err := s.deps.Store.LatestDeliveryReview(ctx, q, input.DeliveryID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				input.Reason = "指定交付尚未经过人工确认"
				return input, nil
			}
			return input, err
		}
		if review.Decision != "pass" {
			input.Reason = "指定交付最近一次复核为打回"
			return input, nil
		}
		input.Satisfied = true
		input.Evidence = "review:" + review.ID
		input.Source = preflight.SourceClientReport
		input.Reason = "指定交付已由人工确认通过"
		return input, nil
	case sqlite.PrereqVersionAvailable:
		check, err := s.deps.Store.NodeObservedAvailability(ctx, q, input.TargetNodeID, input.RequiredOID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				input.Reason = "目标节点没有可核验的版本存在证据（客户端自报不算）"
				return input, nil
			}
			return input, err
		}
		input.Satisfied = true
		input.Evidence = "availability_check:" + check.ID
		input.Source = preflight.SourceNodeObserved
		input.Reason = "目标节点已核验该版本存在"
		return input, nil
	default:
		input.Reason = "未知的前置条件类型"
		return input, nil
	}
}

func capabilitySection(c sqlite.CapabilitySnapshot) *preflight.CapabilitySection {
	sec := &preflight.CapabilitySection{
		SnapshotID:         c.ID,
		Source:             c.Source,
		Trusted:            c.Source == sqlite.SourceNodeObserved,
		ConnectionRef:      c.ConnectionRef,
		RuntimeInstanceRef: c.RuntimeInstanceRef,
		Generation:         c.Generation,
		Version:            c.Version,
		Decision:           c.Decision,
		SchemaDigest:       c.SchemaDigest,
		SchemaMatches:      c.SchemaMatches,
		Missing:            decodeStrings(c.MissingJSON),
		Degradations:       decodeStrings(c.DegradationsJSON),
		Tools:              decodeTools(c.ToolsJSON),
		ObservedAt:         c.ObservedAt,
		ReportedBy:         derefString(c.ReportedBy),
		Note:               c.Note,
	}
	return sec
}

func (s *Server) logicalKeyOf(ctx context.Context, q sqlite.Querier, projectID, repoID string) string {
	repos, err := s.deps.Store.ListRepositories(ctx, q, projectID)
	if err != nil {
		return ""
	}
	for _, repo := range repos {
		if repo.ID == repoID {
			return repo.LogicalKey
		}
	}
	return ""
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func derefInt64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
