package httpapi

// Managed nodes (#60): the API of the centrally provisioned node.
//
// Three rules shape every handler in this file:
//
//   - nothing is adopted silently. A scan only reports the host key a host
//     presents; the key that is pinned is the one a person compared out of band
//     and submitted back, and a node that is already pinned never follows a
//     different machine;
//   - a job is a record before it is a side effect. The request and its whole
//     step plan are written in one transaction, and only once that commits does
//     the worker start — so a process that dies in between leaves a `queued`
//     record the next start turns into `unknown`, never a remote write nobody
//     recorded;
//   - `unknown` is resolved by a person, not by the service. A job whose
//     outcome was lost keeps its node blocked: it is never retried, and the one
//     call that releases the node is an explicit cancel after the operator has
//     checked the node.
//
// No handler here reads a credential, a private key or a password: a request
// carries a reference (a key file name under the managed directory, or
// `agent`), and that reference is all that is ever stored or audited.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Error codes of the managed node endpoints. They sit here rather than in
// errors.go because they belong to this feature only.
const (
	// CodeProvisionUnavailable: this build has no managed connection layer, so
	// nothing is scanned, registered, installed or distributed.
	CodeProvisionUnavailable = "PROVISION_UNAVAILABLE"
	// CodeProvisionConflict: the node is busy (an unfinished job or an active
	// run), its pinned connection differs from what was submitted, or it has no
	// registered entry point yet.
	CodeProvisionConflict = "PROVISION_CONFLICT"
	// CodeHostKeyMismatch: the submitted host key is not the one this node was
	// pinned to. A pinned trust anchor never changes on its own.
	CodeHostKeyMismatch = "HOST_KEY_MISMATCH"
	// CodeProvisionJobUnknown: the job's outcome is unknown. It is neither
	// retried nor resolved automatically — a person verifies the node and then
	// cancels it explicitly.
	CodeProvisionJobUnknown = "PROVISION_JOB_UNKNOWN"
	// CodeProvisionScanFailed: the host key scan did not answer.
	CodeProvisionScanFailed = "PROVISION_SCAN_FAILED"
)

// Idempotent operations of this feature.
const (
	opProvisionScan = "provision.scan"
	opProvisionNode = "provision.node"
	opProvisionDist = "provision.distribution"
	opJobCancel     = "provision.job_cancel"
	opJobRetry      = "provision.job_retry"
)

// managedJobsInView bounds how many jobs GET /managed-nodes lists: the newest
// ones, which is what a person is looking at.
const managedJobsInView = 30

// The shapes a managed connection field may take. They mirror what
// internal/managedssh accepts — which is authoritative and checks again on
// register and on every call — so the browser entry says what is wrong instead
// of handing ssh something it would read as an option.
var (
	managedHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	managedUserPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	managedKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// managedProfileView is the registered connection of one node. It carries the
// credential reference — the name of a credential kept outside this service,
// never its value — and the host key a person verified.
type managedProfileView struct {
	NodeID        string `json:"node_id"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	User          string `json:"user"`
	CredentialRef string `json:"credential_ref"`
	HostKey       string `json:"host_key"`
}

// provisionStepView is one step of a job with what happened to it.
type provisionStepView struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// provisionJobView is one assembly or distribution job.
//
// `kind` and `type` carry the same value: the migration calls it kind and the
// page still reads the older name. A state the service cannot confirm is
// reported as it is — never as a success.
type provisionJobView struct {
	ID         string              `json:"id"`
	Kind       string              `json:"kind"`
	Type       string              `json:"type"`
	NodeID     string              `json:"node_id"`
	ProjectID  string              `json:"project_id,omitempty"`
	RepoID     string              `json:"repo_id,omitempty"`
	State      string              `json:"state"`
	Error      string              `json:"error"`
	Head       *string             `json:"head"`
	Dirty      *bool               `json:"dirty"`
	BindingID  *string             `json:"binding_id"`
	Path       string              `json:"path,omitempty"`
	Remote     string              `json:"remote,omitempty"`
	Ref        string              `json:"ref,omitempty"`
	OID        string              `json:"oid,omitempty"`
	Packages   []string            `json:"packages,omitempty"`
	RetryOf    *string             `json:"retry_of,omitempty"`
	CreatedBy  *string             `json:"created_by,omitempty"`
	CreatedAt  int64               `json:"created_at"`
	StartedAt  *int64              `json:"started_at,omitempty"`
	FinishedAt *int64              `json:"finished_at,omitempty"`
	Steps      []provisionStepView `json:"steps"`
}

// managedNodesView is the read model of GET /managed-nodes. `enabled` is true
// only when this service can really drive a managed node right now.
type managedNodesView struct {
	Enabled  bool                 `json:"enabled"`
	Profiles []managedProfileView `json:"profiles"`
	Jobs     []provisionJobView   `json:"jobs"`
	Packages []provision.Package  `json:"packages"`
}

func viewOfProvisionProfile(p sqlite.ProvisionProfile) managedProfileView {
	return managedProfileView{
		NodeID: p.NodeID, Host: p.Host, Port: p.Port, User: p.User,
		CredentialRef: p.CredentialRef, HostKey: p.HostKey,
	}
}

func viewOfProvisionJob(j sqlite.ProvisionJob, steps []sqlite.ProvisionStep) provisionJobView {
	views := make([]provisionStepView, 0, len(steps))
	for _, st := range steps {
		views = append(views, provisionStepView{Name: st.Name, State: st.State, Detail: st.Detail})
	}
	return provisionJobView{
		ID: j.ID, Kind: j.Kind, Type: j.Kind, NodeID: j.NodeID,
		ProjectID: derefString(j.ProjectID), RepoID: derefString(j.RepoID),
		State: j.State, Error: j.Error, Head: j.Head, Dirty: j.Dirty, BindingID: j.BindingID,
		Path: j.Path, Remote: j.Remote, Ref: j.Ref, OID: j.OID,
		Packages: provision.PackagesOfJob(j.PackagesJSON),
		RetryOf:  j.RetryOf, CreatedBy: j.CreatedBy, CreatedAt: j.CreatedAt,
		StartedAt: j.StartedAt, FinishedAt: j.FinishedAt, Steps: views,
	}
}

// requireProvision returns the provisioning service of this instance, or the
// answer a build without a managed connection layer must give. Nothing here
// pretends to work: a service with nothing to connect to answers 503.
func (s *Server) requireProvision() (*provision.Service, *apiError) {
	svc := s.deps.Provision
	if svc == nil || !svc.Enabled() {
		return nil, newError(http.StatusServiceUnavailable, CodeProvisionUnavailable,
			"本服务没有接入受管节点连接层：未配置托管目录，无法扫描主机、装配软件或分发仓库")
	}
	return svc, nil
}

// writableNow refuses a write before anything is dialled. The authoritative
// check runs again inside the write transaction; this one exists so a recovery
// copy never even talks to a node.
func (s *Server) writableNow(ctx context.Context) *apiError {
	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		return storeError(err)
	}
	if inst.Mode != sqlite.ModeActive {
		return newError(http.StatusForbidden, CodeRecoveryReadOnly,
			"服务处于恢复只读模式，需由用户确认激活后才能写入").with("mode", string(inst.Mode))
	}
	return nil
}

// handleManagedNodes reads the managed view of this service.
//
// It is a read in the strict sense: it registers nothing with the connector and
// writes no record. When this build has no managed connection layer, or when
// the installation is a read-only recovery copy, the answer is `enabled:false`
// with empty lists — the page then stays on the manual flow instead of offering
// actions that would be refused.
func (s *Server) handleManagedNodes(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	view := managedNodesView{
		Profiles: []managedProfileView{},
		Jobs:     []provisionJobView{},
		Packages: []provision.Package{},
	}
	svc := s.deps.Provision
	if svc != nil && svc.Enabled() {
		inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		if inst.Mode == sqlite.ModeActive {
			view.Enabled = true
			profiles, err := s.deps.Store.ListProvisionProfiles(ctx, s.deps.Store.Read())
			if err != nil {
				writeError(w, r, storeError(err))
				return
			}
			for _, p := range profiles {
				view.Profiles = append(view.Profiles, viewOfProvisionProfile(p))
			}
			jobs, err := s.deps.Store.ListProvisionJobs(ctx, s.deps.Store.Read(), managedJobsInView)
			if err != nil {
				writeError(w, r, storeError(err))
				return
			}
			for _, j := range jobs {
				steps, err := s.deps.Store.ProvisionJobSteps(ctx, s.deps.Store.Read(), j.ID)
				if err != nil {
					writeError(w, r, storeError(err))
					return
				}
				view.Jobs = append(view.Jobs, viewOfProvisionJob(j, steps))
			}
			view.Packages = svc.Packages()
		}
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
}

// pinnedScanProfile completes a scan profile with the registration a host and
// port already belong to.
//
// A scan of a host a person already pinned is about that node: handing the
// connector the node and its connection reference is what makes it compare the
// key the host presents with the pinned one instead of reporting it as a fresh
// candidate. A host nobody registered has nothing to compare against, which is
// what a first registration is.
//
// A registration whose node is archived is not a pin: the archive released the
// machine, so the host is a candidate again rather than a node whose key
// "changed" — a mismatch reported against a node nobody has any more would
// refuse exactly the re-registration the archive freed.
func (s *Server) pinnedScanProfile(ctx context.Context, p provision.Profile) (provision.Profile, *sqlite.ProvisionProfile) {
	profiles, err := s.deps.Store.ListProvisionProfiles(ctx, s.deps.Store.Read())
	if err != nil {
		return p, nil
	}
	for i := range profiles {
		stored := profiles[i]
		if stored.ArchivedAt != nil || stored.Host != p.Host || stored.Port != p.Port {
			continue
		}
		p.NodeID, p.ConnectionRef = stored.NodeID, stored.ConnectionRef
		return p, &stored
	}
	return p, nil
}

type managedScanRequest struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	User          string `json:"user"`
	CredentialRef string `json:"credential_ref"`
}

// handleManagedNodeScan reports the host key one host presents, with its
// fingerprint, so a person can compare it out of band.
//
// It pins and registers nothing: the key it read is a candidate, and the only
// thing recorded is that a scan happened, with the fingerprint as evidence. It
// is still a state changing request — it dials a host and writes an audit line
// — so it needs a session, the same Origin, the CSRF token and an
// Idempotency-Key, and a recovery copy is refused before it dials.
func (s *Server) handleManagedNodeScan(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireProvision()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req managedScanRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	profile, apiErr := managedProfileFromRequest(req.Host, req.Port, req.User, req.CredentialRef, "")
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if apiErr := s.writableNow(r.Context()); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// A scan dials a host, so the request envelope is checked here rather than
	// inside runIdempotent: a call without an Idempotency-Key must be refused
	// before it has probed anything.
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if apiErr := checkManagedCredential(svc.ConnectorDir(), profile.CredentialRef); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var hostKey, fingerprint string
	// The scan runs outside the transaction: a host that does not answer for
	// five seconds must not hold the store's write lock. A replay of a stored
	// answer dials nothing at all.
	if !s.hasStoredResult(r.Context(), sc.actorID, opProvisionScan, idempotencyKey(r)) {
		scanProfile, pinned := s.pinnedScanProfile(r.Context(), profile)
		observed, print, err := svc.Scan(r.Context(), scanProfile)
		if err != nil {
			writeError(w, r, newError(http.StatusBadGateway, CodeProvisionScanFailed,
				"没有读到该主机的主机公钥").with("host", profile.Host).with("reason", err.Error()))
			return
		}
		if pinned != nil && pinned.HostKey != observed {
			// The node was pinned to another key by a person. A host that now
			// presents a different one is not a new answer to accept: it is the
			// case the pin exists for, and the key it offered is not handed out.
			writeError(w, r, newError(http.StatusConflict, CodeHostKeyMismatch,
				"该主机出示的主机公钥与这个节点已经固定的不一致，请先联系节点管理员核对").
				with("node_id", pinned.NodeID).with("host", pinned.Host))
			return
		}
		hostKey, fingerprint = observed, print
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: opProvisionScan}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID,
				Action: provision.AuditScan, Result: audit.ResultOK,
				Summary: "扫描 " + profile.Host + ":" + strconv.Itoa(profile.Port) + " 的主机公钥，指纹 " +
					fingerprint + "（仅报告，未登记、未信任任何主机公钥）",
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK, data: map[string]any{
				"host_key": hostKey, "fingerprint": fingerprint,
			}}, nil
		})
}

type nodeProvisionRequest struct {
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	User          string   `json:"user"`
	CredentialRef string   `json:"credential_ref"`
	HostKey       string   `json:"host_key"`
	Packages      []string `json:"packages"`
}

// handleNodeProvision registers the managed connection of one node — the host
// key is the one the caller verified — and starts an assembly job.
//
// The registration is what makes the node reachable: this is the one call that
// pins a trust anchor, so it needs the node to have a registered entry point
// and a host key the caller already compared. The pinned connection then never
// changes: a second call naming another host, port, account or key is a
// conflict for a person to resolve, not a silent rebind.
func (s *Server) handleNodeProvision(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireProvision()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	nodeID := r.PathValue("id")
	var req nodeProvisionRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	profile, apiErr := managedProfileFromRequest(req.Host, req.Port, req.User, req.CredentialRef, req.HostKey)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if profile.HostKey == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"host_key 不能为空：主机公钥必须先在独立渠道核对").with("field", "host_key"))
		return
	}
	packages, apiErr := provisionPackages(req.Packages)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if apiErr := checkManagedCredential(svc.ConnectorDir(), profile.CredentialRef); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var created string
	s.runIdempotent(w, r, sc, idemRequest{operation: opProvisionNode, target: nodeID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			node, err := s.liveNode(ctx, tx, nodeID)
			if err != nil {
				return result{}, err
			}
			now := s.nowMS()
			if _, apiErr := s.pinManagedProfile(ctx, tx, node, profile, now); apiErr != nil {
				return result{}, apiErr
			}
			if apiErr := s.refuseActiveRuns(ctx, tx, node.ID); apiErr != nil {
				return result{}, apiErr
			}
			packagesJSON := provision.PackagesJSON(packages)
			job := sqlite.ProvisionJob{
				ID: uuid.NewString(), Kind: sqlite.ProvKindNodeProvision, NodeID: node.ID,
				State: sqlite.ProvQueued, CredentialRef: profile.CredentialRef,
				PackagesJSON: packagesJSON,
				RequestDigest: provisionRequestDigest(sqlite.ProvKindNodeProvision, node.ID, "", "",
					"", "", "", profile.CredentialRef, packagesJSON),
				CreatedBy: &sc.actorID, CreatedAt: now, UpdatedAt: now,
			}
			steps := provision.StepsOfJob(job.ID, provision.NodeSteps(packages), now)
			if err := s.deps.Store.InsertProvisionJob(ctx, tx, job); err != nil {
				return result{}, nodeBusy(err, node.ID)
			}
			if err := s.deps.Store.InsertProvisionSteps(ctx, tx, steps); err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: job.ID,
				Action: provision.AuditNodeRequest, Result: audit.ResultOK,
				Summary: "登记受管连接 " + profile.Host + ":" + strconv.Itoa(profile.Port) + " 并对节点 " +
					node.DisplayName + " 发起装配（包：" + strings.Join(packages, ",") + "）",
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, provision.EventNodeQueued, job.ID,
				map[string]any{"job_id": job.ID, "node_id": node.ID, "state": sqlite.ProvQueued}, now); err != nil {
				return result{}, err
			}
			created = job.ID
			return result{
				status:   http.StatusAccepted,
				data:     map[string]any{"job": viewOfProvisionJob(job, steps)},
				location: "/api/v1/provision-jobs/" + job.ID,
			}, nil
		})
	s.afterCommit(r.Context(), sc.actorID, opProvisionNode, idempotencyKey(r), created != "", func(context.Context) {
		s.startProvisionJob(created)
	})
}

type distributionRequest struct {
	NodeID        string `json:"node_id"`
	RepoID        string `json:"repo_id"`
	Path          string `json:"path"`
	Remote        string `json:"remote"`
	Ref           string `json:"ref"`
	CredentialRef string `json:"credential_ref"`
}

// handleProjectDistribution brings one logical repository of a project to a
// path on one node at a fixed commit.
//
// Submitting it is the person confirming that this remote is this repository's
// source: the alias is recorded in the same transaction as the job, so no
// separate confirmation call is needed. What the submission never does is
// re-point a source that already belongs to something else — a remote recorded
// for another logical repository in the project is a conflict.
func (s *Server) handleProjectDistribution(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireProvision()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// The request envelope is checked before the body and its source are
	// validated: a state changing call without an Idempotency-Key is refused as
	// such, never as a bad field.
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	projectID := r.PathValue("id")
	var req distributionRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if strings.TrimSpace(req.NodeID) == "" || strings.TrimSpace(req.RepoID) == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"分发必须指明 node_id 与 repo_id"))
		return
	}
	canonical, err := preflight.Canonical(req.Path)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
			"分发路径必须是绝对路径，且不含 . 或 .. 段").
			with("field", "path").with("reason", err.Error()))
		return
	}
	credentialRef := strings.TrimSpace(req.CredentialRef)
	remote, err := svc.CheckDistributionSource(req.Remote, credentialRef)
	if err != nil {
		field := "remote"
		var sourceErr *provision.SourceValidationError
		if errors.As(err, &sourceErr) && sourceErr.Field != "" {
			field = sourceErr.Field
		}
		message := "remote 不是受支持的仓库来源"
		if field == "credential_ref" {
			message = "credential_ref 不可用：" + err.Error()
		}
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			message).with("field", field).with("reason", err.Error()))
		return
	}
	ref, isOID, err := provision.ValidateRef(req.Ref)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"ref 必须是完整提交或分支 / 标签名").with("field", "ref"))
		return
	}
	// A full object id is pinned at submission: what reaches the node is
	// exactly the commit that was named, never whatever a branch points at by
	// the time the fetch runs.
	oid := ""
	if isOID {
		oid = ref
	}

	var created string
	s.runIdempotent(w, r, sc, idemRequest{operation: opProvisionDist, target: projectID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			project, err := s.liveProject(ctx, tx, projectID)
			if err != nil {
				return result{}, err
			}
			node, err := s.liveNode(ctx, tx, req.NodeID)
			if err != nil {
				return result{}, err
			}
			repo, err := s.liveRepository(ctx, tx, projectID, req.RepoID)
			if err != nil {
				return result{}, err
			}
			if apiErr := s.checkDistributionScope(ctx, tx, project, node, canonical); apiErr != nil {
				return result{}, apiErr
			}
			now := s.nowMS()
			if apiErr := s.trustDistributionSource(ctx, tx, requestID(r), projectID, repo.ID, remote, sc.actorID, now); apiErr != nil {
				return result{}, apiErr
			}
			if apiErr := s.refuseActiveRuns(ctx, tx, node.ID); apiErr != nil {
				return result{}, apiErr
			}
			job := sqlite.ProvisionJob{
				ID: uuid.NewString(), Kind: sqlite.ProvKindRepoDistribution, NodeID: node.ID,
				ProjectID: &projectID, RepoID: &repo.ID, State: sqlite.ProvQueued,
				Path: canonical, Remote: remote, Ref: ref, OID: oid,
				CredentialRef: credentialRef, PackagesJSON: "[]",
				RequestDigest: provisionRequestDigest(sqlite.ProvKindRepoDistribution, node.ID,
					projectID, repo.ID, canonical, remote, ref, credentialRef, "[]"),
				CreatedBy: &sc.actorID, CreatedAt: now, UpdatedAt: now,
			}
			steps := provision.StepsOfJob(job.ID, provision.DistributionSteps(), now)
			if err := s.deps.Store.InsertProvisionJob(ctx, tx, job); err != nil {
				return result{}, nodeBusy(err, node.ID)
			}
			if err := s.deps.Store.InsertProvisionSteps(ctx, tx, steps); err != nil {
				return result{}, err
			}
			sourceNote := remote
			if provision.IsPlaintextHTTP(remote) {
				sourceNote += "，" + provision.PlaintextHTTPNote
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: job.ID,
				Action: provision.AuditDistRequest, Result: audit.ResultOK,
				Summary: "分发仓库 " + repo.LogicalKey + " 到节点 " + node.DisplayName + " 的 " +
					canonical + "（ref " + ref + "，来源 " + sourceNote + "，来源已记录为受信别名）",
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, provision.EventDistQueued, job.ID,
				map[string]any{"job_id": job.ID, "node_id": node.ID, "state": sqlite.ProvQueued}, now); err != nil {
				return result{}, err
			}
			created = job.ID
			return result{
				status:   http.StatusAccepted,
				data:     map[string]any{"job": viewOfProvisionJob(job, steps)},
				location: "/api/v1/provision-jobs/" + job.ID,
			}, nil
		})
	s.afterCommit(r.Context(), sc.actorID, opProvisionDist, idempotencyKey(r), created != "", func(context.Context) {
		s.startProvisionJob(created)
	})
}

// handleGetProvisionJob reads one job with its steps: the record a person uses
// to see what was sent where, and what the node reported.
func (s *Server) handleGetProvisionJob(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if _, apiErr := s.requireProvision(); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	ctx := r.Context()
	job, err := s.deps.Store.ProvisionJob(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	steps, err := s.deps.Store.ProvisionJobSteps(ctx, s.deps.Store.Read(), job.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"job": viewOfProvisionJob(*job, steps)},
	}, false)
}

// handleCancelProvisionJob stops a job that has not finished, and releases the
// node a job whose outcome was lost is still holding.
//
// What a cancel may write depends on how far the job got:
//
//   - `queued` never started, so there is nothing on the node to be unsure
//     about: it becomes `cancelled` right here;
//   - `running` may have a write in flight. This handler does not decide what
//     that means — it records the request, leaves the job `running` and asks the
//     worker to stop at the next step boundary. The worker is the only one that
//     knows whether the step it was in landed, so it is the one that ends the
//     job as `cancelled` or as `unknown`. Writing `cancelled` here would release
//     the node while a remote write was still on its way;
//   - `unknown` is the state a lost job keeps its node blocked in. Only a person
//     who has looked at the node can release it, and this call is that decision:
//     it is the one transition out of `unknown`.
//
// A cancel receipt is never a proof about the node: nothing here can show the
// remote did not write, and the answer stays what the record says.
func (s *Server) handleCancelProvisionJob(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireProvision()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	jobID := r.PathValue("id")
	var req struct{}
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	asked := false
	s.runIdempotent(w, r, sc, idemRequest{operation: opJobCancel, target: jobID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			job, err := s.deps.Store.ProvisionJob(ctx, tx, jobID)
			if err != nil {
				return result{}, err
			}
			now := s.nowMS()
			from := job.State
			note := ""
			switch job.State {
			case sqlite.ProvQueued:
				note = "已取消：作业还没有开始执行，节点上没有写入"
				if apiErr := s.cancelJobRow(ctx, tx, job, note, now); apiErr != nil {
					return result{}, apiErr
				}
			case sqlite.ProvRunning:
				// Only the request is recorded here: the state stays `running`
				// until the worker that is running the step reports how it ended.
				note = "已记录取消请求：作业在当前步骤边界停下后由自己判定结果（cancelled 或 unknown）"
			case sqlite.ProvUnknown:
				// The only way out of `unknown`, and only a person takes it.
				note = "结果未知的作业经人工核对后取消，节点锁由用户显式解除"
				if apiErr := s.cancelJobRow(ctx, tx, job, note, now); apiErr != nil {
					return result{}, apiErr
				}
			default:
				return result{}, newError(http.StatusConflict, CodeProvisionConflict,
					"作业已经结束，取消不改写已完成的记录").
					with("job_id", job.ID).with("state", job.State)
			}
			asked = true
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: job.ID,
				Action: provision.AuditJobCancel, Result: audit.ResultOK,
				Summary: "请求取消作业（当时状态 " + from + "）：" + note,
			}, now); err != nil {
				return result{}, err
			}
			steps, err := s.deps.Store.ProvisionJobSteps(ctx, tx, job.ID)
			if err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK,
				data: map[string]any{"job": viewOfProvisionJob(*job, steps)}}, nil
		})
	// Outside the transaction, and only once it committed: the record is what
	// proves the request, so the worker is told to stop after it exists.
	s.afterCommit(r.Context(), sc.actorID, opJobCancel, idempotencyKey(r), asked, func(context.Context) {
		svc.Cancel(jobID)
	})
}

// cancelJobRow writes one job as `cancelled` and announces it. The transition is
// conditional on the state the caller read, so a job that moved meanwhile (a
// worker that finished first) is left exactly as it is.
func (s *Server) cancelJobRow(ctx context.Context, tx *sql.Tx, job *sqlite.ProvisionJob,
	note string, now int64) *apiError {
	moved, err := s.deps.Store.FinishProvisionJob(ctx, tx, job.ID, job.State,
		sqlite.ProvCancelled, note, now)
	if err != nil {
		return storeError(err)
	}
	if !moved {
		return newError(http.StatusConflict, CodeProvisionConflict,
			"作业状态已经变化，请重新读取后再决定").with("job_id", job.ID)
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, provision.EventJobCancelled, job.ID,
		map[string]any{"job_id": job.ID, "node_id": job.NodeID, "from": job.State,
			"state": sqlite.ProvCancelled}, now); err != nil {
		return storeError(err)
	}
	job.State, job.Error, job.FinishedAt, job.UpdatedAt = sqlite.ProvCancelled, note, &now, now
	return nil
}

// handleRetryProvisionJob starts a new job from a finished one. The old record
// is never rewritten: a retry is a new row that names the job it repeats, and
// it keeps the commit the original pinned, so a retry cannot land on a
// different commit than the one that was submitted.
//
// A finished job is the only thing a retry may repeat. A job that is still
// queued or running is refused (one node runs one job), and a job whose outcome
// is unknown is refused too: its node stays blocked until a person has verified
// what happened and cancelled the unknown record.
func (s *Server) handleRetryProvisionJob(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	if _, apiErr := s.requireProvision(); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	jobID := r.PathValue("id")
	var req struct{}
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var created string
	s.runIdempotent(w, r, sc, idemRequest{operation: opJobRetry, target: jobID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			original, err := s.deps.Store.ProvisionJob(ctx, tx, jobID)
			if err != nil {
				return result{}, err
			}
			switch original.State {
			case sqlite.ProvQueued, sqlite.ProvRunning:
				return result{}, newError(http.StatusConflict, CodeProvisionConflict,
					"作业还没有结束，结束后才能重试").
					with("job_id", original.ID).with("state", original.State)
			case sqlite.ProvUnknown:
				return result{}, newError(http.StatusConflict, CodeProvisionJobUnknown,
					"作业结果未知，不能直接重试：先到节点上核对实际结果，再显式取消这条记录以解除节点锁").
					with("job_id", original.ID).with("state", original.State)
			}
			node, err := s.liveNode(ctx, tx, original.NodeID)
			if err != nil {
				return result{}, err
			}
			now := s.nowMS()
			if _, err := s.deps.Store.ProvisionProfile(ctx, tx, node.ID); err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					return result{}, newError(http.StatusConflict, CodeProvisionConflict,
						"该节点还没有登记受管连接，不能重试").with("node_id", node.ID)
				}
				return result{}, err
			}
			if original.Kind == sqlite.ProvKindRepoDistribution {
				if apiErr := s.recheckDistribution(ctx, tx, original, node); apiErr != nil {
					return result{}, apiErr
				}
			}
			if apiErr := s.refuseActiveRuns(ctx, tx, node.ID); apiErr != nil {
				return result{}, apiErr
			}
			next := *original
			next.ID = uuid.NewString()
			next.State, next.Error = sqlite.ProvQueued, ""
			next.RetryOf = &original.ID
			next.CreatedBy = &sc.actorID
			next.CreatedAt, next.UpdatedAt = now, now
			next.StartedAt, next.FinishedAt = nil, nil
			// What the original observed and produced belongs to the original
			// record; the retry observes again. The pinned commit is the one
			// field that is carried over, because it is part of the request.
			next.Head, next.Dirty, next.BindingID = nil, nil, nil
			names := provision.DistributionSteps()
			if next.Kind == sqlite.ProvKindNodeProvision {
				names = provision.NodeSteps(provision.PackagesOfJob(next.PackagesJSON))
			}
			steps := provision.StepsOfJob(next.ID, names, now)
			if err := s.deps.Store.InsertProvisionJob(ctx, tx, next); err != nil {
				return result{}, nodeBusy(err, node.ID)
			}
			if err := s.deps.Store.InsertProvisionSteps(ctx, tx, steps); err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: next.ID,
				Action: provision.AuditJobRetry, Result: audit.ResultOK,
				Summary: "重试作业 " + original.ID + "（原状态 " + original.State + "），原记录不改写",
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, provision.EventJobRetried, next.ID,
				map[string]any{"job_id": next.ID, "retry_of": original.ID, "state": sqlite.ProvQueued}, now); err != nil {
				return result{}, err
			}
			created = next.ID
			return result{
				status:   http.StatusAccepted,
				data:     map[string]any{"job": viewOfProvisionJob(next, steps)},
				location: "/api/v1/provision-jobs/" + next.ID,
			}, nil
		})
	s.afterCommit(r.Context(), sc.actorID, opJobRetry, idempotencyKey(r), created != "", func(context.Context) {
		s.startProvisionJob(created)
	})
}

// pinManagedProfile records the connection a person verified, or checks that
// the pinned one is still the same machine.
//
// A managed connection is pinned on first registration: host, port, account,
// host key, connection reference and allowed root never change afterwards,
// because a job that quietly followed a different machine would be an
// authorisation nobody gave. A different trust anchor here is a conflict for a
// person to resolve. The credential reference is the one field that rotates: a
// replaced key is an update, not a rebind.
func (s *Server) pinManagedProfile(ctx context.Context, tx *sql.Tx, node *sqlite.Node,
	profile provision.Profile, now int64) (*sqlite.ProvisionProfile, *apiError) {
	endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, tx, node.ID)
	if err != nil {
		return nil, storeError(err)
	}
	if len(endpoints) == 0 {
		return nil, newError(http.StatusConflict, CodeProvisionConflict,
			"该节点还没有登记连接引用：先在节点页登记一个入口，再发起受管连接").
			with("node_id", node.ID)
	}
	existing, err := s.deps.Store.ProvisionProfile(ctx, tx, node.ID)
	switch {
	case err == nil:
		if existing.Host != profile.Host || existing.Port != profile.Port || existing.User != profile.User {
			return nil, newError(http.StatusConflict, CodeProvisionConflict,
				"该节点已经固定在另一个主机、端口或账户上；换机器是另一个连接，不是改写这一条").
				with("node_id", node.ID).with("host", existing.Host).
				with("port", existing.Port).with("user", existing.User)
		}
		if existing.HostKey != profile.HostKey {
			return nil, newError(http.StatusConflict, CodeHostKeyMismatch,
				"提交的主机公钥与该节点已经固定的不一致：先核对这台主机，再决定是否另行登记").
				with("node_id", node.ID)
		}
		if existing.AllowedRoot != node.AllowedRoot {
			return nil, newError(http.StatusConflict, CodeProvisionConflict,
				"节点的允许根目录在登记受管连接之后变化了；受管连接不跟着改，请人工核对").
				with("node_id", node.ID).with("allowed_root", existing.AllowedRoot)
		}
		if existing.CredentialRef != profile.CredentialRef {
			if uerr := s.deps.Store.SetProvisionCredentialRef(ctx, tx, node.ID, profile.CredentialRef, now); uerr != nil {
				if errors.Is(uerr, sqlite.ErrNotFound) {
					return nil, newError(http.StatusConflict, CodeProvisionConflict,
						"该节点的受管连接已不存在").with("node_id", node.ID)
				}
				return nil, storeError(uerr)
			}
			existing.CredentialRef, existing.UpdatedAt = profile.CredentialRef, now
		}
		return existing, nil
	case errors.Is(err, sqlite.ErrNotFound):
		// The registration is validated before it is stored: a row the
		// connector would refuse must not be written now and discovered at the
		// next start, where a registration it cannot make would keep the whole
		// service from opening.
		candidate := provision.Profile{
			NodeID: node.ID, ConnectionRef: endpoints[0].ConnectionRef,
			Host: profile.Host, Port: profile.Port, User: profile.User,
			CredentialRef: profile.CredentialRef, HostKey: profile.HostKey,
			Root: node.AllowedRoot,
		}
		if cerr := s.deps.Provision.CheckProfile(candidate); cerr != nil {
			return nil, newError(http.StatusConflict, CodeProvisionConflict,
				"这个受管连接不能登记："+cerr.Error()).
				with("node_id", node.ID).with("host", profile.Host).
				with("port", profile.Port)
		}
		other, oerr := s.profileSharingAddress(ctx, tx, profile.Host, profile.Port, node.ID)
		if oerr != nil {
			return nil, storeError(oerr)
		}
		if other != "" {
			return nil, newError(http.StatusConflict, CodeProvisionConflict,
				"这个主机和端口已经登记给另一个节点的受管连接；一个主机端口只有一个节点").
				with("node_id", node.ID).with("other_node_id", other)
		}
		p := sqlite.ProvisionProfile{
			NodeID: node.ID, ConnectionRef: endpoints[0].ConnectionRef,
			Host: profile.Host, Port: profile.Port, User: profile.User,
			CredentialRef: profile.CredentialRef, HostKey: profile.HostKey,
			AllowedRoot: node.AllowedRoot, CreatedAt: now, UpdatedAt: now,
		}
		if ierr := s.deps.Store.InsertProvisionProfile(ctx, tx, p); ierr != nil {
			if errors.Is(ierr, sqlite.ErrConflict) {
				return nil, newError(http.StatusConflict, CodeProvisionConflict,
					"这个连接引用已经登记给另一个节点的受管连接；一个地址只对应一个节点").
					with("connection_ref", p.ConnectionRef)
			}
			return nil, storeError(ierr)
		}
		return &p, nil
	default:
		return nil, storeError(err)
	}
}

// profileSharingAddress reports another node that already pinned the same host
// and port. One host and port is one node: two registrations would share one
// known_hosts entry and one node lock, so the second is refused before it is
// stored.
//
// Only a live registration counts: an archived node's connection is kept for
// the record but holds neither its address nor its host and port, which is
// what lets the machine be registered again under a new node.
func (s *Server) profileSharingAddress(ctx context.Context, q sqlite.Querier,
	host string, port int, nodeID string) (string, error) {
	var other string
	err := q.QueryRowContext(ctx,
		`SELECT node_id FROM managed_node_profiles
		  WHERE host = ? AND port = ? AND node_id <> ? AND archived_at IS NULL`,
		host, port, nodeID).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return other, nil
}

// checkDistributionScope refuses a distribution the project does not own: the
// node must be in the project's workspace, the target path inside the node's
// allowed root, and the pair must be a registered managed connection.
func (s *Server) checkDistributionScope(ctx context.Context, tx *sql.Tx,
	project *sqlite.Project, node *sqlite.Node, canonical string) *apiError {
	if node.WorkspaceID != project.WorkspaceID {
		return newError(http.StatusConflict, CodeProvisionConflict,
			"该节点不在这个项目的工作区里，不能向它分发").
			with("node_id", node.ID).with("project_id", project.ID)
	}
	if !preflight.Within(node.AllowedRoot, canonical, node.OS) {
		return newError(http.StatusUnprocessableEntity, CodeInvalidPath,
			"分发路径不在节点允许的根目录内").
			with("path", canonical).with("allowed_root", node.AllowedRoot)
	}
	if _, err := s.deps.Store.ProvisionProfile(ctx, tx, node.ID); err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return newError(http.StatusConflict, CodeProvisionConflict,
				"该节点还没有登记受管连接：先核实主机指纹并完成登记，再分发").
				with("node_id", node.ID)
		}
		return storeError(err)
	}
	return nil
}

// recheckDistribution re-validates the frozen request of a distribution against
// the state it would run in now: a retry is a new job, so it is refused when
// the project, the node, the path or the source no longer line up.
func (s *Server) recheckDistribution(ctx context.Context, tx *sql.Tx,
	original *sqlite.ProvisionJob, node *sqlite.Node) *apiError {
	if original.ProjectID == nil || original.RepoID == nil {
		return newError(http.StatusConflict, CodeProvisionConflict,
			"这条分发记录缺少项目或仓库，无法重试").with("job_id", original.ID)
	}
	project, err := s.liveProject(ctx, tx, *original.ProjectID)
	if err != nil {
		return asAPIError(err)
	}
	if _, err := s.liveRepository(ctx, tx, project.ID, *original.RepoID); err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			return apiErr
		}
		return storeError(err)
	}
	if apiErr := s.checkDistributionScope(ctx, tx, project, node, original.Path); apiErr != nil {
		return apiErr
	}
	owner, err := repositoryAliasOwner(ctx, tx, project.ID, original.Remote)
	if err != nil {
		return storeError(err)
	}
	if owner != "" && owner != *original.RepoID {
		return newError(http.StatusConflict, CodeAliasConflict,
			"这个来源现在属于项目中另一个逻辑仓库，重试会错绑，必须先人工核对").
			with("trusted_remote", original.Remote).with("repo_id", owner)
	}
	return nil
}

// trustDistributionSource records the source an explicit distribution names.
//
// Submitting a distribution is the person saying "this remote is this
// repository's source", so the alias is recorded with that submission and no
// further confirmation call is needed. A remote already recorded for another
// logical repository of the project is never re-pointed: that is a conflict for
// a person, not a merge (§3.2 "远端别名经人确认，fork 不自动合并").
func (s *Server) trustDistributionSource(ctx context.Context, tx *sql.Tx,
	requestID, projectID, repoID, remote, actorID string, now int64) *apiError {
	owner, err := repositoryAliasOwner(ctx, tx, projectID, remote)
	if err != nil {
		return storeError(err)
	}
	if owner == repoID {
		return nil
	}
	if owner != "" {
		return newError(http.StatusConflict, CodeAliasConflict,
			"这个来源已经记录为项目中另一个逻辑仓库的远端；不按名称合并，请人工核对").
			with("trusted_remote", remote).with("repo_id", owner)
	}
	// An archived logical repository no longer owns its remote (#85). Releasing
	// its alias rows goes through the same call the other two paths use, so the
	// release is audited the same way here as when a repository is created with
	// a remote or an alias is added by hand.
	if rerr := s.releaseArchivedAliases(ctx, tx, requestID, projectID, remote, actorID, now); rerr != nil {
		return storeError(rerr)
	}
	if ierr := s.deps.Store.InsertRepositoryAlias(ctx, tx, uuid.NewString(), repoID,
		projectID, remote, actorID, now); ierr != nil {
		if errors.Is(ierr, sqlite.ErrConflict) {
			return newError(http.StatusConflict, CodeAliasConflict,
				"这个来源已经被项目中的仓库占用，不能重复绑定").with("trusted_remote", remote)
		}
		return storeError(ierr)
	}
	return nil
}

// repositoryAliasOwner reports which logical repository of a project a remote
// is already recorded for. One remote names one repository.
//
// Only a live repository owns a remote: an archived repository keeps its
// history but no longer holds the alias, so its rows are ignored here and the
// remote is free for the repository that claims it now (#85).
//
// It reads the table directly: repository_aliases is a small, append only set
// and this is the one question the API asks about it that the store layer has
// no accessor for.
func repositoryAliasOwner(ctx context.Context, q sqlite.Querier, projectID, remote string) (string, error) {
	var repoID string
	err := q.QueryRowContext(ctx,
		`SELECT ra.repo_id
		   FROM repository_aliases ra
		   JOIN repositories r ON r.id = ra.repo_id AND r.project_id = ra.project_id
		  WHERE ra.project_id = ? AND ra.trusted_remote = ? AND r.archived_at IS NULL`,
		projectID, remote).Scan(&repoID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return repoID, nil
}

// refuseActiveRuns refuses to install or distribute under an execution that has
// not finished: replacing the toolchain or the checkout a running agent is
// reading changes the scene under it.
func (s *Server) refuseActiveRuns(ctx context.Context, tx *sql.Tx, nodeID string) *apiError {
	active, err := s.deps.Store.ActiveRunCountForNode(ctx, tx, nodeID)
	if err != nil {
		return storeError(err)
	}
	if active > 0 {
		return newError(http.StatusConflict, CodeProvisionConflict,
			"该节点上还有未结束的运行：先等它结束或停掉，再装配或分发").
			with("node_id", nodeID).with("active_runs", active)
	}
	return nil
}

// idempotencyKey is the key of this request. runIdempotent already refuses a
// state changing call without one, so every call site here has a value.
func idempotencyKey(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(IdempotencyHeader))
}

// preflightWrite checks the two request envelope rules of a state changing call
// that runIdempotent applies later: an Idempotency-Key it will accept, and an
// If-Match it can read. A call that dials a host checks them first, so a request
// that cannot be recorded is refused before it has probed anything.
func preflightWrite(r *http.Request) *apiError {
	key := idempotencyKey(r)
	if key == "" {
		return newError(http.StatusBadRequest, CodeIdempotencyKeyRequired,
			"写动作必须带 Idempotency-Key")
	}
	if len(key) > 200 {
		return newError(http.StatusBadRequest, CodeInvalidRequest, "Idempotency-Key 过长")
	}
	if _, apiErr := parseIfMatch(r); apiErr != nil {
		return apiErr
	}
	return nil
}

// afterCommitTimeout bounds the work that follows a committed write. It is short
// because nothing but a lookup and a goroutine start happens there, and it
// exists so a service that is closing cannot be held by a store that is gone.
const afterCommitTimeout = 5 * time.Second

// afterCommit runs a post commit action only when this request's write really
// landed.
//
// Two things are deliberate here. The lookup and the action run on a context
// detached from the request but bounded: a browser may close the connection the
// instant the response arrives, and a job that has already committed must still
// be started — a request context would silently cancel the start. And the action
// runs only when the idempotency record is present: runIdempotent has no hook
// after the commit, so a flag set inside the transaction would survive a
// rollback, while the record is written by that same transaction. A call that
// only replayed a stored result never sets the flag, so a side effect is never
// repeated either.
func (s *Server) afterCommit(ctx context.Context, actorID, operation, key string, acted bool,
	fn func(ctx context.Context)) {
	if !acted {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterCommitTimeout)
	defer cancel()
	if !s.hasStoredResult(ctx, actorID, operation, key) {
		return
	}
	fn(ctx)
}

// startProvisionJob starts a job once its record has committed. The record comes
// first, so a process that stops between the two leaves a queued job the next
// start turns into `unknown`, never a remote write nobody recorded.
//
// The registration the job needs is made by the job's own first step, which
// re-reads the connection a person registered and hands it to the connector:
// nothing here rewrites the trust record of every other node on each submission.
func (s *Server) startProvisionJob(jobID string) {
	s.deps.Provision.Enqueue(jobID)
}

// nodeBusy turns the one unfinished job per node rule into the answer a caller
// can act on: the same node never gets a second writer.
func nodeBusy(err error, nodeID string) error {
	if errors.Is(err, sqlite.ErrConflict) {
		return newError(http.StatusConflict, CodeProvisionConflict,
			"该节点上还有一个未结束的装配或分发作业；一律等它结束或人工处理后再提交").
			with("node_id", nodeID)
	}
	return err
}

// checkManagedCredential refuses a reference that names a key the operator has
// not staged.
//
// The service never holds a credential value, but a reference to a file that is
// not there has to be a refusal and not a connection attempt: nothing is dialled
// for a key nobody put in place, and the operator's own ~/.ssh keys are never a
// fallback. `agent` is the one reference with nothing to check, because the
// ssh-agent of the service account is not a file.
//
// It mirrors what the connector checks before it builds its ssh command line, so
// the answer a person gets here is the one the call would give — without the
// process.
func checkManagedCredential(dir, ref string) *apiError {
	if ref == "agent" {
		return nil
	}
	refuse := func(reason string) *apiError {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"托管目录里没有可用的凭据引用 "+ref+"："+reason).
			with("field", "credential_ref").with("credential_ref", ref)
	}
	realKeys, err := filepath.EvalSymlinks(filepath.Join(dir, managedssh.KeysDir))
	if err != nil {
		return refuse("凭据目录 " + managedssh.KeysDir + "/ 不可用")
	}
	path := filepath.Join(realKeys, ref)
	info, err := os.Lstat(path)
	if err != nil {
		return refuse("这个密钥文件还没有放进托管目录")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, lerr := filepath.EvalSymlinks(path)
		if lerr != nil || !pathWithin(realKeys, resolved) {
			return refuse("符号链接指向托管目录之外")
		}
		path = resolved
		if info, err = os.Stat(path); err != nil {
			return refuse("读不到这个文件")
		}
	}
	if !info.Mode().IsRegular() {
		return refuse("不是普通文件")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return refuse("文件权限过宽，应为 0600")
	}
	return nil
}

// pathWithin reports whether one resolved path is inside a resolved directory.
// Both are already physical paths, so this is a check on whole path elements:
// keys-old is not inside keys.
func pathWithin(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// managedProfileFromRequest validates the connection a person typed and turns
// it into the profile the connector works with.
//
// Every field is an address or a reference: no credential value ever travels in
// a request, and an empty host key is left empty so a scan can run before
// anything is trusted.
func managedProfileFromRequest(host string, port int, user, credentialRef, hostKey string) (provision.Profile, *apiError) {
	h := strings.TrimSpace(host)
	if !managedHostPattern.MatchString(h) {
		return provision.Profile{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"host 必须是主机名或 IPv4 地址，不能带用户名、端口或 ssh 选项").with("field", "host")
	}
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return provision.Profile{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"port 必须在 1 到 65535 之间").with("field", "port")
	}
	u := strings.TrimSpace(user)
	if !managedUserPattern.MatchString(u) {
		return provision.Profile{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"user 不是可登录的远端用户名").with("field", "user")
	}
	ref := strings.TrimSpace(credentialRef)
	if ref != "agent" && !managedKeyPattern.MatchString(ref) {
		return provision.Profile{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"credential_ref 只能是 agent 或托管目录 keys/ 下的密钥文件名；"+
				"界面只发送引用，绝不发送私钥、口令或令牌").with("field", "credential_ref")
	}
	key := ""
	if strings.TrimSpace(hostKey) != "" {
		normalized, err := provision.NormalizeHostKey(hostKey)
		if err != nil {
			return provision.Profile{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"host_key 必须是「算法 base64」形式的主机公钥").with("field", "host_key")
		}
		key = normalized
	}
	return provision.Profile{Host: h, Port: port, User: u, CredentialRef: ref, HostKey: key}, nil
}

// provisionPackages checks the package list of an assembly. The catalogue is
// fixed, so an unknown or repeated name is refused rather than quietly dropped.
func provisionPackages(names []string) ([]string, *apiError) {
	if len(names) == 0 {
		return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"packages 至少要选一个受管软件包").with("field", "packages")
	}
	out, err := provision.ValidatePackageNames(names)
	if err != nil {
		return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"packages 含有不受支持的软件包").with("field", "packages").with("reason", err.Error())
	}
	return out, nil
}

// provisionRequestDigest fingerprints the frozen request of one job: the same
// submission shares it, and a differing one is recognisable as a different
// request.
func provisionRequestDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
