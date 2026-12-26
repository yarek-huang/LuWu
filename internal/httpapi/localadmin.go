package httpapi

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"net/http"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/operatorauth"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// LocalAdminHeader carries the shared secret of the loopback administration
// channel: the local CLI reads it from <data dir>/.luwu.admin and presents it.
// It is not a browser credential — the channel needs no cookie, no Origin and
// no CSRF, because only a process that can read the 0600 file can call it.
const LocalAdminHeader = "X-LuWu-Local-Admin"

// LocalAdminHooks are the control level operations the loopback administration
// channel exposes. They are wired in by internal/app/control; a bare
// httpapi.New leaves them zero and the channel answers 503.
type LocalAdminHooks struct {
	// IssueBootstrap mints a short lived single use bootstrap credential and
	// returns its plain value and expiry. Any unused bootstrap credential is
	// retired first.
	IssueBootstrap func(ctx context.Context) (plain string, expiresAt int64, err error)
	// RevokeAll ends every browser session, ticket and pairing credential,
	// retires unused bootstrap credentials, rotates the session key (on disk
	// and in memory) and returns how many sessions were revoked. The request id
	// is passed so the audit record carries it.
	RevokeAll func(ctx context.Context, requestID string) (revokedSessions int64, err error)
}

// localAdminAllowed checks the shared secret in constant time. An unconfigured
// secret (empty) refuses everything: the channel simply does not exist then.
func (s *Server) localAdminAllowed(r *http.Request) bool {
	secret := s.deps.LocalAdminSecret
	if secret == "" {
		return false
	}
	got := r.Header.Get(LocalAdminHeader)
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1
}

func localAdminRejected() *apiError {
	return newError(http.StatusUnauthorized, CodeLocalAdminRejected, "本机管理通道校验失败")
}

func localAdminNotWired() *apiError {
	return newError(http.StatusServiceUnavailable, CodeInternal, "本机管理通道未接线").retryable(false)
}

// handleLocalAdminBootstrap issues a fresh one time bootstrap credential on
// demand, so an operator whose printed credential expired no longer has to
// restart the service (which used to be the only way to get a new one).
func (s *Server) handleLocalAdminBootstrap(w http.ResponseWriter, r *http.Request) {
	if !s.localAdminAllowed(r) {
		writeError(w, r, localAdminRejected())
		return
	}
	if s.deps.LocalAdmin.IssueBootstrap == nil {
		writeError(w, r, localAdminNotWired())
		return
	}
	ctx := r.Context()
	plain, expiresAt, err := s.deps.LocalAdmin.IssueBootstrap(ctx)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	// The credential is in the answer, never in the audit summary.
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			Action:    audit.ActionSessionBootstrapIssue,
			Result:    audit.ResultOK,
			Summary:   "本机管理通道签发一次性引导凭据",
		}, s.nowMS())
	}); err != nil {
		s.deps.Logger.Warn("audit_write_failed", "request_id", requestID(r))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"token": plain, "expires_at": expiresAt},
	}, false)
}

// handleLocalAdminRevokeAll revokes every session and rotates the session key.
// It is the emergency brake for a leaked cookie or a lost laptop.
func (s *Server) handleLocalAdminRevokeAll(w http.ResponseWriter, r *http.Request) {
	if !s.localAdminAllowed(r) {
		writeError(w, r, localAdminRejected())
		return
	}
	if s.deps.LocalAdmin.RevokeAll == nil {
		writeError(w, r, localAdminNotWired())
		return
	}
	revoked, err := s.deps.LocalAdmin.RevokeAll(r.Context(), requestID(r))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"revoked_sessions": revoked},
	}, false)
}

// localAdminPasswordRequest is the body of POST /api/v1/local-admin/password.
type localAdminPasswordRequest struct {
	Action   string `json:"action"`
	Password string `json:"password"`
}

// handleLocalAdminPassword sets or clears the administrator password from the
// server itself, without the current password: this is the recovery path for
// an operator who forgot it. Only a process that can read the 0600 admin file
// in the data directory can call it.
func (s *Server) handleLocalAdminPassword(w http.ResponseWriter, r *http.Request) {
	if !s.localAdminAllowed(r) {
		writeError(w, r, localAdminRejected())
		return
	}
	ctx := r.Context()
	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	if inst.Mode == sqlite.ModeRecovery {
		writeError(w, r, newError(http.StatusForbidden, CodeRecoveryReadOnly,
			"恢复只读模式不允许修改登录口令"))
		return
	}
	var req localAdminPasswordRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	now := s.nowMS()
	switch req.Action {
	case "set":
		if err := operatorauth.ValidatePassword(req.Password); err != nil {
			writeError(w, r, invalidNewPassword())
			return
		}
		iterations := s.deps.PasswordIterations
		salt, hash, err := operatorauth.Hash(req.Password, iterations)
		if err != nil {
			writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法派生口令哈希"))
			return
		}
		err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if err := s.deps.Store.UpsertOperatorPassword(ctx, tx, sqlite.OperatorPassword{
				InstallationID: inst.ID,
				Algorithm:      operatorauth.Algorithm,
				Iterations:     iterations,
				Salt:           salt,
				Hash:           hash,
				CreatedAt:      now,
				UpdatedAt:      now,
			}); err != nil {
				return err
			}
			return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r),
				ObjectID:  inst.ID,
				Action:    audit.ActionSessionPasswordSet,
				Result:    audit.ResultOK,
				Summary:   "本机管理通道设置管理员登录口令",
			}, now)
		})
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		s.passwordLimiter.succeed()
		s.writeResult(w, r, result{
			status: http.StatusOK,
			data:   map[string]any{"password_enabled": true, "updated_at": now},
		}, false)
	case "clear":
		err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := s.deps.Store.DeleteOperatorPassword(ctx, tx, inst.ID); err != nil {
				return err
			}
			return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r),
				ObjectID:  inst.ID,
				Action:    audit.ActionSessionPasswordClear,
				Result:    audit.ResultOK,
				Summary:   "本机管理通道清除管理员登录口令",
			}, now)
		})
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		s.passwordLimiter.succeed()
		s.writeResult(w, r, result{
			status: http.StatusOK,
			data:   map[string]any{"password_enabled": false},
		}, false)
	default:
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"action 必须是 set 或 clear"))
	}
}
