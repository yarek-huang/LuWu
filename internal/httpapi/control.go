package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// healthView is the unauthenticated health report. It never contains a
// credential and never contains business data.
type healthView struct {
	Status         string `json:"status"`
	Mode           string `json:"mode"`
	ReadOnly       bool   `json:"read_only"`
	InstallationID string `json:"installation_id"`
	SchemaVersion  int    `json:"schema_version"`
	Version        string `json:"version"`
	StoreBusy      bool   `json:"store_busy"`
	StorageFault   bool   `json:"storage_fault"`
}

// handleHealth reports service state without requiring a session.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			writeError(w, r, newError(http.StatusServiceUnavailable, CodeInternal, "尚未初始化"))
			return
		}
		writeError(w, r, storeError(err))
		return
	}
	version, err := s.deps.Store.SchemaVersion(ctx)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	fault := s.deps.Store.Fault()
	view := healthView{
		Status:         "ok",
		Mode:           string(inst.Mode),
		ReadOnly:       inst.Mode == sqlite.ModeRecovery,
		InstallationID: inst.ID,
		SchemaVersion:  version,
		Version:        s.deps.Version,
		StorageFault:   fault != nil,
	}
	if fault != nil {
		view.Status = "degraded"
	}
	status := http.StatusOK
	if fault != nil {
		status = http.StatusServiceUnavailable
	}
	s.writeResult(w, r, result{status: status, data: view}, false)
}

type activationRequest struct {
	Confirm bool   `json:"confirm"`
	Reason  string `json:"reason"`
}

// handleActivate leaves recovery mode. It is the only write allowed while the
// installation is read-only, and it demands an explicit confirmation plus a
// reason, which is recorded in the audit trail (§11.3 step 5).
func (s *Server) handleActivate(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	var req activationRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	reason := strings.TrimSpace(req.Reason)

	s.runIdempotent(w, r, sc, idemRequest{operation: "installation.activate"}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		inst, err := s.deps.Store.Installation(ctx, tx)
		if err != nil {
			return result{}, err
		}
		if inst.Mode != sqlite.ModeRecovery {
			return result{}, newError(http.StatusConflict, CodeNotInRecovery,
				"当前安装已处于可写模式").with("mode", string(inst.Mode))
		}
		if !req.Confirm {
			return result{}, newError(http.StatusUnprocessableEntity, CodeConfirmationRequired,
				"需要显式确认才能退出恢复只读模式")
		}
		if reason == "" {
			return result{}, newError(http.StatusUnprocessableEntity, CodeConfirmationRequired,
				"需要填写确认依据").with("field", "reason")
		}
		now := s.nowMS()
		if err := s.deps.Store.ActivateInstallation(ctx, tx, now); err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return result{}, newError(http.StatusConflict, CodeNotInRecovery, "当前安装不在恢复模式")
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  inst.ID,
			Action:    audit.ActionActivated,
			Result:    audit.ResultOK,
			Summary:   "用户确认退出恢复只读模式：" + reason,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "installation.activated", inst.ID,
			map[string]any{"installation_id": inst.ID, "mode": string(sqlite.ModeActive)}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusOK,
			data: map[string]any{
				"installation_id": inst.ID,
				"mode":            string(sqlite.ModeActive),
				"read_only":       false,
				"activated_at":    now,
			},
		}, nil
	})
}
