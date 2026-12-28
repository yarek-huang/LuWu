package provision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// The decision and result values the capability record takes. They are the
// preflight's own vocabulary; an observation that does not speak it is not
// written down.
var (
	capabilityDecisions = []string{"compatible", "degraded", "rejected", "unavailable"}
	capabilityResults   = []string{"pass", "blocked", "unknown"}
)

// stepProbe updates the node's capability snapshot from a trusted observation.
//
// This is the only part of an assembly that can say anything about what the
// node is, and it says only what it observed:
//
//   - without a probe (or when the probe has no connection to the node) the
//     step records that nothing was observed and changes nothing: the node's
//     identity stays exactly as it was, never "confirmed because the install
//     worked";
//   - an observation is written as a `node_observed` snapshot of this node;
//   - the node is marked confirmed, and its endpoint verified, only when the
//     observation itself confirmed the runtime identity. A successful install,
//     a reachable host and a matching host key are not an authenticated node.
func (r *jobRun) stepProbe(ctx context.Context) (string, string) {
	if r.svc.probe == nil {
		return "未配置节点观测（probe）：未取得可信观测，能力快照未更新，节点身份仍未验证，该节点不能调度", sqlite.StepSkipped
	}
	if !r.haveProf {
		return "主机公钥未核对，不做节点观测", sqlite.StepFailed
	}
	obs, err := r.svc.probe.Observe(ctx, nodeprobe.Request{
		NodeID:        r.node.ID,
		NodeName:      r.node.DisplayName,
		ConnectionRef: r.profile.ConnectionRef,
		AllowedRoot:   r.profile.Root,
		OS:            r.node.OS,
	})
	if err != nil {
		if errors.Is(err, nodeprobe.ErrUnavailable) {
			// No connection means no observation. Nothing is recorded and the
			// node keeps whatever identity state it had.
			return "节点观测不可用（没有可用的观测连接）：能力快照未更新，节点身份仍未验证，该节点不能调度", sqlite.StepSkipped
		}
		return "节点观测失败，能力快照未更新，节点身份仍未验证，该节点不能调度：" + err.Error(), sqlite.StepFailed
	}
	if !containsString(capabilityDecisions, obs.Decision) || !containsString(capabilityResults, obs.Result) {
		return "节点观测没有给出可核对的结论（decision/result），未记录能力快照", sqlite.StepFailed
	}

	now := r.svc.nowMS()
	observedAt := obs.ObservedAt.UTC().UnixMilli()
	if obs.ObservedAt.IsZero() {
		observedAt = now
	}
	connectionRef := firstNonBlank(obs.ConnectionRef, r.profile.ConnectionRef)
	epoch := firstNonBlank(obs.ConnectionEpoch, "unstated")
	snapshot := sqlite.CapabilitySnapshot{
		ID:                 uuid.NewString(),
		NodeID:             r.node.ID,
		ConnectionRef:      connectionRef,
		ConnectionEpoch:    epoch,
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
		Note:               "节点装配后的观测（作业 " + r.job.ID + "）",
		ObservedAt:         observedAt,
		RecordedAt:         now,
	}

	identityConfirmed := obs.IdentityConfirmed
	err = r.svc.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		endpoint, err := r.svc.store.NodeEndpointByAddress(ctx, tx, connectionRef)
		switch {
		case err == nil:
			snapshot.EndpointID = &endpoint.ID
		case errors.Is(err, sqlite.ErrNotFound):
			snapshot.EndpointID = nil
		default:
			return err
		}
		if err := r.svc.store.InsertCapabilitySnapshot(ctx, tx, snapshot); err != nil {
			return err
		}
		if !identityConfirmed {
			// The observation is a fact and stays on the record; it did not
			// prove who the node is, so the node is not marked confirmed.
			return r.svc.audit(ctx, tx, auditRecord{
				objectID: r.job.ID, actorID: actorOf(r.job), action: AuditJob, result: auditFailed,
				summary: "装配后的节点观测未能确认运行时身份（decision=" + snapshot.Decision +
					" result=" + snapshot.Result + "），未记为已认证",
			})
		}
		if snapshot.EndpointID != nil {
			if err := r.svc.store.VerifyNodeEndpoint(ctx, tx, *snapshot.EndpointID, obs.IdentityEvidenceRef, now); err != nil {
				return err
			}
		}
		if err := r.svc.store.SetNodeCapabilitySnapshot(ctx, tx, r.node.ID, snapshot.ID, "confirmed", now); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return errors.New("能力快照不能作为该节点的可信观测")
			}
			return err
		}
		return r.svc.audit(ctx, tx, auditRecord{
			objectID: r.job.ID, actorID: actorOf(r.job), action: AuditJob, result: auditOK,
			summary: "装配后的节点观测确认了运行时身份并更新能力快照（decision=" + snapshot.Decision +
				" result=" + snapshot.Result + "）",
		})
	})
	if err != nil {
		return "记录节点观测结果失败：" + err.Error(), sqlite.StepFailed
	}

	identity := "unconfirmed"
	schedulable := "节点身份未确认，该节点不能调度"
	if identityConfirmed {
		identity = "confirmed"
		schedulable = "节点身份已由可信观测确认"
	}
	return "capability_source=node_observed decision=" + snapshot.Decision +
		" result=" + snapshot.Result + " identity=" + identity +
		" snapshot=" + snapshot.ID + probeToolsLine(obs.Tools) + "；" + schedulable, sqlite.StepSucceeded
}

// probeTools projects the observed tools onto the shape the capability record
// keeps, so a snapshot written here reads the same as one written by a node
// check.
func probeTools(tools []nodeprobe.ToolState) []preflight.ToolObservation {
	out := make([]preflight.ToolObservation, 0, len(tools))
	for _, t := range tools {
		out = append(out, preflight.ToolObservation{
			Name: t.Name, Version: t.Version, Available: t.Available, Detail: t.Detail,
		})
	}
	return out
}

// probeToolsLine summarizes the observed tools in one bounded line.
func probeToolsLine(tools []nodeprobe.ToolState) string {
	if len(tools) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tools)+1)
	for _, t := range tools {
		if len(parts) >= 8 {
			parts = append(parts, "…")
			break
		}
		state := "未安装"
		if t.Available {
			state = "可用"
		}
		version := t.Version
		if version == "" {
			version = "-"
		}
		parts = append(parts, t.Name+"@"+version+":"+state)
	}
	return " tools=" + strings.Join(parts, ",")
}

// mustJSON encodes one list for the snapshot. A value that cannot be encoded
// becomes an empty list rather than aborting a record that is otherwise true.
func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
