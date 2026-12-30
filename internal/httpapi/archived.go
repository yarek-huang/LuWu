package httpapi

// Archived objects are logically deleted (#88). Removing something in this
// product is never a rewrite of history: an object a run, a snapshot or an
// audit trail still names is archived instead of dropped, and the row stays
// readable for the archive list, the read only detail view and the restore
// call. Everywhere else an archived object is a deleted object: it is not a
// target of an operation, not a parent a child may be written under and not
// an input any business decision is derived from.
//
// The store reads a row by id with its archive mark intact, because the three
// paths above need it. The guards here are therefore what turns the mark into
// the refusal at the write entry points: a missing object keeps the 404 every
// handler already answered, an archived one answers 409 CONFLICT with the
// object named, the same shape the store's own `仓库已归档` conflict has.

import (
	"context"
	"errors"
	"net/http"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Archived object names used in the refusal message. They are the words the
// interface shows, not internal identifiers.
const (
	archivedObjectNode       = "节点"
	archivedObjectProject    = "项目"
	archivedObjectRepository = "逻辑仓库"
	archivedObjectBinding    = "绑定"
	archivedObjectBot        = "Bot"
	archivedObjectMaterial   = "材料"
	archivedObjectTask       = "任务"
)

// archivedConflict is the refusal every write entry point answers for an
// object that is only archived: the object is gone for writing, and the one
// way forward is to restore it first.
func archivedConflict(object string) *apiError {
	return newError(http.StatusConflict, CodeConflict, object+"已归档，请先恢复后再操作")
}

// asAPIError renders what a live guard returned outside a write transaction:
// the archived refusal carries its own status, text and details, everything
// else takes the store mapping every handler already answers with.
func asAPIError(err error) *apiError {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return storeError(err)
}

// taskArchived reports whether a task is logically deleted. A task is archived
// by its state, and the archive call also stamps archived_at; either one is
// enough, so a row written by an older path is still refused.
func taskArchived(task *sqlite.Task) bool {
	return task.State == "archived" || task.ArchivedAt != nil
}

// liveNode reads a node for a write, refusing an archived one. A missing node
// answers the same ErrNotFound every caller already mapped to 404.
func (s *Server) liveNode(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Node, error) {
	node, err := s.deps.Store.Node(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if node.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectNode).with("node_id", node.ID)
	}
	return node, nil
}

// liveProject reads a project for a write, refusing an archived one. Every
// child object a project owns is written under it, so this is also the gate
// that stops a repository, binding, material, bot, task or distribution being
// created under an archived project.
func (s *Server) liveProject(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Project, error) {
	project, err := s.deps.Store.Project(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if project.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectProject).with("project_id", project.ID)
	}
	return project, nil
}

// liveRepository reads a logical repository of a project for a write, refusing
// an archived one. The archived row is read on purpose: without the archive
// mark the caller could not tell a deleted repository from a missing one, and
// the contract answers 409 with the reason instead of a bare 404.
//
// The project the repository belongs to is checked first: an archived project
// is deleted as a whole, so a still live repository under it is not writable
// either. The project check never comes back here, so the two cannot recurse.
func (s *Server) liveRepository(ctx context.Context, q sqlite.Querier, projectID, repoID string) (*sqlite.Repository, error) {
	if _, err := s.liveProject(ctx, q, projectID); err != nil {
		return nil, err
	}
	repo, err := s.repositoryByIDIn(ctx, q, projectID, repoID)
	if err != nil {
		return nil, err
	}
	if repo.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectRepository).with("repo_id", repo.ID)
	}
	return repo, nil
}

// liveBinding reads a binding for a write, refusing an archived one. Reviving
// an archived binding is the create call's job (it re-creates the same slot),
// never an edit of the archived row in place.
//
// A binding is only ever a binding of a project onto a repository, so both
// parents are checked here: archiving a project or a repository deletes the
// checkout for writing without having to touch every binding row under it.
func (s *Server) liveBinding(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Binding, error) {
	binding, err := s.deps.Store.Binding(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if binding.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectBinding).with("binding_id", binding.ID)
	}
	if _, err := s.liveRepository(ctx, q, binding.ProjectID, binding.RepoID); err != nil {
		return nil, err
	}
	return binding, nil
}

// liveBot reads a bot for a write, refusing an archived one. A bot lives in a
// project, so an archived project closes its bot for writing as well.
func (s *Server) liveBot(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Bot, error) {
	bot, err := s.deps.Store.Bot(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if bot.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectBot).with("bot_id", bot.ID)
	}
	if _, err := s.liveProject(ctx, q, bot.ProjectID); err != nil {
		return nil, err
	}
	return bot, nil
}

// liveMaterial reads a material for a write, refusing an archived one. A new
// version or an authorisation of an archived material is refused: the material
// is deleted for everyone but its archive detail and its restore.
func (s *Server) liveMaterial(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Material, error) {
	material, err := s.deps.Store.Material(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if material.ArchivedAt != nil {
		return nil, archivedConflict(archivedObjectMaterial).with("material_id", material.ID)
	}
	if _, err := s.liveProject(ctx, q, material.ProjectID); err != nil {
		return nil, err
	}
	return material, nil
}

// liveTask reads a task for a write, refusing an archived one. Everything a
// task carries — assignments, deliveries, candidates, evidence, conflicts,
// acceptance, preflights, dispatch and cancel — is a write under it, so this
// is the gate that stops work being added to a deleted task.
//
// The task is read for its project too: an archived project takes its tasks
// with it, and an existing task under it is no longer a writable target even
// though its own row is untouched.
func (s *Server) liveTask(ctx context.Context, q sqlite.Querier, id string) (*sqlite.Task, error) {
	task, err := s.deps.Store.Task(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if taskArchived(task) {
		return nil, archivedConflict(archivedObjectTask).
			with("task_id", task.ID).with("state", task.State)
	}
	if _, err := s.liveProject(ctx, q, task.ProjectID); err != nil {
		return nil, err
	}
	return task, nil
}
