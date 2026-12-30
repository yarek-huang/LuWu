package httpapi

// Lifecycle endpoints (#81, #82): the edit, delete, archive and restore calls
// every business object of the control service shares, plus the managed
// credential revocation and Git host trust removal that sit beside them.
//
// The rules are the ones the store's lifecycle layer already enforces; this
// file is the HTTP wiring around it:
//
//   - a delete removes a row nothing references and archives one history still
//     needs; the store decides which, inside its own savepoint, and reports the
//     mode it took so the response says exactly what happened;
//   - an object still occupied by a live run, an unfinished job, a live binding
//     or a downstream reference answers 409 RESOURCE_BUSY with the reason the
//     store gave, never a silent cascade;
//   - a stale revision answers 412 REVISION_CONFLICT, a missing If-Match 428;
//   - after a node delete or archive the managed runtime registration is
//     dropped, and a restored node is registered again from its stored profile.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Error codes of the lifecycle endpoints. They sit here rather than in
// errors.go because they belong to this feature only.
const (
	// CodeResourceBusy: the object is still occupied by something alive (an
	// active run, an unfinished job, a live binding or a referenced credential)
	// and must be released first.
	CodeResourceBusy = "RESOURCE_BUSY"
	// CodeRevisionConflict: the revision precondition no longer matches the
	// stored row. Same 412 the If-Match checks have always answered.
	CodeRevisionConflict = "REVISION_CONFLICT"
)

// Audit action names of the lifecycle verbs. They follow the
// `<object>.<verb>` shape of internal/audit.
const (
	actionNodeDelete         = "node.delete"
	actionNodeRestore        = "node.restore"
	actionNodeEndpointDelete = "node.endpoint_delete"
	actionNodeManagedProfile = "node.managed_profile"
	actionCredentialKeyDel   = "provision.ssh_key_delete"
	actionCredentialTokDel   = "provision.token_delete"
	actionGitHostRemove      = "provision.git_host_remove"
	actionProjectDelete      = "project.delete"
	actionProjectRestore     = "project.restore"
	actionRepoUpdate         = "repository.update"
	actionRepoDelete         = "repository.delete"
	actionRepoRestore        = "repository.restore"
	actionRepoAliasDelete    = "repository.alias_delete"
	actionBindingUpdate      = "binding.update"
	actionBindingDelete      = "binding.delete"
	actionBindingRestore     = "binding.restore"
	actionBotArchive         = "bot.archive"
	actionBotRestore         = "bot.restore"
	actionMaterialUpdate     = "material.update"
	actionMaterialArchive    = "material.archive"
	actionMaterialRestore    = "material.restore"
	actionTaskArchive        = "task.archive"
	actionTaskRestore        = "task.restore"
	actionAssignmentRetire   = "assignment.retire"
)

// includeArchivedQuery reports whether the listing asked for archived rows
// too. Only "1" and "true" opt in: the default is the live view every page
// has always read.
func includeArchivedQuery(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_archived"))) {
	case "1", "true":
		return true
	}
	return false
}

// lifecycleError maps the lifecycle layer's sentinels onto the contract:
// ErrResourceBusy 409 RESOURCE_BUSY, ErrRevisionConflict 412 REVISION_CONFLICT,
// ErrConflict 409 CONFLICT, ErrNotFound 404. The detail the store wrapped is
// carried as the message so a person reads why the object is busy.
func lifecycleError(err error) error {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return err
	}
	switch {
	case errors.Is(err, sqlite.ErrResourceBusy):
		message := detailAfter(err, "sqlite: resource busy:")
		if message == "" {
			message = "对象仍被占用，不能完成此操作"
		}
		return newError(http.StatusConflict, CodeResourceBusy, message)
	case errors.Is(err, sqlite.ErrRevisionConflict):
		return newError(http.StatusPreconditionFailed, CodeRevisionConflict,
			"修订已变化，请重新读取后重试")
	case errors.Is(err, sqlite.ErrConflict):
		message := detailAfter(err, "sqlite: conflict:")
		if message == "" {
			message = "该操作与现有对象冲突"
		}
		return newError(http.StatusConflict, CodeConflict, message)
	case errors.Is(err, sqlite.ErrNotFound):
		return newError(http.StatusNotFound, CodeNotFound, "对象不存在")
	}
	return storeError(err)
}

// detailAfter strips the sentinel prefix off a wrapped store error, leaving the
// human readable reason (or "" when the error carried none).
func detailAfter(err error, prefix string) string {
	message := err.Error()
	if idx := strings.Index(message, prefix); idx >= 0 {
		return strings.TrimSpace(message[idx+len(prefix):])
	}
	return ""
}

// optionalBody reads a request body that may be absent (DELETE calls and the
// restore calls send none, or "{}"). An absent or blank body is the empty
// object, so the idempotency digest of "no body" equals the one of "{}".
func (s *Server) optionalBody(w http.ResponseWriter, r *http.Request) ([]byte, *apiError) {
	if r.Body == nil || r.ContentLength == 0 {
		return []byte("{}"), nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, newError(http.StatusRequestEntityTooLarge, CodeInvalidBody, "请求体超过大小上限")
		}
		return nil, newError(http.StatusBadRequest, CodeInvalidRequest, "无法读取请求体")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return []byte("{}"), nil
	}
	return raw, nil
}

// lifecycleGuard is the admission chain of the plain lifecycle writes: session,
// Origin, CSRF, then the request envelope (Idempotency-Key, If-Match).
func (s *Server) lifecycleGuard(w http.ResponseWriter, r *http.Request) (*http.Request, *sessionContext, bool) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return r, nil, false
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, false
	}
	return r, sc, true
}

// managedLifecycleGate is lifecycleGuard plus the managed-service checks: the
// managed layer must exist and the installation must not be a read-only copy.
func (s *Server) managedLifecycleGate(w http.ResponseWriter, r *http.Request) (*http.Request, *sessionContext, *provision.Service, bool) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return r, nil, nil, false
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, nil, false
	}
	return r, sc, svc, true
}

// requireIfMatch enforces the presence of the revision precondition.
func requireIfMatch(in idemInput, action string, current int64) *apiError {
	if in.ifMatch == nil {
		return newError(http.StatusPreconditionRequired, CodePreconditionRequired,
			action+"必须带 If-Match").with("current_revision", current)
	}
	return nil
}

func revisionConflict(current, provided int64) *apiError {
	return newError(http.StatusPreconditionFailed, CodeRevisionConflict,
		"修订已变化，请重新读取后重试").
		with("current_revision", current).with("provided_revision", provided)
}

// existsInTx runs one `SELECT EXISTS(...)` probe inside the caller's querier.
func existsInTx(ctx context.Context, q sqlite.Querier, query string, args ...any) (bool, error) {
	var found int
	if err := q.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
		return false, err
	}
	return found != 0, nil
}

// provisionProfileOf turns a stored managed profile into the connector's
// profile shape, the same field-for-field mapping the provisioning service
// uses when it registers stored profiles at start.
func provisionProfileOf(p sqlite.ProvisionProfile) provision.Profile {
	return provision.Profile{
		NodeID:        p.NodeID,
		ConnectionRef: p.ConnectionRef,
		Host:          p.Host,
		Port:          p.Port,
		User:          p.User,
		CredentialRef: p.CredentialRef,
		HostKey:       p.HostKey,
		Root:          p.AllowedRoot,
	}
}

// reRegisterManagedProfile puts one node's stored managed connection back into
// the runtime registry after the node was restored from the archive. A build
// without a managed layer, or a node without a stored profile, does nothing.
func (s *Server) reRegisterManagedProfile(ctx context.Context, nodeID string) {
	svc := s.deps.Provision
	if svc == nil || !svc.Enabled() {
		return
	}
	prof, err := s.deps.Store.ProvisionProfile(ctx, s.deps.Store.Read(), nodeID)
	if err != nil {
		return
	}
	_ = svc.RegisterProfile(provisionProfileOf(*prof))
}

// ---------------------------------------------------------------------------
// Nodes, endpoints and the managed profile (#81)
// ---------------------------------------------------------------------------

// handleDeleteNode removes a node for real when nothing references it and
// archives it otherwise. After the write commits the node's runtime managed
// registration is dropped when the managed layer is enabled.
func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var forget string
	s.runIdempotent(w, r, sc, idemRequest{operation: actionNodeDelete, target: nodeID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			node, err := s.deps.Store.Node(ctx, tx, nodeID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "删除节点", node.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			mode, updated, err := s.deps.Store.RemoveOrArchiveNode(ctx, tx, nodeID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			forget = node.ID
			if mode == "deleted" {
				if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
					RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
					Action: actionNodeDelete, Result: audit.ResultOK,
					Summary: "删除节点 " + node.DisplayName,
				}, now); err != nil {
					return result{}, err
				}
				if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.deleted", node.ID,
					map[string]any{"node_id": node.ID}, now); err != nil {
					return result{}, err
				}
				return result{status: http.StatusOK,
					data: map[string]any{"mode": "deleted", "node_id": node.ID}}, nil
			}
			endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, tx, node.ID)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
				Action: "node.archive", Result: audit.ResultOK,
				Summary: "归档节点 " + node.DisplayName,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.archived", node.ID,
				map[string]any{"node_id": node.ID}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "node_id": node.ID,
					"node": viewOfNode(*updated, endpoints),
				},
				revision: &revision,
			}, nil
		})
	s.afterCommit(r.Context(), sc.actorID, actionNodeDelete, idempotencyKey(r), forget != "", func(ctx context.Context) {
		if svc := s.deps.Provision; svc != nil && svc.Enabled() {
			_ = svc.ForgetNode(forget)
		}
	})
}

// handleRestoreNode clears a node's archive mark and registers its stored
// managed connection with the managed layer again.
func (s *Server) handleRestoreNode(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var restoredID string
	s.runIdempotent(w, r, sc, idemRequest{operation: actionNodeRestore, target: nodeID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			node, err := s.deps.Store.Node(ctx, tx, nodeID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复节点", node.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreNode(ctx, tx, nodeID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, tx, nodeID)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionNodeRestore, Result: audit.ResultOK,
				Summary: "恢复节点 " + restored.DisplayName,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.restored", restored.ID,
				map[string]any{"node_id": restored.ID}, now); err != nil {
				return result{}, err
			}
			restoredID = restored.ID
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"node": viewOfNode(restored, endpoints)},
				revision: &revision,
			}, nil
		})
	s.afterCommit(r.Context(), sc.actorID, actionNodeRestore, idempotencyKey(r), restoredID != "", func(ctx context.Context) {
		s.reRegisterManagedProfile(ctx, restoredID)
	})
}

// handleDeleteNodeEndpoint removes one entry point of a node. The store refuses
// the last entry point and any endpoint a capability snapshot or managed
// connection still references.
func (s *Server) handleDeleteNodeEndpoint(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	endpointID := r.PathValue("endpointID")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionNodeEndpointDelete, target: nodeID + "/" + endpointID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			node, err := s.liveNode(ctx, tx, nodeID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			now := s.nowMS()
			if err := s.deps.Store.DeleteNodeEndpoint(ctx, tx, nodeID, endpointID, now); err != nil {
				return result{}, lifecycleError(err)
			}
			endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, tx, nodeID)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
				Action: actionNodeEndpointDelete, Result: audit.ResultOK,
				Summary: "删除节点 " + node.DisplayName + " 的入口 " + endpointID,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.endpoint_deleted", node.ID,
				map[string]any{"node_id": node.ID, "endpoint_id": endpointID}, now); err != nil {
				return result{}, err
			}
			revision := node.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"deleted": true, "endpoint_id": endpointID,
					"node": viewOfNode(*node, endpoints),
				},
				revision: &revision,
			}, nil
		})
}

type managedProfileCredentialRequest struct {
	CredentialRef string `json:"credential_ref"`
}

// handleUpdateNodeManagedProfile rotates which external credential reference a
// node's managed connection names. Only the reference travels; the credential
// value never does.
func (s *Server) handleUpdateNodeManagedProfile(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedLifecycleGate(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	var req managedProfileCredentialRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	ref := strings.TrimSpace(req.CredentialRef)
	if ref == "" || (ref != "agent" && !managedKeyPattern.MatchString(ref)) {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"credential_ref 只能是 agent 或托管目录 keys/ 下的密钥文件名；界面只发送引用，绝不发送私钥、口令或令牌").
			with("field", "credential_ref"))
		return
	}
	if apiErr := checkManagedCredential(svc.ConnectorDir(), ref); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var registered *sqlite.ProvisionProfile
	s.runIdempotent(w, r, sc, idemRequest{operation: actionNodeManagedProfile, target: nodeID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if _, err := s.liveNode(ctx, tx, nodeID); err != nil {
				return result{}, lifecycleError(err)
			}
			now := s.nowMS()
			prof, err := s.deps.Store.UpdateProvisionProfileCredential(ctx, tx, nodeID, ref, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: nodeID,
				Action: actionNodeManagedProfile, Result: audit.ResultOK,
				Summary: "节点 " + nodeID + " 的受管连接凭据引用改为 " + ref,
			}, now); err != nil {
				return result{}, err
			}
			registered = &prof
			return result{
				status: http.StatusOK,
				data:   map[string]any{"profile": viewOfProvisionProfile(prof)},
			}, nil
		})
	if registered != nil {
		s.afterCommit(r.Context(), sc.actorID, actionNodeManagedProfile, idempotencyKey(r), true, func(ctx context.Context) {
			_ = svc.RegisterProfile(provisionProfileOf(*registered))
		})
	}
}

// ---------------------------------------------------------------------------
// Managed credential revocation and Git host trust (§81)
// ---------------------------------------------------------------------------

// handleDeleteManagedSSHKey removes one managed SSH key pair. The key is
// refused while an unfinished provision job or a live (not archived) node's
// managed connection still names it: releasing it under a job or a node in use
// would break the next connection that assumes the key is there.
func (s *Server) handleDeleteManagedSSHKey(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedLifecycleGate(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if !managedKeyPattern.MatchString(name) || name == "agent" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"name 必须是字母数字开头、仅含字母数字与 . _ - 的名字，且不能使用保留名 agent").
			with("field", "name"))
		return
	}
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionCredentialKeyDel, target: name}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			busyJob, err := existsInTx(ctx, tx,
				`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE credential_ref = ? AND state IN ('queued', 'running', 'unknown'))`,
				name)
			if err != nil {
				return result{}, err
			}
			if busyJob {
				return result{}, newError(http.StatusConflict, CodeResourceBusy,
					"该 SSH 钥匙仍被未完成的装配或分发作业引用，请先等待作业结束或取消").
					with("credential_ref", name)
			}
			busyNode, err := existsInTx(ctx, tx,
				`SELECT EXISTS(SELECT 1 FROM managed_node_profiles p JOIN nodes n ON n.id = p.node_id
				                WHERE p.credential_ref = ? AND n.archived_at IS NULL)`, name)
			if err != nil {
				return result{}, err
			}
			if busyNode {
				return result{}, newError(http.StatusConflict, CodeResourceBusy,
					"该 SSH 钥匙仍被未归档节点的受管连接引用，请先切换节点凭据或归档节点").
					with("credential_ref", name)
			}
			if err := managedssh.DeleteKey(svc.ConnectorDir(), name); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return result{}, newError(http.StatusNotFound, CodeNotFound,
						"托管目录里没有这个 SSH 钥匙").with("name", name)
				}
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"删除托管 SSH 钥匙失败").with("name", name)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: name,
				Action: actionCredentialKeyDel, Result: audit.ResultOK,
				Summary: "删除受管 SSH 钥匙 " + name,
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK,
				data: map[string]any{"deleted": true, "name": name}}, nil
		})
}

// handleDeleteManagedToken removes one write-only token file. A token still
// named by an unfinished provision job is refused.
func (s *Server) handleDeleteManagedToken(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedLifecycleGate(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if !managedKeyPattern.MatchString(name) || name == "agent" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"name 必须是字母数字开头、仅含字母数字与 . _ - 的名字，且不能使用保留名 agent").
			with("field", "name"))
		return
	}
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionCredentialTokDel, target: name}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			busyJob, err := existsInTx(ctx, tx,
				`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE credential_ref = ? AND state IN ('queued', 'running', 'unknown'))`,
				name)
			if err != nil {
				return result{}, err
			}
			if busyJob {
				return result{}, newError(http.StatusConflict, CodeResourceBusy,
					"该令牌仍被未完成的装配或分发作业引用，请先等待作业结束或取消").
					with("credential_ref", name)
			}
			if err := managedssh.DeleteToken(svc.ConnectorDir(), name); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return result{}, newError(http.StatusNotFound, CodeNotFound,
						"托管目录里没有这个令牌").with("name", name)
				}
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"删除托管令牌失败").with("name", name)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: name,
				Action: actionCredentialTokDel, Result: audit.ResultOK,
				Summary: "删除受管令牌 " + name,
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK,
				data: map[string]any{"deleted": true, "name": name}}, nil
		})
}

// gitKnownHostsView is the read model of GET /git-known-hosts. `enabled` is
// true only when the managed layer is really readable right now: a disabled
// build or a read-only recovery copy says false with an empty list.
type gitKnownHostsView struct {
	Enabled bool                           `json:"enabled"`
	Hosts   []managedssh.GitKnownHostEntry `json:"hosts"`
}

// handleListGitKnownHosts lists the pinned Git host keys, including the
// built-in official host keys (flagged `builtin`).
func (s *Server) handleListGitKnownHosts(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	view := gitKnownHostsView{Hosts: []managedssh.GitKnownHostEntry{}}
	svc := s.deps.Provision
	if svc != nil && svc.Enabled() {
		inst, err := s.deps.Store.Installation(r.Context(), s.deps.Store.Read())
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		if inst.Mode == sqlite.ModeActive {
			hosts, herr := managedssh.ListGitKnownHosts(svc.ConnectorDir())
			if herr != nil {
				writeError(w, r, newError(http.StatusInternalServerError, CodeInternal,
					"无法读取 Git 主机公钥记录"))
				return
			}
			if hosts != nil {
				view.Hosts = hosts
			}
			view.Enabled = true
		}
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
}

type gitKnownHostRemoveRequest struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Algorithm string `json:"algorithm"`
}

// handleRemoveGitKnownHost removes pinned host keys of one host and port from
// DIR/git_known_hosts. An empty algorithm removes every key line of that
// host:port; otherwise only the named algorithm. Nothing matched is a 404.
func (s *Server) handleRemoveGitKnownHost(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedLifecycleGate(w, r)
	if !ok {
		return
	}
	var req gitKnownHostRemoveRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	host, port, apiErr := gitHostTarget("", req.Host, req.Port)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	algorithm := strings.TrimSpace(req.Algorithm)

	s.runIdempotent(w, r, sc, idemRequest{
		operation: actionGitHostRemove, target: host + ":" + strconv.Itoa(port),
	}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		removed, err := managedssh.RemoveGitKnownHost(svc.ConnectorDir(), host, port, algorithm)
		if err != nil {
			return result{}, newError(http.StatusInternalServerError, CodeInternal,
				"无法移除 Git 主机公钥记录").with("host", host).with("port", port)
		}
		if removed == 0 {
			return result{}, newError(http.StatusNotFound, CodeNotFound,
				"没有找到该主机在这一端口上的公钥记录").with("host", host).with("port", port)
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: host,
			Action: actionGitHostRemove, Result: audit.ResultOK,
			Summary: fmt.Sprintf("移除 Git 主机公钥 %s:%d (%d 条)", host, port, removed),
		}, s.nowMS()); err != nil {
			return result{}, err
		}
		return result{status: http.StatusOK, data: map[string]any{
			"removed": removed, "host": host, "port": port,
		}}, nil
	})
}

// ---------------------------------------------------------------------------
// Projects (#82)
// ---------------------------------------------------------------------------

// handleDeleteProject deletes a project for real when it has no children and
// archives it otherwise. An active run or an unfinished job refuses with 409.
func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionProjectDelete, target: projectID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			project, err := s.deps.Store.Project(ctx, tx, projectID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "删除项目", project.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			mode, updated, err := s.deps.Store.RemoveOrArchiveProject(ctx, tx, projectID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if mode == "deleted" {
				if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
					RequestID: requestID(r), ActorID: sc.actorID, ObjectID: project.ID,
					Action: actionProjectDelete, Result: audit.ResultOK,
					Summary: "删除项目 " + project.Name,
				}, now); err != nil {
					return result{}, err
				}
				if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "project.deleted", project.ID,
					map[string]any{"project_id": project.ID}, now); err != nil {
					return result{}, err
				}
				return result{status: http.StatusOK,
					data: map[string]any{"mode": "deleted", "project_id": project.ID}}, nil
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: project.ID,
				Action: "project.archive", Result: audit.ResultOK,
				Summary: "归档项目 " + project.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "project.archived", project.ID,
				map[string]any{"project_id": project.ID}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "project_id": project.ID,
					"project": viewOfProject(*updated),
				},
				revision: &revision,
			}, nil
		})
}

// handleRestoreProject clears a project's archive mark.
func (s *Server) handleRestoreProject(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionProjectRestore, target: projectID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			project, err := s.deps.Store.Project(ctx, tx, projectID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复项目", project.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreProject(ctx, tx, projectID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionProjectRestore, Result: audit.ResultOK,
				Summary: "恢复项目 " + restored.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "project.restored", restored.ID,
				map[string]any{"project_id": restored.ID}, now); err != nil {
				return result{}, err
			}
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"project": viewOfProject(restored)},
				revision: &revision,
			}, nil
		})
}

// ---------------------------------------------------------------------------
// Logical repositories and remote aliases (#82)
// ---------------------------------------------------------------------------

// repositoryViewIn renders a repository with its aliases through the querier
// the caller holds.
func (s *Server) repositoryViewIn(ctx context.Context, q sqlite.Querier, repo sqlite.Repository) (repositoryView, error) {
	aliasRows, err := s.deps.Store.ListRepositoryAliases(ctx, q, repo.ProjectID)
	if err != nil {
		return repositoryView{}, err
	}
	aliases := []repositoryAliasView{}
	for _, a := range aliasRows {
		if a.RepoID == repo.ID {
			aliases = append(aliases, viewOfRepositoryAlias(a))
		}
	}
	return repositoryView{
		ID: repo.ID, ProjectID: repo.ProjectID, LogicalKey: repo.LogicalKey,
		DefaultBaseline: repo.DefaultBaseline, Revision: repo.Revision,
		CreatedAt: repo.CreatedAt, UpdatedAt: repo.UpdatedAt, ArchivedAt: repo.ArchivedAt,
		Aliases: aliases,
	}, nil
}

// repositoryByIDIn loads one repository of a project, archived ones included,
// so a lifecycle call can report the current revision or read an archived row.
func (s *Server) repositoryByIDIn(ctx context.Context, q sqlite.Querier, projectID, repoID string) (*sqlite.Repository, error) {
	repos, err := s.deps.Store.ListRepositoriesAll(ctx, q, projectID, true)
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

type updateRepositoryRequest struct {
	LogicalKey      string `json:"logical_key"`
	DefaultBaseline string `json:"default_baseline"`
}

// handleUpdateRepository edits a live repository's logical key and default
// baseline. An empty default_baseline clears it.
func (s *Server) handleUpdateRepository(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	repoID := r.PathValue("repoID")
	var req updateRepositoryRequest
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
	var baseline *string
	if trimmed := strings.TrimSpace(req.DefaultBaseline); trimmed != "" {
		baseline = &trimmed
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionRepoUpdate, target: repoID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			// The repository hangs off the project in the path: an archived
			// project closes every row under it, including this edit.
			if _, err := s.liveProject(ctx, tx, projectID); err != nil {
				return result{}, lifecycleError(err)
			}
			repo, err := s.repositoryByIDIn(ctx, tx, projectID, repoID)
			if err != nil {
				return result{}, err
			}
			if apiErr := requireIfMatch(in, "修改逻辑仓库", repo.Revision); apiErr != nil {
				return result{}, apiErr
			}
			if *in.ifMatch != repo.Revision {
				return result{}, revisionConflict(repo.Revision, *in.ifMatch)
			}
			now := s.nowMS()
			updated, err := s.deps.Store.UpdateRepository(ctx, tx, projectID, repoID, logicalKey, baseline, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			view, err := s.repositoryViewIn(ctx, tx, updated)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: updated.ID,
				Action: actionRepoUpdate, Result: audit.ResultOK,
				Summary: "逻辑仓库改为 " + updated.LogicalKey,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.updated", updated.ID,
				map[string]any{"repository_id": updated.ID, "project_id": projectID, "logical_key": updated.LogicalKey}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"repository": view},
				revision: &revision,
			}, nil
		})
}

// handleDeleteRepository deletes a repository for real when nothing references
// it and archives it otherwise (its logical key moves aside, the archived row
// keeps the original display key).
func (s *Server) handleDeleteRepository(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	repoID := r.PathValue("repoID")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionRepoDelete, target: repoID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			repo, err := s.repositoryByIDIn(ctx, tx, projectID, repoID)
			if err != nil {
				return result{}, err
			}
			if apiErr := requireIfMatch(in, "删除逻辑仓库", repo.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			mode, updated, err := s.deps.Store.RemoveOrArchiveRepository(ctx, tx, projectID, repoID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if mode == "deleted" {
				if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
					RequestID: requestID(r), ActorID: sc.actorID, ObjectID: repo.ID,
					Action: actionRepoDelete, Result: audit.ResultOK,
					Summary: "删除逻辑仓库 " + repo.LogicalKey,
				}, now); err != nil {
					return result{}, err
				}
				if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.deleted", repo.ID,
					map[string]any{"repository_id": repo.ID, "project_id": projectID}, now); err != nil {
					return result{}, err
				}
				return result{status: http.StatusOK,
					data: map[string]any{"mode": "deleted", "repository_id": repo.ID}}, nil
			}
			view, err := s.repositoryViewIn(ctx, tx, *updated)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: repo.ID,
				Action: "repository.archive", Result: audit.ResultOK,
				Summary: "归档逻辑仓库 " + repo.LogicalKey,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.archived", repo.ID,
				map[string]any{"repository_id": repo.ID, "project_id": projectID}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "repository_id": repo.ID,
					"repository": view,
				},
				revision: &revision,
			}, nil
		})
}

// handleRestoreRepository puts an archived repository back under its original
// logical key; a live repository that took that key in the meantime is a 409.
func (s *Server) handleRestoreRepository(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	repoID := r.PathValue("repoID")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionRepoRestore, target: repoID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			repo, err := s.repositoryByIDIn(ctx, tx, projectID, repoID)
			if err != nil {
				return result{}, err
			}
			// A repository is restored inside its project only: putting a live
			// repository back under an archived project would revive a child of
			// a deleted parent, so the project has to be live first.
			if _, err := s.liveProject(ctx, tx, projectID); err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复逻辑仓库", repo.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreRepository(ctx, tx, projectID, repoID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			view, err := s.repositoryViewIn(ctx, tx, restored)
			if err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionRepoRestore, Result: audit.ResultOK,
				Summary: "恢复逻辑仓库 " + restored.LogicalKey,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.restored", restored.ID,
				map[string]any{"repository_id": restored.ID, "project_id": projectID}, now); err != nil {
				return result{}, err
			}
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"repository": view},
				revision: &revision,
			}, nil
		})
}

// handleDeleteRepositoryAlias removes one confirmed remote alias of a logical
// repository. The alias row is history-free, so it is deleted for real.
func (s *Server) handleDeleteRepositoryAlias(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	repoID := r.PathValue("repoID")
	aliasID := r.PathValue("aliasID")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{
		operation: actionRepoAliasDelete, target: repoID + "/" + aliasID,
	}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		// An alias is only ever written for a live repository of a live
		// project: archiving the project or the repository closes its aliases
		// too, so neither may be edited through this call.
		if _, err := s.liveRepository(ctx, tx, projectID, repoID); err != nil {
			return result{}, lifecycleError(err)
		}
		now := s.nowMS()
		remote := aliasID
		if aliases, aerr := s.deps.Store.ListRepositoryAliases(ctx, tx, projectID); aerr == nil {
			for _, a := range aliases {
				if a.ID == aliasID && a.RepoID == repoID {
					remote = a.TrustedRemote
					break
				}
			}
		}
		if err := s.deps.Store.DeleteRepositoryAlias(ctx, tx, projectID, repoID, aliasID); err != nil {
			return result{}, lifecycleError(err)
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: repoID,
			Action: actionRepoAliasDelete, Result: audit.ResultOK,
			Summary: "移除远端别名 " + remote,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "repository.alias_deleted", repoID,
			map[string]any{"repository_id": repoID, "alias_id": aliasID}, now); err != nil {
			return result{}, err
		}
		return result{status: http.StatusOK,
			data: map[string]any{"deleted": true, "alias_id": aliasID}}, nil
	})
}

// ---------------------------------------------------------------------------
// Bindings (#82)
// ---------------------------------------------------------------------------

type updateBindingRequest struct {
	Path string `json:"path"`
}

// handleUpdateBindingPath edits the checked out path of a binding in place.
// The new path is checked against the node's allowed root; the store returns
// the binding to `pending` with its observation fields cleared so a person
// confirms the new path again.
func (s *Server) handleUpdateBindingPath(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	bindingID := r.PathValue("id")
	var req updateBindingRequest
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

	s.runIdempotent(w, r, sc, idemRequest{operation: actionBindingUpdate, target: bindingID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			binding, err := s.liveBinding(ctx, tx, bindingID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			node, err := s.liveNode(ctx, tx, binding.NodeID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if !preflight.Within(node.AllowedRoot, canonical, node.OS) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
					"绑定路径不在节点允许的根目录内").
					with("path", canonical).with("allowed_root", node.AllowedRoot)
			}
			if apiErr := requireIfMatch(in, "修改绑定路径", binding.Revision); apiErr != nil {
				return result{}, apiErr
			}
			if *in.ifMatch != binding.Revision {
				return result{}, revisionConflict(binding.Revision, *in.ifMatch)
			}
			now := s.nowMS()
			updated, err := s.deps.Store.UpdateBindingPath(ctx, tx, bindingID, canonical,
				preflight.Key(canonical, node.OS), *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: updated.ID,
				Action: actionBindingUpdate, Result: audit.ResultOK,
				Summary: "绑定路径改为 " + canonical,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.updated", updated.ID,
				map[string]any{"binding_id": updated.ID, "node_id": updated.NodeID, "path_key": updated.PathKey}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"binding": viewOfBinding(updated)},
				revision: &revision,
			}, nil
		})
}

// handleDeleteBinding deletes a binding for real when nothing references it and
// archives it otherwise (the path key moves aside so the directory is free for
// a new binding).
func (s *Server) handleDeleteBinding(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	bindingID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionBindingDelete, target: bindingID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			binding, err := s.deps.Store.Binding(ctx, tx, bindingID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "删除绑定", binding.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			mode, updated, err := s.deps.Store.RemoveOrArchiveBinding(ctx, tx, bindingID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if mode == "deleted" {
				if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
					RequestID: requestID(r), ActorID: sc.actorID, ObjectID: binding.ID,
					Action: actionBindingDelete, Result: audit.ResultOK,
					Summary: "删除绑定 " + binding.CanonicalPath,
				}, now); err != nil {
					return result{}, err
				}
				if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.deleted", binding.ID,
					map[string]any{"binding_id": binding.ID, "node_id": binding.NodeID}, now); err != nil {
					return result{}, err
				}
				return result{status: http.StatusOK,
					data: map[string]any{"mode": "deleted", "binding_id": binding.ID}}, nil
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: binding.ID,
				Action: "binding.archive", Result: audit.ResultOK,
				Summary: "归档绑定 " + binding.CanonicalPath,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.archived", binding.ID,
				map[string]any{"binding_id": binding.ID, "node_id": binding.NodeID}, now); err != nil {
				return result{}, err
			}
			revision := updated.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "binding_id": binding.ID,
					"binding": viewOfBinding(*updated),
				},
				revision: &revision,
			}, nil
		})
}

// handleRestoreBinding puts an archived binding back under its original path
// key; another live binding on the same node that took the path is a 409.
func (s *Server) handleRestoreBinding(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	bindingID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionBindingRestore, target: bindingID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			binding, err := s.deps.Store.Binding(ctx, tx, bindingID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			// The binding itself is archived — that is what is being restored —
			// so its parents are the ones checked here: a checkout is only
			// restored onto a live node, in a live repository of a live project.
			if _, err := s.liveNode(ctx, tx, binding.NodeID); err != nil {
				return result{}, lifecycleError(err)
			}
			if _, err := s.liveRepository(ctx, tx, binding.ProjectID, binding.RepoID); err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复绑定", binding.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreBinding(ctx, tx, bindingID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionBindingRestore, Result: audit.ResultOK,
				Summary: "恢复绑定 " + restored.CanonicalPath,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "binding.restored", restored.ID,
				map[string]any{"binding_id": restored.ID, "node_id": restored.NodeID}, now); err != nil {
				return result{}, err
			}
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"binding": viewOfBinding(restored)},
				revision: &revision,
			}, nil
		})
}

// ---------------------------------------------------------------------------
// Bots (#82)
// ---------------------------------------------------------------------------

// handleArchiveBot soft archives a bot: it is disabled, its name moves aside
// so a new bot of the same name can be created. A bot with an active run
// refuses with 409 RESOURCE_BUSY.
func (s *Server) handleArchiveBot(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	botID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionBotArchive, target: botID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			bot, err := s.deps.Store.Bot(ctx, tx, botID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "归档 Bot", bot.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			archived, err := s.deps.Store.ArchiveBot(ctx, tx, botID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: archived.ID,
				Action: actionBotArchive, Result: audit.ResultOK,
				Summary: "归档 Bot " + bot.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "bot.archived", archived.ID,
				map[string]any{"bot_id": archived.ID, "project_id": archived.ProjectID}, now); err != nil {
				return result{}, err
			}
			revision := archived.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "bot_id": archived.ID,
					"bot": botViewOf(archived, nil),
				},
				revision: &revision,
			}, nil
		})
}

// handleRestoreBot brings an archived bot back under its original name. It
// stays disabled: enabling it is a separate decision.
func (s *Server) handleRestoreBot(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	botID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionBotRestore, target: botID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			bot, err := s.deps.Store.Bot(ctx, tx, botID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			// A bot lives in a project: restoring it under an archived project
			// would put a live bot back into a deleted one.
			if _, err := s.liveProject(ctx, tx, bot.ProjectID); err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复 Bot", bot.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreBot(ctx, tx, botID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionBotRestore, Result: audit.ResultOK,
				Summary: "恢复 Bot " + restored.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "bot.restored", restored.ID,
				map[string]any{"bot_id": restored.ID, "project_id": restored.ProjectID}, now); err != nil {
				return result{}, err
			}
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"bot": botViewOf(restored, nil)},
				revision: &revision,
			}, nil
		})
}

// ---------------------------------------------------------------------------
// Materials (#82)
// ---------------------------------------------------------------------------

type updateMaterialRequest struct {
	Name      string `json:"name"`
	SourceRef string `json:"source_ref"`
}

// handleUpdateMaterial edits a live material's name and source reference.
func (s *Server) handleUpdateMaterial(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	materialID := r.PathValue("id")
	var req updateMaterialRequest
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
	sourceRef := strings.TrimSpace(req.SourceRef)

	s.runIdempotent(w, r, sc, idemRequest{operation: actionMaterialUpdate, target: materialID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			// An archived material is deleted for editing, and so is a material
			// of an archived project: renaming the row under a deleted parent
			// would rewrite exactly what the archive hid (#90 review).
			if _, err := s.liveMaterial(ctx, tx, materialID); err != nil {
				return result{}, lifecycleError(err)
			}
			now := s.nowMS()
			updated, err := s.deps.Store.UpdateMaterialMeta(ctx, tx, materialID, name, sourceRef, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: updated.ID,
				Action: actionMaterialUpdate, Result: audit.ResultOK,
				Summary: "材料改名为 " + name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.updated", updated.ID,
				map[string]any{"material_id": updated.ID, "project_id": updated.ProjectID}, now); err != nil {
				return result{}, err
			}
			return result{
				status: http.StatusOK,
				data:   map[string]any{"material": s.materialViewFrom(ctx, tx, updated)},
			}, nil
		})
}

// handleArchiveMaterial soft archives a material: its name moves aside so a new
// material of the same name can be created.
func (s *Server) handleArchiveMaterial(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	materialID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionMaterialArchive, target: materialID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			archived, err := s.deps.Store.ArchiveMaterial(ctx, tx, materialID, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: archived.ID,
				Action: actionMaterialArchive, Result: audit.ResultOK,
				Summary: "归档材料 " + archived.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.archived", archived.ID,
				map[string]any{"material_id": archived.ID, "project_id": archived.ProjectID}, now); err != nil {
				return result{}, err
			}
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"mode": "archived", "material_id": archived.ID,
					"material": s.materialViewFrom(ctx, tx, archived),
				},
			}, nil
		})
}

// handleRestoreMaterial brings an archived material back under its original
// name; a live material of the project that took the name is a 409.
func (s *Server) handleRestoreMaterial(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	materialID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionMaterialRestore, target: materialID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			material, err := s.deps.Store.Material(ctx, tx, materialID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			// A material lives in a project: restoring it under an archived
			// project would put a live material back into a deleted one.
			if _, err := s.liveProject(ctx, tx, material.ProjectID); err != nil {
				return result{}, lifecycleError(err)
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreMaterial(ctx, tx, materialID, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionMaterialRestore, Result: audit.ResultOK,
				Summary: "恢复材料 " + restored.Name,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "material.restored", restored.ID,
				map[string]any{"material_id": restored.ID, "project_id": restored.ProjectID}, now); err != nil {
				return result{}, err
			}
			return result{
				status: http.StatusOK,
				data:   map[string]any{"material": s.materialViewFrom(ctx, tx, restored)},
			}, nil
		})
}

// ---------------------------------------------------------------------------
// Tasks and assignments (#82)
// ---------------------------------------------------------------------------

// handleArchiveTask soft archives a task: its state moves to 'archived' and
// the state it had is kept so a restore puts it back. An active run refuses.
func (s *Server) handleArchiveTask(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionTaskArchive, target: taskID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			task, err := s.deps.Store.Task(ctx, tx, taskID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "归档任务", task.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			archived, err := s.deps.Store.ArchiveTask(ctx, tx, taskID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			view, apiErr := s.taskViewOf(ctx, tx, archived)
			if apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: archived.ID,
				Action: actionTaskArchive, Result: audit.ResultOK,
				Summary: "归档任务 " + task.Title,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.archived", archived.ID,
				map[string]any{"task_id": archived.ID, "project_id": archived.ProjectID}, now); err != nil {
				return result{}, err
			}
			revision := archived.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"task": view},
				revision: &revision,
			}, nil
		})
}

// handleRestoreTask brings an archived task back to the state it had before it
// was archived.
func (s *Server) handleRestoreTask(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionTaskRestore, target: taskID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			task, err := s.deps.Store.Task(ctx, tx, taskID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			// A task lives in a project: restoring it under an archived project
			// would put a live task back into a deleted one.
			if _, err := s.liveProject(ctx, tx, task.ProjectID); err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "恢复任务", task.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			restored, err := s.deps.Store.RestoreTask(ctx, tx, taskID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			view, apiErr := s.taskViewOf(ctx, tx, restored)
			if apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: restored.ID,
				Action: actionTaskRestore, Result: audit.ResultOK,
				Summary: "恢复任务 " + restored.Title,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.restored", restored.ID,
				map[string]any{"task_id": restored.ID, "project_id": restored.ProjectID}, now); err != nil {
				return result{}, err
			}
			revision := restored.Revision
			return result{
				status:   http.StatusOK,
				data:     map[string]any{"task": view},
				revision: &revision,
			}, nil
		})
}

// handleRetireAssignment retires one assignment of a task. An active run or a
// live downstream prerequisite that still names it refuses with 409.
func (s *Server) handleRetireAssignment(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.lifecycleGuard(w, r)
	if !ok {
		return
	}
	assignmentID := r.PathValue("id")
	body, apiErr := s.optionalBody(w, r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: actionAssignmentRetire, target: assignmentID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if _, err := s.liveTask(ctx, tx, assignment.TaskID); err != nil {
				return result{}, lifecycleError(err)
			}
			if apiErr := requireIfMatch(in, "移除分工", assignment.Revision); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			retired, err := s.deps.Store.RetireAssignment(ctx, tx, assignmentID, *in.ifMatch, now)
			if err != nil {
				return result{}, lifecycleError(err)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: retired.ID,
				Action: actionAssignmentRetire, Result: audit.ResultOK,
				Summary: "移除分工 " + retired.Goal,
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "assignment.retired", retired.ID,
				map[string]any{"assignment_id": retired.ID, "task_id": retired.TaskID}, now); err != nil {
				return result{}, err
			}
			revision := retired.Revision
			return result{
				status: http.StatusOK,
				data: map[string]any{
					"retired": true, "assignment_id": retired.ID,
				},
				revision: &revision,
			}, nil
		})
}
