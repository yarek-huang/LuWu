package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ---------------------------------------------------------------------------
// Materials
// ---------------------------------------------------------------------------

// materialView is a material with its current version. The content itself
// never travels back through the API: it stays in the local blob store.
type materialView struct {
	ID              string               `json:"id"`
	ProjectID       string               `json:"project_id"`
	Scope           string               `json:"scope"`
	Name            string               `json:"name"`
	SourceRef       string               `json:"source_ref,omitempty"`
	Sensitivity     string               `json:"sensitivity"`
	CurrentRevision int64                `json:"current_revision"`
	Version         *materialVersionView `json:"version"`
	CreatedAt       int64                `json:"created_at"`
	UpdatedAt       int64                `json:"updated_at"`
	ArchivedAt      *int64               `json:"archived_at,omitempty"`
}

type materialVersionView struct {
	Revision      int64  `json:"revision"`
	ContentDigest string `json:"content_digest"`
	ByteSize      int64  `json:"byte_size"`
	BlobRef       string `json:"blob_ref"`
	Note          string `json:"note,omitempty"`
	ConfirmedBy   string `json:"confirmed_by"`
	CreatedAt     int64  `json:"created_at"`
	Authorized    bool   `json:"authorized"`
}

type createMaterialRequest struct {
	Name        string `json:"name"`
	Scope       string `json:"scope"`
	Sensitivity string `json:"sensitivity"`
	SourceRef   string `json:"source_ref"`
	Content     string `json:"content"`
	Note        string `json:"note"`
}

func checkMaterialScope(value string) (string, *apiError) {
	scope := strings.ToLower(strings.TrimSpace(value))
	if scope == "" {
		scope = "project"
	}
	switch scope {
	case "project", "bot", "task":
		return scope, nil
	}
	return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, "scope 取值不受支持").
		with("field", "scope").with("value", value)
}

func checkSensitivity(value string) (string, *apiError) {
	s := strings.ToLower(strings.TrimSpace(value))
	if s == "" {
		s = "normal"
	}
	switch s {
	case "normal", "sensitive":
		return s, nil
	}
	return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, "sensitivity 取值不受支持").
		with("field", "sensitivity").with("value", value)
}

// handleCreateMaterial stores a material and its first version. The content is
// written to the local blob store; the row keeps the digest and the size.
func (s *Server) handleCreateMaterial(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req createMaterialRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	name, apiErr := checkName("name", req.Name)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	scope, apiErr := checkMaterialScope(req.Scope)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	sensitivity, apiErr := checkSensitivity(req.Sensitivity)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "material.create", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		if _, err := s.deps.Store.Project(ctx, tx, projectID); err != nil {
			return result{}, err
		}
		digest, ref, size, err := s.putContent(req.Content)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		material := sqlite.Material{
			ID: uuid.NewString(), ProjectID: projectID, Scope: scope, Name: name,
			SourceRef: strings.TrimSpace(req.SourceRef), Sensitivity: sensitivity,
			CurrentRevision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.deps.Store.InsertMaterial(ctx, tx, material); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict, "该项目已存在同名材料").
					with("name", name)
			}
			return result{}, err
		}
		version := sqlite.MaterialVersion{
			ID: uuid.NewString(), MaterialID: material.ID, ProjectID: projectID, Revision: 1,
			ContentDigest: digest, ByteSize: size, BlobRef: ref, Note: strings.TrimSpace(req.Note),
			ConfirmedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertMaterialVersion(ctx, tx, version); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: material.ID,
			Action: audit.ActionMaterialCreate, Result: audit.ResultOK,
			Summary: "登记材料 " + name + " (" + sensitivity + ", digest=" + digest[:12] + ")",
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.created", material.ID,
			map[string]any{
				"material_id": material.ID, "project_id": projectID,
				"sensitivity": sensitivity, "revision": 1,
			}, now); err != nil {
			return result{}, err
		}
		revision := material.CurrentRevision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"material": materialView{
				ID: material.ID, ProjectID: projectID, Scope: material.Scope, Name: material.Name,
				SourceRef: material.SourceRef, Sensitivity: material.Sensitivity,
				CurrentRevision: 1, CreatedAt: now, UpdatedAt: now,
				Version: &materialVersionView{
					Revision: 1, ContentDigest: digest, ByteSize: size, BlobRef: ref,
					Note: version.Note, ConfirmedBy: sc.actorID, CreatedAt: now,
					Authorized: sensitivity != "sensitive",
				},
			}},
			revision: &revision,
			location: "/api/v1/materials/" + material.ID,
		}, nil
	})
}

type createMaterialVersionRequest struct {
	Content string `json:"content"`
	Note    string `json:"note"`
}

// handleCreateMaterialVersion appends a new version. An authorised sensitive
// version does not carry over: the new content needs its own authorisation.
func (s *Server) handleCreateMaterialVersion(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	materialID := r.PathValue("id")
	var req createMaterialVersionRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "material.version", target: materialID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		material, err := s.deps.Store.Material(ctx, tx, materialID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"新增材料版本必须带 If-Match").with("current_revision", material.CurrentRevision)
		}
		if *in.ifMatch != material.CurrentRevision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"材料版本已变化，请重新读取后重试").
				with("current_revision", material.CurrentRevision).with("provided_revision", *in.ifMatch)
		}
		digest, ref, size, err := s.putContent(req.Content)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		revision := material.CurrentRevision + 1
		version := sqlite.MaterialVersion{
			ID: uuid.NewString(), MaterialID: material.ID, ProjectID: material.ProjectID,
			Revision: revision, ContentDigest: digest, ByteSize: size, BlobRef: ref,
			Note: strings.TrimSpace(req.Note), ConfirmedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertMaterialVersion(ctx, tx, version); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: material.ID,
			Action: audit.ActionMaterialVersion, Result: audit.ResultOK,
			Summary: "材料 " + material.Name + " 新增版本 " + strconv.FormatInt(revision, 10),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.versioned", material.ID,
			map[string]any{"material_id": material.ID, "revision": revision, "sensitivity": material.Sensitivity}, now); err != nil {
			return result{}, err
		}
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"material": map[string]any{"id": material.ID, "current_revision": revision, "sensitivity": material.Sensitivity}, "version": materialVersionView{Revision: revision, ContentDigest: digest, ByteSize: size, BlobRef: ref, Note: version.Note, ConfirmedBy: sc.actorID, CreatedAt: now}},
			revision: &revision,
		}, nil
	})
}

type materialAuthorizationRequest struct {
	Granted bool   `json:"granted"`
	Reason  string `json:"reason"`
}

// handleMaterialAuthorization grants or revokes the explicit user authorisation
// to read one sensitive material version into a context (§7.1 "新增敏感材料要
// 取得明确授权"). It is bound to the exact version, so a new version or a
// revocation forces a new confirmation.
func (s *Server) handleMaterialAuthorization(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	materialID := r.PathValue("id")
	revision, convErr := strconv.ParseInt(r.PathValue("revision"), 10, 64)
	if convErr != nil || revision <= 0 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidRequest, "材料版本必须是正整数"))
		return
	}
	var req materialAuthorizationRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	target := materialID + "@" + strconv.FormatInt(revision, 10)

	s.runIdempotent(w, r, sc, idemRequest{operation: "material.authorization", target: target}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		material, err := s.deps.Store.Material(ctx, tx, materialID)
		if err != nil {
			return result{}, err
		}
		version, err := s.deps.Store.MaterialVersion(ctx, tx, materialID, revision)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		if !req.Granted {
			if err := s.deps.Store.RevokeMaterialAuthorization(ctx, tx, materialID, revision, now); err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					return result{}, newError(http.StatusConflict, CodeConflict,
						"该材料版本当前没有生效的授权").with("material_id", materialID).with("revision", revision)
				}
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: material.ID,
				Action: audit.ActionMaterialRevoke, Result: audit.ResultOK,
				Summary: "撤回敏感材料授权 " + material.Name + "@" + strconv.FormatInt(revision, 10),
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.authorization_revoked", material.ID,
				map[string]any{"material_id": material.ID, "revision": revision}, now); err != nil {
				return result{}, err
			}
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"material_id": materialID, "revision": revision, "authorized": false,
				},
			}, nil
		}
		if material.Sensitivity != "sensitive" {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
				"只有敏感材料需要显式授权").with("material_id", materialID)
		}
		auth := sqlite.MaterialAuthorization{
			ID: uuid.NewString(), MaterialID: materialID, MaterialRevision: revision,
			ContentDigest: version.ContentDigest, ActorID: sc.actorID,
			Reason: strings.TrimSpace(req.Reason), AuthorizedAt: now,
		}
		if err := s.deps.Store.AuthorizeMaterialVersion(ctx, tx, auth); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict,
					"该材料版本已经授权").with("material_id", materialID).with("revision", revision)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: material.ID,
			Action: audit.ActionMaterialAuthorize, Result: audit.ResultOK,
			Summary: "授权读取敏感材料 " + material.Name + "@" + strconv.FormatInt(revision, 10),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.authorized", material.ID,
			map[string]any{"material_id": material.ID, "revision": revision}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusCreated,
			data: map[string]any{
				"material_id": materialID, "revision": revision, "authorized": true,
				"content_digest": version.ContentDigest, "authorized_by": sc.actorID,
			},
		}, nil
	})
}

func (s *Server) handleListMaterials(w http.ResponseWriter, r *http.Request) {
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
	materials, err := s.deps.Store.ListMaterialsAll(ctx, s.deps.Store.Read(), projectID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]materialView, 0, len(materials))
	for _, m := range materials {
		views = append(views, s.materialViewOf(ctx, m))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"materials": views, "project_id": projectID},
	}, false)
}

func (s *Server) materialViewOf(ctx context.Context, m sqlite.Material) materialView {
	return s.materialViewFrom(ctx, s.deps.Store.Read(), m)
}

// materialViewFrom renders a material reading its current version through the
// querier the caller holds, so a write transaction can build the response view
// from its own snapshot.
func (s *Server) materialViewFrom(ctx context.Context, q sqlite.Querier, m sqlite.Material) materialView {
	view := materialView{
		ID: m.ID, ProjectID: m.ProjectID, Scope: m.Scope, Name: m.Name,
		SourceRef: m.SourceRef, Sensitivity: m.Sensitivity,
		CurrentRevision: m.CurrentRevision, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
		ArchivedAt: m.ArchivedAt,
	}
	version, err := s.deps.Store.MaterialVersion(ctx, q, m.ID, m.CurrentRevision)
	if err != nil {
		return view
	}
	authorized := m.Sensitivity != "sensitive"
	if m.Sensitivity == "sensitive" {
		if auth, err := s.deps.Store.MaterialAuthorization(ctx, q, m.ID, m.CurrentRevision); err == nil && auth.RevokedAt == nil {
			authorized = true
		}
	}
	view.Version = &materialVersionView{
		Revision: version.Revision, ContentDigest: version.ContentDigest, ByteSize: version.ByteSize,
		BlobRef: version.BlobRef, Note: version.Note, ConfirmedBy: version.ConfirmedBy,
		CreatedAt: version.CreatedAt, Authorized: authorized,
	}
	return view
}

// putContent stores material or context content in the local blob store.
func (s *Server) putContent(content string) (digest, ref string, size int64, err error) {
	if s.deps.Blobs == nil {
		return "", "", 0, newError(http.StatusServiceUnavailable, CodeMaterialUnavailable,
			"本地材料存储不可用，无法保存材料内容")
	}
	digest, ref, size, putErr := s.deps.Blobs.Put([]byte(content))
	if putErr != nil {
		if errors.Is(putErr, blob.ErrTooLarge) {
			return "", "", 0, newError(http.StatusRequestEntityTooLarge, CodeInvalidBody,
				"材料内容超过大小上限").with("limit_bytes", blob.MaxBytes)
		}
		return "", "", 0, newError(http.StatusServiceUnavailable, CodeMaterialUnavailable,
			"材料内容写入失败")
	}
	return digest, ref, size, nil
}

// ---------------------------------------------------------------------------
// Bots and immutable versions
// ---------------------------------------------------------------------------

type botView struct {
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	Name             string          `json:"name"`
	Enabled          bool            `json:"enabled"`
	MaxConcurrency   int64           `json:"max_concurrency"`
	CurrentVersionID *string         `json:"current_version_id"`
	Revision         int64           `json:"revision"`
	CurrentVersion   *botVersionView `json:"current_version,omitempty"`
	CreatedAt        int64           `json:"created_at"`
	UpdatedAt        int64           `json:"updated_at"`
	ArchivedAt       *int64          `json:"archived_at,omitempty"`
}

type botVersionView struct {
	ID            string              `json:"id"`
	BotID         string              `json:"bot_id"`
	Number        int64               `json:"number"`
	Config        preflight.BotConfig `json:"config"`
	ContentDigest string              `json:"content_digest"`
	CreatedBy     string              `json:"created_by"`
	CreatedAt     int64               `json:"created_at"`
}

type createBotRequest struct {
	Name           string               `json:"name"`
	MaxConcurrency int64                `json:"max_concurrency"`
	Enabled        *bool                `json:"enabled"`
	Config         *preflight.BotConfig `json:"config"`
}

// handleCreateBot creates a bot with its first immutable version.
func (s *Server) handleCreateBot(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req createBotRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	name, apiErr := checkName("name", req.Name)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if req.MaxConcurrency <= 0 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"max_concurrency 必须大于 0").with("field", "max_concurrency"))
		return
	}
	if req.Config == nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"必须提供首个版本的 config").with("field", "config"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "bot.create", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		if _, err := s.deps.Store.Project(ctx, tx, projectID); err != nil {
			return result{}, err
		}
		configJSON, digest, apiErr := s.validateBotConfig(ctx, tx, projectID, *req.Config)
		if apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		bot := sqlite.Bot{
			ID: uuid.NewString(), ProjectID: projectID, Name: name, Enabled: enabled,
			MaxConcurrency: req.MaxConcurrency, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.deps.Store.InsertBot(ctx, tx, bot); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict, "该项目已存在同名 Bot").
					with("name", name)
			}
			return result{}, err
		}
		version := sqlite.BotVersion{
			ID: uuid.NewString(), BotID: bot.ID, ProjectID: projectID, Number: 1,
			ConfigJSON: configJSON, ContentDigest: digest, CreatedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertBotVersion(ctx, tx, version); err != nil {
			return result{}, err
		}
		if apiErr := s.recordBotVersionMaterials(ctx, tx, version.ID, projectID, *req.Config); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.SetBotCurrentVersion(ctx, tx, bot.ID, version.ID, now); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: bot.ID,
			Action: audit.ActionBotCreate, Result: audit.ResultOK,
			Summary: "创建 Bot " + name + " 版本 1 (" + req.Config.Role + ")",
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "bot.created", bot.ID,
			map[string]any{"bot_id": bot.ID, "project_id": projectID, "version_id": version.ID}, now); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Bot(ctx, tx, bot.ID)
		if err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"bot": botViewOf(*updated, &version)},
			revision: &revision,
			location: "/api/v1/bots/" + bot.ID,
		}, nil
	})
}

type createBotVersionRequest struct {
	Config preflight.BotConfig `json:"config"`
}

// handleCreateBotVersion appends an immutable version. Editing a bot is always
// a new version: an existing preflight keeps the version it was assembled from
// and is reported as stale instead of changing under the user.
func (s *Server) handleCreateBotVersion(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	botID := r.PathValue("id")
	var req createBotVersionRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "bot.version", target: botID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		bot, err := s.deps.Store.Bot(ctx, tx, botID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"新增 Bot 版本必须带 If-Match").with("current_revision", bot.Revision)
		}
		if *in.ifMatch != bot.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"Bot 修订已变化，请重新读取后重试").
				with("current_revision", bot.Revision).with("provided_revision", *in.ifMatch)
		}
		configJSON, digest, apiErr := s.validateBotConfig(ctx, tx, bot.ProjectID, req.Config)
		if apiErr != nil {
			return result{}, apiErr
		}
		number, err := s.deps.Store.NextBotVersionNumber(ctx, tx, bot.ID)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		version := sqlite.BotVersion{
			ID: uuid.NewString(), BotID: bot.ID, ProjectID: bot.ProjectID, Number: number,
			ConfigJSON: configJSON, ContentDigest: digest, CreatedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertBotVersion(ctx, tx, version); err != nil {
			return result{}, err
		}
		if apiErr := s.recordBotVersionMaterials(ctx, tx, version.ID, bot.ProjectID, req.Config); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.SetBotCurrentVersion(ctx, tx, bot.ID, version.ID, now); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: bot.ID,
			Action: audit.ActionBotVersion, Result: audit.ResultOK,
			Summary: "Bot " + bot.Name + " 新增版本 " + strconv.FormatInt(number, 10),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "bot.versioned", bot.ID,
			map[string]any{"bot_id": bot.ID, "version_id": version.ID, "number": number}, now); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Bot(ctx, tx, bot.ID)
		if err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{
				"version":         botVersionViewOf(version, req.Config),
				"current_version": updated.CurrentVersionID,
			},
			revision: &revision,
		}, nil
	})
}

type updateBotRequest struct {
	Enabled *bool `json:"enabled"`
	// MaxConcurrency 是 Bot 的本地调度名额上限。它和 enabled 一样只影响未来派发：
	// 已经占住名额的执行（含未知结果与被隔离的）继续占用。
	MaxConcurrency *int64 `json:"max_concurrency"`
	// Name 是可选的新名字：带上它就一起改名；不带时行为与之前完全一致。
	Name *string `json:"name"`
}

// handleUpdateBot changes the enabled flag and/or the local scheduling ceiling
// of a bot, and optionally its name. It affects future dispatches only (§4.2
// "PATCH enabled 仅影响未来派发").
func (s *Server) handleUpdateBot(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	botID := r.PathValue("id")
	var req updateBotRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	newName := ""
	if req.Name != nil {
		if trimmed := strings.TrimSpace(*req.Name); trimmed != "" {
			checked, nameErr := checkName("name", trimmed)
			if nameErr != nil {
				writeError(w, r, nameErr)
				return
			}
			newName = checked
		}
	}
	if req.Enabled == nil && req.MaxConcurrency == nil && newName == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"必须提供 enabled、max_concurrency 或 name").with("field", "enabled"))
		return
	}
	if req.MaxConcurrency != nil && *req.MaxConcurrency <= 0 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"max_concurrency 必须大于 0").with("field", "max_concurrency"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "bot.update", target: botID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		bot, err := s.deps.Store.Bot(ctx, tx, botID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"修改必须带 If-Match").with("current_revision", bot.Revision)
		}
		if *in.ifMatch != bot.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"Bot 修订已变化，请重新读取后重试").
				with("current_revision", bot.Revision).with("provided_revision", *in.ifMatch)
		}
		now := s.nowMS()
		// Every field is written with its own conditional update on the revision
		// the previous one produced, so a concurrent change still fails the
		// revision check instead of being overwritten.
		revision := bot.Revision
		summary := "Bot " + bot.Name
		if req.Enabled != nil {
			if err := s.deps.Store.SetBotEnabled(ctx, tx, bot.ID, *req.Enabled, revision, now); err != nil {
				if errors.Is(err, sqlite.ErrStaleRevision) {
					return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
						"Bot 修订已变化，请重新读取后重试")
				}
				return result{}, err
			}
			revision++
			summary += " enabled=" + strconv.FormatBool(*req.Enabled)
		}
		if req.MaxConcurrency != nil {
			if err := s.deps.Store.SetBotMaxConcurrency(ctx, tx, bot.ID, *req.MaxConcurrency, revision, now); err != nil {
				if errors.Is(err, sqlite.ErrStaleRevision) {
					return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
						"Bot 修订已变化，请重新读取后重试")
				}
				return result{}, err
			}
			revision++
			summary += " max_concurrency=" + strconv.FormatInt(*req.MaxConcurrency, 10)
		}
		if newName != "" {
			// UpdateBotMeta writes the whole metadata row in one revision-guarded
			// update, so the enabled flag and ceiling carried along are the ones
			// this same request just produced (or the stored ones when untouched).
			enabledNow := bot.Enabled
			if req.Enabled != nil {
				enabledNow = *req.Enabled
			}
			maxNow := bot.MaxConcurrency
			if req.MaxConcurrency != nil {
				maxNow = *req.MaxConcurrency
			}
			if _, err := s.deps.Store.UpdateBotMeta(ctx, tx, bot.ID, newName, enabledNow, maxNow, revision, now); err != nil {
				if errors.Is(err, sqlite.ErrRevisionConflict) {
					return result{}, newError(http.StatusPreconditionFailed, CodeRevisionConflict,
						"Bot 修订已变化，请重新读取后重试")
				}
				return result{}, lifecycleError(err)
			}
			revision++
			summary += " 改名为 " + newName
		}
		updated, err := s.deps.Store.Bot(ctx, tx, bot.ID)
		if err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: bot.ID,
			Action: audit.ActionBotEnable, Result: audit.ResultOK,
			Summary: summary,
		}, now); err != nil {
			return result{}, err
		}
		revision = updated.Revision
		return result{
			status:   http.StatusOK,
			data:     map[string]any{"bot": botViewOf(*updated, nil)},
			revision: &revision,
		}, nil
	})
}

func (s *Server) handleListBots(w http.ResponseWriter, r *http.Request) {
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
	bots, err := s.deps.Store.ListBotsAll(ctx, s.deps.Store.Read(), projectID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]botView, 0, len(bots))
	for _, bot := range bots {
		views = append(views, s.botViewWithCurrent(ctx, bot))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"bots": views, "project_id": projectID},
	}, false)
}

func (s *Server) handleGetBot(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	bot, err := s.deps.Store.Bot(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	revision := bot.Revision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"bot": s.botViewWithCurrent(ctx, *bot)},
		revision: &revision,
	}, false)
}

func (s *Server) botViewWithCurrent(ctx context.Context, bot sqlite.Bot) botView {
	view := botViewOf(bot, nil)
	if bot.CurrentVersionID == nil {
		return view
	}
	version, err := s.deps.Store.BotVersion(ctx, s.deps.Store.Read(), *bot.CurrentVersionID)
	if err != nil {
		return view
	}
	var config preflight.BotConfig
	if err := json.Unmarshal([]byte(version.ConfigJSON), &config); err != nil {
		return view
	}
	v := botVersionViewOf(*version, config)
	view.CurrentVersion = &v
	return view
}

func botViewOf(bot sqlite.Bot, version *sqlite.BotVersion) botView {
	view := botView{
		ID: bot.ID, ProjectID: bot.ProjectID, Name: bot.Name, Enabled: bot.Enabled,
		MaxConcurrency: bot.MaxConcurrency, CurrentVersionID: bot.CurrentVersionID,
		Revision: bot.Revision, CreatedAt: bot.CreatedAt, UpdatedAt: bot.UpdatedAt,
		ArchivedAt: bot.ArchivedAt,
	}
	if version != nil {
		var config preflight.BotConfig
		if err := json.Unmarshal([]byte(version.ConfigJSON), &config); err == nil {
			v := botVersionViewOf(*version, config)
			view.CurrentVersion = &v
		}
	}
	return view
}

func botVersionViewOf(version sqlite.BotVersion, config preflight.BotConfig) botVersionView {
	return botVersionView{
		ID: version.ID, BotID: version.BotID, Number: version.Number, Config: config,
		ContentDigest: version.ContentDigest, CreatedBy: version.CreatedBy, CreatedAt: version.CreatedAt,
	}
}

// validateBotConfig normalizes, validates and digests a bot version config.
func (s *Server) validateBotConfig(ctx context.Context, tx *sql.Tx, projectID string, config preflight.BotConfig) (string, string, *apiError) {
	config.Normalize()
	if err := config.Validate(); err != nil {
		return "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, err.Error()).
			with("field", "config")
	}
	// Every selected material must exist in this project: a version cannot
	// reference a document from another project.
	for _, selection := range config.Materials {
		material, err := s.deps.Store.Material(ctx, tx, selection.MaterialID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"config.materials 引用了不存在的材料").
					with("field", "config.materials").with("material_id", selection.MaterialID)
			}
			return "", "", storeError(err)
		}
		if material.ProjectID != projectID {
			return "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"config.materials 引用了其它项目的材料").
				with("field", "config.materials").with("material_id", selection.MaterialID)
		}
	}
	digest, err := config.Digest()
	if err != nil {
		return "", "", newError(http.StatusInternalServerError, CodeInternal, "无法计算版本摘要")
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return "", "", newError(http.StatusInternalServerError, CodeInternal, "无法编码版本配置")
	}
	return string(raw), digest, nil
}

func (s *Server) recordBotVersionMaterials(ctx context.Context, tx *sql.Tx, versionID, projectID string, config preflight.BotConfig) *apiError {
	for _, selection := range config.Selection() {
		if err := s.deps.Store.InsertBotVersionMaterial(ctx, tx, versionID, projectID,
			selection.MaterialID, selection.Required, selection.Ordinal); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"材料选择无法记录").with("material_id", selection.MaterialID)
			}
			return storeError(err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Bindings and repository aliases
// ---------------------------------------------------------------------------

type bindingView struct {
	ID            string  `json:"id"`
	ProjectID     string  `json:"project_id"`
	RepoID        string  `json:"repo_id"`
	NodeID        string  `json:"node_id"`
	CanonicalPath string  `json:"canonical_path"`
	PathKey       string  `json:"path_key"`
	State         string  `json:"state"`
	ObservedHead  *string `json:"observed_head"`
	ObservedDirty *bool   `json:"observed_dirty"`
	ObservedAt    *int64  `json:"observed_at"`
	Revision      int64   `json:"revision"`
	CreatedAt     int64   `json:"created_at"`
	UpdatedAt     int64   `json:"updated_at"`
	ArchivedAt    *int64  `json:"archived_at,omitempty"`
}

func viewOfBinding(b sqlite.Binding) bindingView {
	return bindingView{
		ID: b.ID, ProjectID: b.ProjectID, RepoID: b.RepoID, NodeID: b.NodeID,
		CanonicalPath: b.CanonicalPath, PathKey: b.PathKey, State: b.State,
		ObservedHead: b.ObservedHead, ObservedDirty: b.ObservedDirty, ObservedAt: b.ObservedAt,
		Revision: b.Revision, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
		ArchivedAt: b.ArchivedAt,
	}
}

type createBindingRequest struct {
	RepoID string `json:"repo_id"`
	NodeID string `json:"node_id"`
	Path   string `json:"path"`
	// Confirmed is the manual repository confirmation (§4.2 "人工仓库确认").
	Confirmed bool   `json:"confirmed"`
	HeadOID   string `json:"head_oid"`
	Dirty     *bool  `json:"dirty"`
}

// handleCreateBinding binds a logical repository to a place on a node. The path
// is checked against the node's allowed root here and again on the node itself;
// a path already bound on the same node is refused, whichever entry point asked
// (§5.5 "已确认的入口共享目录保护").
func (s *Server) handleCreateBinding(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req createBindingRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	canonical, err := preflight.Canonical(req.Path)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
			"绑定路径必须是绝对路径，且不含 . 或 .. 段").
			with("field", "path").with("reason", err.Error()))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "binding.create", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		if _, err := s.deps.Store.Project(ctx, tx, projectID); err != nil {
			return result{}, err
		}
		node, err := s.deps.Store.Node(ctx, tx, req.NodeID)
		if err != nil {
			return result{}, err
		}
		repo, err := s.repositoryInProject(ctx, tx, projectID, req.RepoID)
		if err != nil {
			return result{}, err
		}
		if !preflight.Within(node.AllowedRoot, canonical, node.OS) {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
				"绑定路径不在节点允许的根目录内").
				with("path", canonical).with("allowed_root", node.AllowedRoot)
		}
		pathKey := preflight.Key(canonical, node.OS)
		now := s.nowMS()
		state := endpointStatePending
		var head *string
		if req.Confirmed {
			state = "confirmed"
			trimmed := strings.ToLower(strings.TrimSpace(req.HeadOID))
			if _, oidErr := preflight.ParseOID("sha1", trimmed); oidErr != nil {
				if _, oidErr2 := preflight.ParseOID("sha256", trimmed); oidErr2 != nil {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"head_oid 必须是完整的提交对象 ID").with("field", "head_oid")
				}
			}
			head = &trimmed
		}
		// A binding the same project, repository and node already had and that
		// was archived is revived in place. UNIQUE(project_id, repo_id, node_id)
		// still covers the archived row, so inserting a second one would be a
		// conflict; the path edit clears the archive mark, and this request's
		// confirmation is recorded again when it asks for one.
		existing, err := s.deps.Store.ListBindingsAll(ctx, tx, projectID, true)
		if err != nil {
			return result{}, err
		}
		var archived *sqlite.Binding
		for i := range existing {
			if existing[i].ArchivedAt != nil && existing[i].RepoID == repo.ID && existing[i].NodeID == node.ID {
				archived = &existing[i]
				break
			}
		}
		if archived != nil {
			updated, err := s.deps.Store.UpdateBindingPath(ctx, tx, archived.ID, canonical, pathKey, archived.Revision, now)
			if err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusConflict, CodeInvalidRequest,
						"该路径或该仓库已在此节点上绑定；同一节点的多个入口共用同一份占用").
						with("path", canonical).with("node_id", node.ID)
				}
				return result{}, lifecycleError(err)
			}
			if req.Confirmed {
				dirty := false
				if req.Dirty != nil {
					dirty = *req.Dirty
				}
				if err := s.deps.Store.ConfirmBinding(ctx, tx, updated.ID, *head, dirty, now); err != nil {
					return result{}, err
				}
				revived, err := s.deps.Store.Binding(ctx, tx, updated.ID)
				if err != nil {
					return result{}, err
				}
				updated = *revived
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: updated.ID,
				Action: audit.ActionBindingCreate, Result: audit.ResultOK,
				Summary: "重新启用已归档的绑定 " + repo.LogicalKey + " 到 " + canonical + " (" + state + ")",
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.created", updated.ID,
				map[string]any{"binding_id": updated.ID, "node_id": node.ID, "path_key": pathKey, "revived": true}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status:   http.StatusCreated,
				data:     map[string]any{"binding": viewOfBinding(updated)},
				revision: &revision,
				location: "/api/v1/bindings/" + updated.ID,
			}, nil
		}
		binding := sqlite.Binding{
			ID: uuid.NewString(), ProjectID: projectID, RepoID: repo.ID, NodeID: node.ID,
			CanonicalPath: canonical, PathKey: pathKey, State: state,
			ObservedHead: head, ObservedDirty: req.Dirty, Revision: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if req.Confirmed {
			at := now
			binding.ObservedAt = &at
		}
		if err := s.deps.Store.InsertBinding(ctx, tx, binding); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeInvalidRequest,
					"该路径或该仓库已在此节点上绑定；同一节点的多个入口共用同一份占用").
					with("path", canonical).with("node_id", node.ID)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: binding.ID,
			Action: audit.ActionBindingCreate, Result: audit.ResultOK,
			Summary: "绑定仓库 " + repo.LogicalKey + " 到 " + canonical + " (" + state + ")",
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.created", binding.ID,
			map[string]any{"binding_id": binding.ID, "node_id": node.ID, "path_key": pathKey}, now); err != nil {
			return result{}, err
		}
		revision := binding.Revision
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"binding": viewOfBinding(binding)},
			revision: &revision,
			location: "/api/v1/bindings/" + binding.ID,
		}, nil
	})
}

type confirmBindingRequest struct {
	HeadOID string `json:"head_oid"`
	Dirty   bool   `json:"dirty"`
}

// handleConfirmBinding records the manual repository confirmation together with
// the observed HEAD and dirty state.
func (s *Server) handleConfirmBinding(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	bindingID := r.PathValue("id")
	var req confirmBindingRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	head := strings.ToLower(strings.TrimSpace(req.HeadOID))
	if _, oidErr := preflight.ParseOID("sha1", head); oidErr != nil {
		if _, oidErr2 := preflight.ParseOID("sha256", head); oidErr2 != nil {
			writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"head_oid 必须是完整的提交对象 ID").with("field", "head_oid"))
			return
		}
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "binding.confirm", target: bindingID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		binding, err := s.deps.Store.Binding(ctx, tx, bindingID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"确认绑定必须带 If-Match").with("current_revision", binding.Revision)
		}
		if *in.ifMatch != binding.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"绑定修订已变化，请重新读取后重试").
				with("current_revision", binding.Revision).with("provided_revision", *in.ifMatch)
		}
		now := s.nowMS()
		if err := s.deps.Store.ConfirmBinding(ctx, tx, binding.ID, head, req.Dirty, now); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Binding(ctx, tx, binding.ID)
		if err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: binding.ID,
			Action: audit.ActionBindingConfirm, Result: audit.ResultOK,
			Summary: "确认绑定 " + binding.CanonicalPath + " HEAD=" + head[:12],
		}, now); err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status:   http.StatusOK,
			data:     map[string]any{"binding": viewOfBinding(*updated)},
			revision: &revision,
		}, nil
	})
}

func (s *Server) handleListBindings(w http.ResponseWriter, r *http.Request) {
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
	bindings, err := s.deps.Store.ListBindingsAll(ctx, s.deps.Store.Read(), projectID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]bindingView, 0, len(bindings))
	for _, b := range bindings {
		views = append(views, viewOfBinding(b))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"bindings": views, "project_id": projectID},
	}, false)
}

type createRepositoryAliasRequest struct {
	TrustedRemote string `json:"trusted_remote"`
}

// releaseArchivedAliases drops the alias rows an archived logical repository of
// the project still held for one trusted remote, and records one audit event
// per released repository (#85).
//
// An archived repository keeps its history but no longer owns a remote. The
// claim that follows decides whether the remote is free: a live repository of
// the same project still keeps it, which the unique index refuses.
func (s *Server) releaseArchivedAliases(ctx context.Context, tx *sql.Tx, r *http.Request,
	projectID, remote, actorID string, now int64) error {
	released, err := s.deps.Store.ReleaseArchivedRepositoryAliases(ctx, tx, projectID, remote)
	if err != nil {
		return err
	}
	for _, repoID := range released {
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: actorID, ObjectID: repoID,
			Action: audit.ActionRepoAliasRelease, Result: audit.ResultOK,
			Summary: "已归档逻辑仓库释放远端别名 " + remote,
		}, now); err != nil {
			return err
		}
	}
	return nil
}

// handleCreateRepositoryAlias records a human confirmed remote for a logical
// repository. One remote identifies one logical repository inside a project: a
// fork or a mirror with another remote is never merged into it by name (§3.2
// "远端别名经人确认，fork 不自动合并").
func (s *Server) handleCreateRepositoryAlias(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	repoID := r.PathValue("repoID")
	var req createRepositoryAliasRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	remote := strings.TrimSpace(req.TrustedRemote)
	if remote == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"trusted_remote 不能为空").with("field", "trusted_remote"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "repository.alias_create", target: repoID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		repo, err := s.repositoryInProject(ctx, tx, projectID, repoID)
		if err != nil {
			return result{}, err
		}
		now := s.nowMS()
		if err := s.releaseArchivedAliases(ctx, tx, r, projectID, remote, sc.actorID, now); err != nil {
			return result{}, err
		}
		aliasID := uuid.NewString()
		if err := s.deps.Store.InsertRepositoryAlias(ctx, tx, aliasID, repo.ID, projectID, remote, sc.actorID, now); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeAliasConflict,
					"该远端已归属本项目中的另一个逻辑仓库，不按名称合并").
					with("trusted_remote", remote).with("repo_id", repo.ID)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: repo.ID,
			Action: audit.ActionRepoAliasCreate, Result: audit.ResultOK,
			Summary: "确认远端别名 " + remote + " -> " + repo.LogicalKey,
		}, now); err != nil {
			return result{}, err
		}
		revision := repo.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"alias": map[string]any{
				"id": aliasID, "repo_id": repo.ID, "project_id": projectID,
				"trusted_remote": remote, "confirmed_by": sc.actorID, "confirmed_at": now,
			}},
			revision: &revision,
		}, nil
	})
}

// repositoryInProject loads a repository and refuses one of another project.
func (s *Server) repositoryInProject(ctx context.Context, q sqlite.Querier, projectID, repoID string) (*sqlite.Repository, error) {
	repos, err := s.deps.Store.ListRepositories(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	for i := range repos {
		if repos[i].ID == repoID {
			return &repos[i], nil
		}
	}
	return nil, newError(http.StatusNotFound, CodeNotFound, "该项目中没有这个逻辑仓库").
		with("repo_id", repoID)
}
