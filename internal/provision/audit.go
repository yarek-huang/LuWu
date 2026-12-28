package provision

import (
	"context"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Audit outcomes, named so a call site reads as what it is.
const (
	auditOK     = audit.ResultOK
	auditFailed = audit.ResultFailed
	auditDenied = audit.ResultDenied
)

// auditRecord is one sanitized audit row this service writes. The summary is
// redacted before it is stored, so a stanza of git output or a node's answer
// can never carry a credential into the audit trail.
type auditRecord struct {
	objectID  string
	actorID   string
	requestID string
	action    string
	result    string
	summary   string
}

// audit appends one record through the control service's store.
func (s *Service) audit(ctx context.Context, q sqlite.Querier, rec auditRecord) error {
	return s.store.AppendAudit(ctx, q, audit.Event{
		RequestID: rec.requestID,
		ActorID:   rec.actorID,
		ObjectID:  rec.objectID,
		Action:    rec.action,
		Result:    rec.result,
		Summary:   redactDetail(rec.summary),
	}, s.nowMS())
}

// redactDetail cleans one sentence before it is stored as evidence: credential
// shaped values are removed and the length is bounded.
func redactDetail(text string) string { return audit.Redact(text) }
