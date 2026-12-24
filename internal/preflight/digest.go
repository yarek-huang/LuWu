package preflight

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/yarek-huang/LuWu/internal/blob"
)

// Digested returns the plan with the two volatile fields cleared, so the digest
// identifies the content the user actually confirmed and not the moment it was
// assembled.
func (p Plan) Digested() Plan {
	p.PreflightID = ""
	p.ExpiresAt = 0
	p.Confirmation.PlanDigest = ""
	p.Confirmation.ExpiresAt = 0
	return p
}

// Digest is the canonical digest of the plan content. Any change to what the
// user saw — bot version, tool availability, material versions, authorisation,
// binding, node observation, blockers — produces a different digest, which is
// how a stale preflight is recognised (§4.2 "确认后…任一变化返回 409").
func (p Plan) Digest() (string, error) {
	raw, err := json.Marshal(p.Digested())
	if err != nil {
		return "", fmt.Errorf("preflight: encode plan: %w", err)
	}
	canonical, err := canonicalJSON(raw)
	if err != nil {
		return "", fmt.Errorf("preflight: canonicalize plan: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// MustDigest is Digest for callers that already validated the plan.
func (p Plan) MustDigest() string {
	d, err := p.Digest()
	if err != nil {
		return ""
	}
	return d
}

// WithIdentity stamps the plan with the credential id and expiry of one
// preflight record.
func (p Plan) WithIdentity(id string, expiresAt int64) Plan {
	p.PreflightID = id
	p.ExpiresAt = expiresAt
	p.Confirmation.PlanDigest = p.MustDigest()
	p.Confirmation.ExpiresAt = expiresAt
	return p
}

// canonicalJSON sorts object keys and removes insignificant whitespace. It is
// the same normalization the runtime uses for schema comparison, so a digest
// computed here can be recomputed elsewhere without ambiguity.
func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf strings.Builder
	if err := writeCanonical(&buf, v); err != nil {
		return nil, err
	}
	return []byte(buf.String()), nil
}

func writeCanonical(buf *strings.Builder, v any) error {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(t.String())
	case string:
		encoded, err := json.Marshal(t)
		if err != nil {
			return err
		}
		// json.Marshal escapes <, > and & for HTML safety; the canonical form
		// keeps them literal so the digest does not depend on that escaping.
		s := string(encoded)
		s = strings.ReplaceAll(s, `\u003c`, "<")
		s = strings.ReplaceAll(s, `\u003e`, ">")
		s = strings.ReplaceAll(s, `\u0026`, "&")
		buf.WriteString(s)
	case []any:
		buf.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sortStrings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, k); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeCanonical(buf, t[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		encoded, err := json.Marshal(t)
		if err != nil {
			return err
		}
		buf.Write(encoded)
	}
	return nil
}

func sortStrings(s []string) {
	// Insertion sort keeps this dependency free and the lists are short.
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Diff compares what a preflight recorded with what would be assembled today.
// An empty result means the stored plan is still exactly what the user saw.
func Diff(before, after Plan) []Change {
	var out []Change
	cmp := func(field, reason string, a, b any) {
		ja, jb := jsonOf(a), jsonOf(b)
		if ja == jb {
			return
		}
		out = append(out, Change{Field: field, Before: ja, After: jb, Reason: reason})
	}
	cmp("verdict", "判定已变化", before.Verdict, after.Verdict)
	cmp("task", "任务目标或验收项已变化", before.Task, after.Task)
	cmp("assignment", "分工内容已变化", before.Assignment, after.Assignment)
	cmp("bot", "Bot 版本或配置已变化，需要重新确认", before.Bot, after.Bot)
	cmp("tool", "工具或工具可用性已变化，不会静默切换", before.Tool, after.Tool)
	cmp("cost_source", "费用来源已变化，需要重新确认", before.CostSource, after.CostSource)
	cmp("node", "节点身份、根目录或能力观测已变化", before.Node, after.Node)
	cmp("binding", "绑定路径、修订或仓库观测已变化", before.Binding, after.Binding)
	cmp("baseline", "基线版本已变化", before.Baseline, after.Baseline)
	cmp("target_worktree", "目标工作树已变化", before.Worktree, after.Worktree)
	cmp("materials", "材料版本、授权状态或取舍已变化", before.Materials, after.Materials)
	cmp("sensitive_materials", "敏感材料授权状态已变化", before.Sensitive, after.Sensitive)
	cmp("budget", "上下文预算占用已变化", before.Budget, after.Budget)
	cmp("omissions", "省略清单已变化", before.Omissions, after.Omissions)
	cmp("prerequisites", "前置条件或其依据已变化", before.Prerequisites, after.Prerequisites)
	cmp("blockers", "阻断项已变化", before.Blockers, after.Blockers)
	cmp("resource", "同节点资源占用已变化", before.Resource, after.Resource)
	cmp("same_repo_activity", "同仓活动已变化", before.Activity, after.Activity)
	return out
}

func jsonOf(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	canonical, err := canonicalJSON(raw)
	if err != nil {
		return string(raw)
	}
	return string(canonical)
}

// buildSnapshot freezes the configuration and the manifest of one assembly.
func buildSnapshot(in Input, plan Plan) Snapshot {
	snap := Snapshot{
		ProjectID:          in.ProjectID,
		TaskID:             in.Task.ID,
		AssignmentID:       in.Assignment.ID,
		AssignmentRevision: in.Assignment.Revision,
		TaskRevision:       in.Task.Revision,
		BotID:              in.Bot.ID,
		BotVersionID:       plan.Bot.VersionID,
		RenderedDigest:     plan.RenderedDigest,
		RenderedBytes:      plan.RenderedBytes,
		// The rendered context is content addressed, so where it lives follows
		// from the digest and needs no lookup. Recording it in the manifest
		// keeps the reference under the manifest digest.
		RenderedBlobRef: blob.RefPrefix + plan.RenderedDigest,
	}

	config := map[string]any{
		"task_id":             in.Task.ID,
		"task_revision":       in.Task.Revision,
		"assignment_id":       in.Assignment.ID,
		"assignment_revision": in.Assignment.Revision,
		"bot_id":              in.Bot.ID,
		"bot_version_id":      plan.Bot.VersionID,
		"bot_version_number":  plan.Bot.VersionNumber,
		"bot_content_digest":  plan.Bot.ContentDigest,
		"role":                plan.Bot.Role,
		"scope":               plan.Bot.Scope,
		"tool":                plan.Tool,
		"cost_source":         plan.CostSource,
		"baseline":            plan.Baseline,
		"budget":              plan.Budget,
		// Names only: secrets stay on the node and never enter a snapshot.
		"environment_allow_list": []string{},
		"credential_references":  []string{},
		"rendered_digest":        plan.RenderedDigest,
		"rendered_bytes":         plan.RenderedBytes,
	}
	if plan.Node != nil {
		config["node"] = map[string]any{
			"node_id":      plan.Node.NodeID,
			"display_name": plan.Node.DisplayName,
			"os":           plan.Node.OS,
			"allowed_root": plan.Node.AllowedRoot,
			"identity":     plan.Node.IdentityState,
			"endpoints":    plan.Node.Endpoints,
		}
		if plan.Node.Capability != nil {
			config["capability_snapshot"] = plan.Node.Capability
		}
	}
	if plan.Binding != nil {
		config["binding"] = map[string]any{
			"binding_id":     plan.Binding.BindingID,
			"revision":       plan.Binding.Revision,
			"repo_id":        plan.Binding.RepoID,
			"logical_key":    plan.Binding.LogicalKey,
			"canonical_path": plan.Binding.CanonicalPath,
			"path_key":       plan.Binding.PathKey,
		}
	}
	if plan.Worktree != nil {
		config["target_worktree"] = plan.Worktree
	}
	snap.ConfigJSON = SnapshotJSON(config)

	manifestMaterials := make([]map[string]any, 0, len(plan.Materials))
	for i, m := range plan.Materials {
		manifestMaterials = append(manifestMaterials, map[string]any{
			"ordinal":         i + 1,
			"material_id":     m.MaterialID,
			"name":            m.Name,
			"revision":        m.Revision,
			"source_ref":      m.SourceRef,
			"content_digest":  m.ContentDigest,
			"byte_size":       m.ByteSize,
			"rendered_bytes":  m.RenderedBytes,
			"required":        m.Required,
			"sensitivity":     m.Sensitivity,
			"authorized":      m.Authorized,
			"included":        m.Included,
			"omission_reason": m.OmissionReason,
		})
	}
	manifest := map[string]any{
		"materials":         manifestMaterials,
		"omissions":         plan.Omissions,
		"acceptance":        plan.Task.Items,
		"prerequisites":     plan.Prerequisites,
		"blockers":          plan.Blockers,
		"verdict":           plan.Verdict,
		"rendered_digest":   plan.RenderedDigest,
		"rendered_bytes":    plan.RenderedBytes,
		"rendered_blob_ref": snap.RenderedBlobRef,
	}
	snap.ManifestJSON = SnapshotJSON(manifest)
	snap.BudgetJSON = SnapshotJSON(plan.Budget)
	snap.OmissionsJSON = SnapshotJSON(plan.Omissions)

	// Rows for context_materials, in the same order the manifest lists them.
	for i, m := range plan.Materials {
		row := ContextMaterial{
			Ordinal:          i + 1,
			SourceRef:        m.SourceRef,
			SourceRevision:   m.Revision,
			MaterialID:       m.MaterialID,
			MaterialRevision: m.Revision,
			ContentDigest:    m.ContentDigest,
			ByteSize:         m.ByteSize,
			RenderedBytes:    m.RenderedBytes,
			Required:         m.Required,
			Sensitivity:      m.Sensitivity,
			Authorized:       m.Authorized,
			Included:         m.Included,
			OmissionReason:   m.OmissionReason,
		}
		for _, in2 := range in.Materials {
			if in2.MaterialID == m.MaterialID && in2.Revision == m.Revision {
				row.BlobRef = in2.BlobRef
				break
			}
		}
		snap.Materials = append(snap.Materials, row)
	}
	return snap
}

// PrerequisiteEvaluation is the out-come of checking one prerequisite, ready to
// be shown and to become a blocker.
type PrerequisiteEvaluation struct {
	Satisfied bool
	Reason    string
	Evidence  string
	Source    string
}

// CyclePath returns the assignments in the dependency cycle that `target` is
// part of, starting and ending at target. An empty result means target is not
// in a cycle.
//
// It exists separately from the write path so the same check runs when a
// prerequisite is created (and is rejected) and when a pre-existing graph is
// examined by a preflight (§5 "建议保存时拒绝自依赖及循环依赖").
func CyclePath(target string, edges map[string][]string) []string {
	var path []string
	seen := map[string]bool{}
	var walk func(current string) bool
	walk = func(current string) bool {
		for _, next := range edges[current] {
			if next == target {
				path = append(path, current, target)
				return true
			}
			if seen[next] {
				continue
			}
			seen[next] = true
			path = append(path, current)
			if walk(next) {
				return true
			}
			path = path[:len(path)-1]
		}
		return false
	}
	if walk(target) {
		return path
	}
	return nil
}

// String renders a change list for an audit summary.
func DiffSummary(changes []Change) string {
	if len(changes) == 0 {
		return "无变化"
	}
	fields := make([]string, 0, len(changes))
	for _, c := range changes {
		fields = append(fields, c.Field)
	}
	return strconv.Itoa(len(changes)) + " 项变化: " + strings.Join(fields, ", ")
}
