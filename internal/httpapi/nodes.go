package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Node entry point states and observation sources exposed by the API.
const (
	endpointStatePending  = "pending"
	endpointStateVerified = "verified"
)

// nodeView is the API shape of a node with every entry point it has.
type nodeView struct {
	ID                   string         `json:"id"`
	WorkspaceID          string         `json:"workspace_id"`
	DisplayName          string         `json:"display_name"`
	IdentityState        string         `json:"identity_state"`
	OS                   string         `json:"os"`
	AllowedRoot          string         `json:"allowed_root"`
	CapabilitySnapshotID *string        `json:"trusted_capability_snapshot_id"`
	Revision             int64          `json:"revision"`
	CreatedAt            int64          `json:"created_at"`
	UpdatedAt            int64          `json:"updated_at"`
	ArchivedAt           *int64         `json:"archived_at,omitempty"`
	Endpoints            []endpointView `json:"endpoints"`
}

type endpointView struct {
	ID                  string `json:"id"`
	ConnectionRef       string `json:"connection_ref"`
	State               string `json:"state"`
	IdentityEvidenceRef string `json:"identity_evidence_ref,omitempty"`
	VerifiedAt          *int64 `json:"verified_at,omitempty"`
	Revision            int64  `json:"revision"`
}

// capabilityView is one observation. `trusted` is true only for a node
// observation: a client report is always shown as untrusted (§5.5, §7.1).
type capabilityView struct {
	ID                 string                      `json:"id"`
	NodeID             string                      `json:"node_id"`
	Source             string                      `json:"source"`
	Trusted            bool                        `json:"trusted"`
	ConnectionRef      string                      `json:"connection_ref"`
	ConnectionEpoch    string                      `json:"connection_epoch"`
	RuntimeInstanceRef string                      `json:"runtime_instance_ref,omitempty"`
	Generation         int64                       `json:"generation"`
	Version            string                      `json:"version"`
	Decision           string                      `json:"decision"`
	Result             string                      `json:"result"`
	SchemaDigest       string                      `json:"schema_digest,omitempty"`
	SchemaMatches      bool                        `json:"schema_matches"`
	Missing            []string                    `json:"missing"`
	Degradations       []string                    `json:"degradations"`
	Tools              []preflight.ToolObservation `json:"tools"`
	ReportedBy         *string                     `json:"reported_by,omitempty"`
	Note               string                      `json:"note,omitempty"`
	ObservedAt         int64                       `json:"observed_at"`
	RecordedAt         int64                       `json:"recorded_at"`
}

func viewOfNode(n sqlite.Node, endpoints []sqlite.NodeEndpoint) nodeView {
	eps := make([]endpointView, 0, len(endpoints))
	for _, e := range endpoints {
		eps = append(eps, endpointView{
			ID:                  e.ID,
			ConnectionRef:       e.ConnectionRef,
			State:               e.State,
			IdentityEvidenceRef: e.IdentityEvidenceRef,
			VerifiedAt:          e.VerifiedAt,
			Revision:            e.Revision,
		})
	}
	return nodeView{
		ID:                   n.ID,
		WorkspaceID:          n.WorkspaceID,
		DisplayName:          n.DisplayName,
		IdentityState:        n.IdentityState,
		OS:                   n.OS,
		AllowedRoot:          n.AllowedRoot,
		CapabilitySnapshotID: n.CapabilitySnapshotID,
		Revision:             n.Revision,
		CreatedAt:            n.CreatedAt,
		UpdatedAt:            n.UpdatedAt,
		ArchivedAt:           n.ArchivedAt,
		Endpoints:            eps,
	}
}

func viewOfCapability(c sqlite.CapabilitySnapshot) capabilityView {
	return capabilityView{
		ID:                 c.ID,
		NodeID:             c.NodeID,
		Source:             c.Source,
		Trusted:            c.Source == sqlite.SourceNodeObserved,
		ConnectionRef:      c.ConnectionRef,
		ConnectionEpoch:    c.ConnectionEpoch,
		RuntimeInstanceRef: c.RuntimeInstanceRef,
		Generation:         c.Generation,
		Version:            c.Version,
		Decision:           c.Decision,
		Result:             c.Result,
		SchemaDigest:       c.SchemaDigest,
		SchemaMatches:      c.SchemaMatches,
		Missing:            decodeStrings(c.MissingJSON),
		Degradations:       decodeStrings(c.DegradationsJSON),
		Tools:              decodeTools(c.ToolsJSON),
		ReportedBy:         c.ReportedBy,
		Note:               c.Note,
		ObservedAt:         c.ObservedAt,
		RecordedAt:         c.RecordedAt,
	}
}

func decodeStrings(raw string) []string {
	var out []string
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func decodeTools(raw string) []preflight.ToolObservation {
	var out []preflight.ToolObservation
	if strings.TrimSpace(raw) == "" {
		return []preflight.ToolObservation{}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []preflight.ToolObservation{}
	}
	if out == nil {
		return []preflight.ToolObservation{}
	}
	return out
}

func checkConnectionRef(value string) (string, *apiError) {
	ref := strings.TrimSpace(value)
	if ref == "" {
		return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, "connection_ref 不能为空").
			with("field", "connection_ref")
	}
	if len(ref) > 200 {
		return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, "connection_ref 过长").
			with("field", "connection_ref")
	}
	for _, r := range ref {
		if r < 0x21 || r == 0x7f {
			return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"connection_ref 不能含空白或控制字符").with("field", "connection_ref")
		}
	}
	return ref, nil
}

func checkNodeOS(value string) (string, *apiError) {
	os := strings.ToLower(strings.TrimSpace(value))
	if os == "" {
		return "unknown", nil
	}
	switch os {
	case "linux", "darwin", "windows", "unknown":
		return os, nil
	}
	return "", newError(http.StatusUnprocessableEntity, CodeInvalidBody, "os 取值不受支持").
		with("field", "os").with("value", value)
}

type createNodeRequest struct {
	DisplayName   string `json:"display_name"`
	AllowedRoot   string `json:"allowed_root"`
	OS            string `json:"os"`
	ConnectionRef string `json:"connection_ref"`
}

// handleCreateNode registers a node by hand together with its first entry
// point. Nothing is scanned, probed or installed (§4.2).
func (s *Server) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	var req createNodeRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	displayName, apiErr := checkName("display_name", req.DisplayName)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	root, err := preflight.Canonical(req.AllowedRoot)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
			"allowed_root 必须是绝对路径，且不含 . 或 .. 段").
			with("field", "allowed_root").with("reason", err.Error()))
		return
	}
	nodeOS, apiErr := checkNodeOS(req.OS)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	ref, apiErr := checkConnectionRef(req.ConnectionRef)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "node.create"}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		identity, err := s.deps.Store.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return result{}, err
		}
		node := sqlite.Node{
			ID:            uuid.NewString(),
			WorkspaceID:   identity.Workspace.ID,
			OwnerActorID:  sc.actorID,
			DisplayName:   displayName,
			IdentityState: "unverified",
			OS:            nodeOS,
			AllowedRoot:   root,
			Revision:      1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := s.deps.Store.InsertNode(ctx, tx, node); err != nil {
			return result{}, err
		}
		endpoint := sqlite.NodeEndpoint{
			ID:            uuid.NewString(),
			NodeID:        node.ID,
			ConnectionRef: ref,
			State:         endpointStatePending,
			Revision:      1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := s.deps.Store.InsertNodeEndpoint(ctx, tx, endpoint); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeEndpointAliasConflict,
					"该连接地址已属于另一个节点；同一地址不能共享给不同节点").
					with("connection_ref", ref)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
			Action: audit.ActionNodeCreate, Result: audit.ResultOK,
			Summary: "登记节点 " + displayName + " (" + root + ")",
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.created", node.ID,
			map[string]any{"node_id": node.ID, "connection_ref": ref}, now); err != nil {
			return result{}, err
		}
		revision := node.Revision
		return result{
			status:   http.StatusCreated,
			data:     map[string]any{"node": viewOfNode(node, []sqlite.NodeEndpoint{endpoint})},
			revision: &revision,
			location: "/api/v1/nodes/" + node.ID,
		}, nil
	})
}

func (s *Server) handleListNode(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	identity, err := s.deps.Store.EnsurePersonalIdentity(ctx, s.deps.Store.Read(), s.nowMS())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	nodes, err := s.deps.Store.ListNodesAll(ctx, s.deps.Store.Read(), identity.Workspace.ID, includeArchivedQuery(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]nodeView, 0, len(nodes))
	for _, n := range nodes {
		endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, s.deps.Store.Read(), n.ID)
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		views = append(views, viewOfNode(n, endpoints))
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: map[string]any{"nodes": views}}, false)
}

func (s *Server) handleGetNode(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	node, err := s.deps.Store.Node(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, s.deps.Store.Read(), node.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	data := map[string]any{"node": viewOfNode(*node, endpoints)}
	if cap, err := s.deps.Store.LatestCapabilitySnapshot(ctx, s.deps.Store.Read(), node.ID, sqlite.SourceNodeObserved); err == nil {
		data["capability"] = viewOfCapability(*cap)
	}
	if report, err := s.deps.Store.LatestCapabilitySnapshot(ctx, s.deps.Store.Read(), node.ID, sqlite.SourceClientReport); err == nil {
		data["latest_self_report"] = viewOfCapability(*report)
	}
	revision := node.Revision
	s.writeResult(w, r, result{status: http.StatusOK, data: data, revision: &revision}, false)
}

type updateNodeRequest struct {
	DisplayName string `json:"display_name"`
	AllowedRoot string `json:"allowed_root"`
}

// handleUpdateNode changes the display name or the allowed root. Changing the
// root makes every existing preflight stale: the plan is recomputed and
// compared, never patched in place.
func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	var req updateNodeRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	displayName, apiErr := checkName("display_name", req.DisplayName)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	root, err := preflight.Canonical(req.AllowedRoot)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidPath,
			"allowed_root 必须是绝对路径，且不含 . 或 .. 段").
			with("field", "allowed_root").with("reason", err.Error()))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "node.update", target: nodeID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		node, err := s.deps.Store.Node(ctx, tx, nodeID)
		if err != nil {
			return result{}, err
		}
		if in.ifMatch == nil {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"修改必须带 If-Match").with("current_revision", node.Revision)
		}
		if *in.ifMatch != node.Revision {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"修订已变化，请重新读取后重试").
				with("current_revision", node.Revision).with("provided_revision", *in.ifMatch)
		}
		now := s.nowMS()
		if err := s.deps.Store.UpdateNodePath(ctx, tx, node.ID, displayName, root, node.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		updated, err := s.deps.Store.Node(ctx, tx, node.ID)
		if err != nil {
			return result{}, err
		}
		endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, tx, node.ID)
		if err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
			Action: audit.ActionNodeUpdate, Result: audit.ResultOK,
			Summary: "节点 " + displayName + " 允许根目录改为 " + root,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.updated", node.ID,
			map[string]any{"node_id": node.ID, "allowed_root": root, "revision": updated.Revision}, now); err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status:   http.StatusOK,
			data:     map[string]any{"node": viewOfNode(*updated, endpoints)},
			revision: &revision,
		}, nil
	})
}

type addEndpointRequest struct {
	ConnectionRef string `json:"connection_ref"`
}

// handleAddNodeEndpoint adds another entry point to an existing node. The new
// entry point shares the node's identity, path protection and resource checks;
// the same address on a different node is a conflict, never a silent merge.
func (s *Server) handleAddNodeEndpoint(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	var req addEndpointRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	ref, apiErr := checkConnectionRef(req.ConnectionRef)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "node.endpoint_add", target: nodeID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		node, err := s.deps.Store.Node(ctx, tx, nodeID)
		if err != nil {
			return result{}, err
		}
		existing, err := s.deps.Store.NodeEndpointByAddress(ctx, tx, ref)
		switch {
		case err == nil && existing.NodeID != node.ID:
			return result{}, newError(http.StatusConflict, CodeEndpointAliasConflict,
				"该连接地址已属于另一个节点；别名不能借给不同节点绕过身份与路径保护").
				with("connection_ref", ref).with("owner_node_id", existing.NodeID)
		case err == nil:
			return result{}, newError(http.StatusConflict, CodeEndpointAliasConflict,
				"该连接地址已经是本节点的入口").with("connection_ref", ref)
		case !errors.Is(err, sqlite.ErrNotFound):
			return result{}, err
		}
		now := s.nowMS()
		endpoint := sqlite.NodeEndpoint{
			ID:            uuid.NewString(),
			NodeID:        node.ID,
			ConnectionRef: ref,
			State:         endpointStatePending,
			Revision:      1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := s.deps.Store.InsertNodeEndpoint(ctx, tx, endpoint); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeEndpointAliasConflict,
					"该连接地址已被占用").with("connection_ref", ref)
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
			Action: audit.ActionNodeEndpointAdd, Result: audit.ResultOK,
			Summary: "为节点 " + node.DisplayName + " 增加入口 " + ref,
		}, now); err != nil {
			return result{}, err
		}
		revision := node.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"endpoint": endpointView{
				ID: endpoint.ID, ConnectionRef: endpoint.ConnectionRef, State: endpoint.State,
				Revision: endpoint.Revision,
			}},
			revision: &revision,
		}, nil
	})
}

type selfReportBody struct {
	ClaimedVersion    string        `json:"claimed_version"`
	ClaimedGeneration int64         `json:"claimed_generation"`
	ClaimedTools      []claimedTool `json:"claimed_tools"`
	Note              string        `json:"note"`
}

type claimedTool struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Available bool   `json:"available"`
}

type nodeCheckRequest struct {
	EndpointID    string          `json:"endpoint_id"`
	ConnectionRef string          `json:"connection_ref"`
	Mode          string          `json:"mode"`
	SelfReport    *selfReportBody `json:"self_report"`
	Note          string          `json:"note"`
}

// handleNodeCheck records what is known about a node. Two modes are strictly
// separated:
//
//   - `probe` talks to the node's runtime. Its result is a node observation and
//     the only thing that can confirm identity, capability or a tool.
//   - `self_report` stores what a person typed in. It is kept, displayed and
//     marked untrusted; it never confirms anything and never substitutes for a
//     probe (a build without a node connection can therefore only produce the
//     second kind).
func (s *Server) handleNodeCheck(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	nodeID := r.PathValue("id")
	var req nodeCheckRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	mode := strings.TrimSpace(req.Mode)
	if mode != "probe" && mode != "self_report" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"mode 必须是 probe 或 self_report").with("field", "mode"))
		return
	}
	if mode == "self_report" && req.SelfReport == nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"self_report 模式必须提供 self_report").with("field", "self_report"))
		return
	}

	// A probe talks to the node's runtime, so it happens before the write
	// transaction opens: the serialized writer only does local work (§3.4).
	// The handshake is read only, so probing again for a replayed request is
	// harmless — the stored result is what the replay returns.
	var probe nodeprobe.Observation
	if mode == "probe" {
		node, err := s.deps.Store.Node(r.Context(), s.deps.Store.Read(), nodeID)
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		endpoint, apiErr := s.resolveCheckEndpoint(r.Context(), s.deps.Store.Read(),
			node.ID, req.EndpointID, req.ConnectionRef)
		if apiErr != nil {
			writeError(w, r, apiErr)
			return
		}
		observed, probeErr := s.observeNode(r.Context(), node, endpoint)
		if probeErr != nil {
			if errors.Is(probeErr, nodeprobe.ErrUnavailable) {
				writeError(w, r, newError(http.StatusServiceUnavailable, CodeCapabilityUnavailable,
					"本节点没有可用连接，无法取得可信观测；只能记录客户端自报，它不作为证据").
					with("node_id", node.ID).with("connection_ref", endpoint.ConnectionRef).
					retryable(true))
				return
			}
			writeError(w, r, newError(http.StatusServiceUnavailable, CodeCapabilityUnavailable,
				"节点观测失败，未记录任何结论").with("node_id", node.ID).retryable(true))
			return
		}
		probe = observed
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "node.check", target: nodeID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		node, err := s.deps.Store.Node(ctx, tx, nodeID)
		if err != nil {
			return result{}, err
		}
		endpoint, apiErr := s.resolveCheckEndpoint(ctx, tx, node.ID, req.EndpointID, req.ConnectionRef)
		if apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()

		if mode == "self_report" {
			snapshot := sqlite.CapabilitySnapshot{
				ID:               uuid.NewString(),
				NodeID:           node.ID,
				EndpointID:       &endpoint.ID,
				ConnectionRef:    endpoint.ConnectionRef,
				ConnectionEpoch:  "self-report",
				Generation:       req.SelfReport.ClaimedGeneration,
				Version:          strings.TrimSpace(req.SelfReport.ClaimedVersion),
				MethodsJSON:      "[]",
				FeaturesJSON:     "[]",
				ToolsJSON:        encodeTools(claimedTools(req.SelfReport)),
				Decision:         "unavailable",
				MissingJSON:      "[]",
				DegradationsJSON: "[]",
				Result:           "unknown",
				Source:           sqlite.SourceClientReport,
				ReportedBy:       &sc.actorID,
				Note:             firstNonEmpty(req.SelfReport.Note, req.Note, "客户端自报，不作为可用性证据"),
				ObservedAt:       now,
				RecordedAt:       now,
			}
			if err := s.deps.Store.InsertCapabilitySnapshot(ctx, tx, snapshot); err != nil {
				return result{}, err
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
				Action: audit.ActionNodeCheck, Result: audit.ResultOK,
				Summary: "记录客户端自报（非可信观测）for 节点 " + node.DisplayName,
			}, now); err != nil {
				return result{}, err
			}
			revision := node.Revision
			return result{
				status: http.StatusCreated,
				data: map[string]any{
					"check":          viewOfCapability(snapshot),
					"trusted":        false,
					"identity_state": node.IdentityState,
					"note":           "客户端自报只作记录；节点身份与工具可用性仍按未确认处理",
				},
				revision: &revision,
			}, nil
		}

		// Probe mode: the observation came from the node itself, before this
		// transaction opened.
		obs := probe
		snapshot := sqlite.CapabilitySnapshot{
			ID:                 uuid.NewString(),
			NodeID:             node.ID,
			EndpointID:         &endpoint.ID,
			ConnectionRef:      obs.ConnectionRef,
			ConnectionEpoch:    obs.ConnectionEpoch,
			RuntimeInstanceRef: obs.RuntimeInstanceRef,
			Generation:         obs.Generation,
			Version:            obs.Version,
			MethodsJSON:        mustJSON(obs.Methods),
			FeaturesJSON:       mustJSON(obs.Features),
			ToolsJSON:          mustJSON(probeTools(obs.Tools)),
			SchemaDigest:       obs.SchemaDigest,
			SchemaMatches:      obs.SchemaMatches,
			Decision:           obs.Decision,
			MissingJSON:        mustJSON(obs.Missing),
			DegradationsJSON:   mustJSON(obs.Degradations),
			Result:             obs.Result,
			Source:             sqlite.SourceNodeObserved,
			Note:               firstNonEmpty(req.Note, ""),
			ObservedAt:         obs.ObservedAt.UTC().UnixMilli(),
			RecordedAt:         now,
		}
		if err := s.deps.Store.InsertCapabilitySnapshot(ctx, tx, snapshot); err != nil {
			return result{}, err
		}
		identityState := node.IdentityState
		if obs.IdentityConfirmed {
			identityState = "confirmed"
			if err := s.deps.Store.VerifyNodeEndpoint(ctx, tx, endpoint.ID, obs.IdentityEvidenceRef, now); err != nil {
				return result{}, err
			}
			if err := s.deps.Store.SetNodeCapabilitySnapshot(ctx, tx, node.ID, snapshot.ID, identityState, now); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusConflict, CodeConflict, "能力快照不能作为该节点的可信观测")
				}
				return result{}, err
			}
		} else if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
			Action: audit.ActionNodeCheck, Result: audit.ResultFailed,
			Summary: "节点观测未能确认运行时身份：" + node.DisplayName,
		}, now); err != nil {
			return result{}, err
		}
		if obs.IdentityConfirmed {
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: node.ID,
				Action: audit.ActionNodeCheck, Result: audit.ResultOK,
				Summary: "节点观测确认身份与能力：" + node.DisplayName + " (" + snapshot.Decision + ")",
			}, now); err != nil {
				return result{}, err
			}
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "node.checked", node.ID,
			map[string]any{
				"node_id": node.ID, "snapshot_id": snapshot.ID, "source": snapshot.Source,
				"decision": snapshot.Decision, "identity_state": identityState,
			}, now); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Node(ctx, tx, node.ID)
		if err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{
				"check":          viewOfCapability(snapshot),
				"trusted":        true,
				"identity_state": updated.IdentityState,
			},
			revision: &revision,
		}, nil
	})
}

// observeNode asks the configured probe. With no probe wired in (this build has
// no real node transport) it reports the node as unobservable instead of
// inventing a result.
func (s *Server) observeNode(ctx context.Context, node *sqlite.Node, endpoint *sqlite.NodeEndpoint) (nodeprobe.Observation, error) {
	probe := s.deps.NodeProbe
	if probe == nil {
		probe = nodeprobe.UnavailableProbe{}
	}
	return probe.Observe(ctx, nodeprobe.Request{
		NodeID:        node.ID,
		NodeName:      node.DisplayName,
		ConnectionRef: endpoint.ConnectionRef,
		AllowedRoot:   node.AllowedRoot,
		OS:            node.OS,
	})
}

func (s *Server) resolveCheckEndpoint(ctx context.Context, q sqlite.Querier, nodeID, endpointID, connectionRef string) (*sqlite.NodeEndpoint, *apiError) {
	if strings.TrimSpace(endpointID) != "" {
		endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, q, nodeID)
		if err != nil {
			return nil, storeError(err)
		}
		for i := range endpoints {
			if endpoints[i].ID == endpointID {
				return &endpoints[i], nil
			}
		}
		return nil, newError(http.StatusNotFound, CodeNotFound, "该节点没有这个入口").with("endpoint_id", endpointID)
	}
	if strings.TrimSpace(connectionRef) != "" {
		e, err := s.deps.Store.NodeEndpointByAddress(ctx, q, strings.TrimSpace(connectionRef))
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil, newError(http.StatusNotFound, CodeNotFound, "没有这个连接地址的入口").
					with("connection_ref", connectionRef)
			}
			return nil, storeError(err)
		}
		if e.NodeID != nodeID {
			return nil, newError(http.StatusConflict, CodeEndpointAliasConflict,
				"该连接地址属于另一个节点").with("connection_ref", connectionRef)
		}
		return e, nil
	}
	endpoints, err := s.deps.Store.ListNodeEndpoints(ctx, q, nodeID)
	if err != nil {
		return nil, storeError(err)
	}
	if len(endpoints) == 0 {
		return nil, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
			"该节点还没有入口，请先登记 connection_ref")
	}
	return &endpoints[0], nil
}

func claimedTools(report *selfReportBody) []preflight.ToolObservation {
	out := make([]preflight.ToolObservation, 0, len(report.ClaimedTools))
	for _, t := range report.ClaimedTools {
		out = append(out, preflight.ToolObservation{
			Name:      strings.TrimSpace(t.Name),
			Version:   strings.TrimSpace(t.Version),
			Available: t.Available,
			Detail:    "客户端自报",
		})
	}
	return out
}

func probeTools(tools []nodeprobe.ToolState) []preflight.ToolObservation {
	out := make([]preflight.ToolObservation, 0, len(tools))
	for _, t := range tools {
		out = append(out, preflight.ToolObservation{
			Name: t.Name, Version: t.Version, Available: t.Available, Detail: t.Detail,
		})
	}
	return out
}

func encodeTools(tools []preflight.ToolObservation) string {
	raw, err := json.Marshal(tools)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (s *Server) handleListNodeCapabilities(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	node, err := s.deps.Store.Node(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	snapshots, err := s.deps.Store.ListCapabilitySnapshots(ctx, s.deps.Store.Read(), node.ID, 50)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]capabilityView, 0, len(snapshots))
	for _, snapshot := range snapshots {
		views = append(views, viewOfCapability(snapshot))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"capabilities": views, "node_id": node.ID},
	}, false)
}
