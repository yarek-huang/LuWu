package httpapi

// 可用性检查的读模型（#96）：GET /tasks/{id}/acceptance-review 的顶层
// availability_checks 与 POST /deliveries/{d}/availability-checks、
// POST /candidates/{c}/availability-checks 的回执是同一个形状。
//
// 只有节点观测到 available 才证明“这个版本在某节点上拿得到”：客户端自报
// （client_report / client_claim）永远不证明可用性。

import (
	"context"
	"database/sql"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// availabilityCheckView 是一次可用性检查的对外视图（#97 的 AvailabilityCheckView）。
type availabilityCheckView struct {
	ID              string `json:"id"`
	DeliveryID      string `json:"delivery_id,omitempty"`
	CandidateID     string `json:"candidate_id,omitempty"`
	TargetNodeID    string `json:"target_node_id"`
	CommitAlgorithm string `json:"commit_algorithm"`
	CommitOID       string `json:"commit_oid"`
	Method          string `json:"method"`
	Result          string `json:"result"`
	Source          string `json:"source"`
	CheckedAt       int64  `json:"checked_at"`
	// ProvesAvailability 只有节点观测且结果为 available 时为真。
	ProvesAvailability bool `json:"proves_availability"`
}

// viewOfAvailabilityCheck 把一条存储的检查渲染成视图。
func viewOfAvailabilityCheck(c sqlite.AvailabilityCheck) availabilityCheckView {
	view := availabilityCheckView{
		ID: c.ID, TargetNodeID: c.TargetNodeID, CommitAlgorithm: c.CommitAlgorithm,
		CommitOID: c.CommitOID, Method: c.Method, Result: c.Result, Source: c.Source,
		CheckedAt:          c.CheckedAt,
		ProvesAvailability: c.Source == sqlite.SourceNodeObserved && c.Result == sqlite.AvailabilityAvailable,
	}
	if c.DeliveryID != nil {
		view.DeliveryID = *c.DeliveryID
	}
	if c.CandidateID != nil {
		view.CandidateID = *c.CandidateID
	}
	return view
}

// availabilityChecksOfTask 列出属于这条任务的可用性检查：挂在任务下某个交付或
// 某个候选上的都算，最新的在前。没有记录时返回空数组而不是 nil。
func (s *Server) availabilityChecksOfTask(ctx context.Context, q sqlite.Querier, taskID string) ([]availabilityCheckView, *apiError) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, delivery_id, candidate_id, target_node_id, commit_algorithm, commit_oid,
		        method, result, source, checked_at
		   FROM availability_checks
		  WHERE delivery_id IN (SELECT id FROM deliveries WHERE task_id = ?)
		     OR candidate_id IN (SELECT id FROM repo_candidates WHERE task_id = ?)
		  ORDER BY checked_at DESC, rowid DESC`, taskID, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	defer rows.Close()
	out := []availabilityCheckView{}
	for rows.Next() {
		var (
			c                   sqlite.AvailabilityCheck
			delivery, candidate sql.NullString
		)
		if err := rows.Scan(&c.ID, &delivery, &candidate, &c.TargetNodeID, &c.CommitAlgorithm,
			&c.CommitOID, &c.Method, &c.Result, &c.Source, &c.CheckedAt); err != nil {
			return nil, storeError(err)
		}
		if delivery.Valid {
			v := delivery.String
			c.DeliveryID = &v
		}
		if candidate.Valid {
			v := candidate.String
			c.CandidateID = &v
		}
		out = append(out, viewOfAvailabilityCheck(c))
	}
	if err := rows.Err(); err != nil {
		return nil, storeError(err)
	}
	return out, nil
}
