package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// maxNameLength bounds human readable names.
const maxNameLength = 200

// projectView is the API shape of a project.
type projectView struct {
	ID           string `json:"id"`
	WorkspaceID  string `json:"workspace_id"`
	OwnerActorID string `json:"owner_actor_id"`
	Name         string `json:"name"`
	Revision     int64  `json:"revision"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
	ArchivedAt   *int64 `json:"archived_at"`
}

func viewOfProject(p sqlite.Project) projectView {
	return projectView{
		ID:           p.ID,
		WorkspaceID:  p.WorkspaceID,
		OwnerActorID: p.OwnerActorID,
		Name:         p.Name,
		Revision:     p.Revision,
		CreatedAt:    p.CreatedAt,
		UpdatedAt:    p.UpdatedAt,
		ArchivedAt:   p.ArchivedAt,
	}
}

// repositoryAliasView is the API shape of one confirmed remote alias.
type repositoryAliasView struct {
	ID            string `json:"id"`
	RepoID        string `json:"repo_id"`
	ProjectID     string `json:"project_id"`
	TrustedRemote string `json:"trusted_remote"`
	ConfirmedBy   string `json:"confirmed_by"`
	ConfirmedAt   int64  `json:"confirmed_at"`
}

func viewOfRepositoryAlias(a sqlite.RepositoryAlias) repositoryAliasView {
	return repositoryAliasView{
		ID:            a.ID,
		RepoID:        a.RepoID,
		ProjectID:     a.ProjectID,
		TrustedRemote: a.TrustedRemote,
		ConfirmedBy:   a.ConfirmedBy,
		ConfirmedAt:   a.ConfirmedAt,
	}
}

// repositoryView is the API shape of a logical repository.
type repositoryView struct {
	ID              string                `json:"id"`
	ProjectID       string                `json:"project_id"`
	LogicalKey      string                `json:"logical_key"`
	DefaultBaseline *string               `json:"default_baseline"`
	Revision        int64                 `json:"revision"`
	CreatedAt       int64                 `json:"created_at"`
	UpdatedAt       int64                 `json:"updated_at"`
	ArchivedAt      *int64                `json:"archived_at,omitempty"`
	Aliases         []repositoryAliasView `json:"aliases"`
}

type createProjectRequest struct {
	Name string `json:"name"`
}

type renameProjectRequest struct {
	Name string `json:"name"`
}

type createRepositoryRequest struct {
	LogicalKey      string `json:"logical_key"`
	DefaultBaseline string `json:"default_baseline"`
	TrustedRemote   string `json:"trusted_remote"`
}

// requireWritable refuses business writes while the installation is in
// recovery mode (§11.3). It runs inside the write transaction so the decision
// uses the committed installation row.
func (s *Server) requireWritable(ctx context.Context, tx *sql.Tx) *apiError {
	inst, err := s.deps.Store.Installation(ctx, tx)
	if err != nil {
		return storeError(err)
	}
	if inst.Mode != sqlite.ModeActive {
		return newError(http.StatusForbidden, CodeRecoveryReadOnly,
			"服务处于恢复只读模式，需由用户确认激活后才能写入").
			with("mode", string(inst.Mode))
	}
	return nil
}

func checkName(field, value string) (string, *apiError) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, field+" 不能为空").
			with("field", field)
	}
	if utf8.RuneCountInString(trimmed) > maxNameLength {
		return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, field+" 过长").
			with("field", field).with("max_length", maxNameLength)
	}
	return trimmed, nil
}

// handleCreateProject creates a project. The write is idempotent per key.
func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	var req createProjectRequest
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

	s.runIdempotent(w, r, sc, idemRequest{operation: "project.create"}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		identity, err := s.deps.Store.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return result{}, err
		}
		project := sqlite.Project{
			ID:           uuid.NewString(),
			WorkspaceID:  identity.Workspace.ID,
			OwnerActorID: sc.actorID,
			Name:         name,
			Revision:     1,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := s.deps.Store.InsertProject(ctx, tx, project); err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  project.ID,
			Action:    audit.ActionProjectCreate,
			Result:    audit.ResultOK,
			Summary:   "创建项目 " + name,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "project.created", project.ID,
			map[string]any{"project_id": project.ID, "name": project.Name, "revision": project.Revision}, now); err != nil {
			return result{}, err
		}
		revision := project.Revision
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"project": viewOfProject(project)},
			revision: &revision,
			location: "/api/v1/projects/" + project.ID,
		}, nil
	})
}

// handleListProjects lists the projects of the personal workspace.
func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	now := s.nowMS()
	identity, err := s.deps.Store.EnsurePersonalIdentity(r.Context(), s.deps.Store.Read(), now)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	projects, err := s.deps.Store.ListProjectsAll(r.Context(), s.deps.Store.Read(), identity.Workspace.ID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]projectView, 0, len(projects))
	for _, p := range projects {
		views = append(views, viewOfProject(p))
	}
	_ = sc
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"projects": views, "workspace_id": identity.Workspace.ID},
	}, false)
}

// handleGetProject returns one project with its revision as an ETag.
func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	project, err := s.deps.Store.Project(r.Context(), s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	revision := project.Revision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"project": viewOfProject(*project)},
		revision: &revision,
	}, false)
}

// handleRenameProject requires If-Match and refuses a stale revision with 412.
func (s *Server) handleRenameProject(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req renameProjectRequest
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

	// The target is the addressed project: the same key aimed at another
	// project must conflict instead of replaying this one's result.
	s.runIdempotent(w, r, sc, idemRequest{operation: "project.update", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		project, err := s.deps.Store.Project(ctx, tx, projectID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"修改必须带 If-Match").with("current_revision", project.Revision)
		}
		if *in.ifMatch != project.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"修订已变化，请重新读取后重试").
				with("current_revision", project.Revision).
				with("provided_revision", *in.ifMatch)
		}
		now := s.nowMS()
		if err := s.deps.Store.UpdateProjectName(ctx, tx, project.ID, name, project.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		updated, err := s.deps.Store.Project(ctx, tx, project.ID)
		if err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  updated.ID,
			Action:    audit.ActionProjectUpdate,
			Result:    audit.ResultOK,
			Summary:   "项目改名为 " + name,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "project.updated", updated.ID,
			map[string]any{"project_id": updated.ID, "name": updated.Name, "revision": updated.Revision}, now); err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status:   http.StatusOK,
			data:     map[string]any{"project": viewOfProject(*updated)},
			revision: &revision,
		}, nil
	})
}

// handleCreateRepository adds a logical repository to a project.
func (s *Server) handleCreateRepository(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	var req createRepositoryRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	logicalKey, apiErr := checkName("logical_key", req.LogicalKey)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "repository.create", target: projectID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		if _, err := s.deps.Store.Project(ctx, tx, projectID); err != nil {
			return result{}, err
		}
		now := s.nowMS()
		repo := sqlite.Repository{
			ID:         uuid.NewString(),
			ProjectID:  projectID,
			LogicalKey: logicalKey,
			Revision:   1,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if baseline := strings.TrimSpace(req.DefaultBaseline); baseline != "" {
			repo.DefaultBaseline = &baseline
		}
		if err := s.deps.Store.InsertRepository(ctx, tx, repo); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeRepositoryExists,
					"该逻辑仓库标识在此项目中已存在").with("logical_key", logicalKey)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  repo.ID,
			Action:    audit.ActionRepoCreate,
			Result:    audit.ResultOK,
			Summary:   "登记逻辑仓库 " + logicalKey,
		}, now); err != nil {
			return result{}, err
		}
		aliases := []repositoryAliasView{}
		if remote := strings.TrimSpace(req.TrustedRemote); remote != "" {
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
				RequestID: requestID(r),
				ActorID:   sc.actorID,
				ObjectID:  repo.ID,
				Action:    audit.ActionRepoAliasCreate,
				Result:    audit.ResultOK,
				Summary:   "确认远端别名 " + remote + " -> " + repo.LogicalKey,
			}, now); err != nil {
				return result{}, err
			}
			aliases = append(aliases, repositoryAliasView{
				ID:            aliasID,
				RepoID:        repo.ID,
				ProjectID:     projectID,
				TrustedRemote: remote,
				ConfirmedBy:   sc.actorID,
				ConfirmedAt:   now,
			})
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.created", repo.ID,
			map[string]any{"repository_id": repo.ID, "project_id": projectID, "logical_key": repo.LogicalKey}, now); err != nil {
			return result{}, err
		}
		revision := repo.Revision
		view := repositoryView{
			ID:              repo.ID,
			ProjectID:       repo.ProjectID,
			LogicalKey:      repo.LogicalKey,
			DefaultBaseline: repo.DefaultBaseline,
			Revision:        repo.Revision,
			CreatedAt:       repo.CreatedAt,
			UpdatedAt:       repo.UpdatedAt,
			ArchivedAt:      repo.ArchivedAt,
			Aliases:         aliases,
		}
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"repository": view},
			revision: &revision,
			location: "/api/v1/projects/" + projectID + "/repositories",
		}, nil
	})
}

// handleListRepositories lists the repositories of a project.
func (s *Server) handleListRepositories(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	if _, err := s.deps.Store.Project(r.Context(), s.deps.Store.Read(), projectID); err != nil {
		writeError(w, r, storeError(err))
		return
	}
	repos, err := s.deps.Store.ListRepositoriesAll(r.Context(), s.deps.Store.Read(), projectID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	aliasRows, err := s.deps.Store.ListRepositoryAliases(r.Context(), s.deps.Store.Read(), projectID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	aliasesByRepo := make(map[string][]repositoryAliasView, len(repos))
	for _, a := range aliasRows {
		aliasesByRepo[a.RepoID] = append(aliasesByRepo[a.RepoID], viewOfRepositoryAlias(a))
	}
	views := make([]repositoryView, 0, len(repos))
	for _, repo := range repos {
		aliases := aliasesByRepo[repo.ID]
		if aliases == nil {
			aliases = []repositoryAliasView{}
		}
		views = append(views, repositoryView{
			ID:              repo.ID,
			ProjectID:       repo.ProjectID,
			LogicalKey:      repo.LogicalKey,
			DefaultBaseline: repo.DefaultBaseline,
			Revision:        repo.Revision,
			CreatedAt:       repo.CreatedAt,
			UpdatedAt:       repo.UpdatedAt,
			Aliases:         aliases,
		})
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"repositories": views, "project_id": projectID},
	}, false)
}
