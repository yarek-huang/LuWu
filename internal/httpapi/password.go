package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/operatorauth"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// DefaultPBKDF2Iterations is the cost of a newly derived administrator
// password hash. Tests lower it through Deps.PasswordIterations; production
// never does.
const DefaultPBKDF2Iterations = operatorauth.DefaultIterations

// passwordLimiter bounds how fast an administrator password can be guessed.
// It lives in memory: one process serves one installation, and a restart
// clearing the window is fine because the service is only reachable on
// loopback (and a restart is something only the operator can do).
const (
	maxPasswordFailures = 5
	passwordCooldown    = 60 * time.Second
)

// passwordLimiter is a small fixed-window throttle driven by the server clock
// (Deps.Now), so a test can step through the cooldown deterministically.
type passwordLimiter struct {
	mu            sync.Mutex
	failures      int
	cooldownUntil time.Time
}

// check reports whether a password attempt may run now. When it may not, the
// second result is how long the caller should wait.
func (l *passwordLimiter) check(now time.Time) (int64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failures >= maxPasswordFailures {
		if now.Before(l.cooldownUntil) {
			remaining := l.cooldownUntil.Sub(now).Milliseconds()
			if remaining < 1 {
				remaining = 1
			}
			return remaining, false
		}
		// The cooldown has passed: a fresh window starts.
		l.failures = 0
		l.cooldownUntil = time.Time{}
	}
	return 0, true
}

// fail records one failed attempt; the fifth in a window opens the cooldown.
func (l *passwordLimiter) fail(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures++
	if l.failures >= maxPasswordFailures {
		l.cooldownUntil = now.Add(passwordCooldown)
	}
}

// succeed clears the window: a correct password ends the streak.
func (l *passwordLimiter) succeed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures = 0
	l.cooldownUntil = time.Time{}
}

// rateLimitedError is the 429 answer of the password entry. It is retryable and
// says how long to wait, so the page can show a countdown.
func rateLimitedError(retryAfterMS int64) *apiError {
	return newError(http.StatusTooManyRequests, CodeRateLimited,
		"口令尝试过于频繁，请稍后再试或使用一次性引导凭据").
		retryable(true).with("retry_after_ms", retryAfterMS)
}

// sessionMethodsView tells an unauthenticated page which way in exists.
type sessionMethodsView struct {
	PasswordEnabled bool   `json:"password_enabled"`
	Mode            string `json:"mode"`
	ReadOnly        bool   `json:"read_only"`
}

// handleSessionMethods answers what the login screen may offer. It is
// deliberately unauthenticated (the page needs it before it has a session) and
// reveals nothing but whether a password exists and whether the copy is a
// read-only recovery copy.
func (s *Server) handleSessionMethods(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: sessionMethodsView{
			PasswordEnabled: s.passwordEnabled(ctx, inst),
			Mode:            string(inst.Mode),
			ReadOnly:        inst.Mode == sqlite.ModeRecovery,
		},
	}, false)
}

// passwordLoginRequest is the body of POST /api/v1/session/password.
type passwordLoginRequest struct {
	Password string `json:"password"`
}

// handlePasswordLogin exchanges the administrator password for a session. It
// is the second family of credentials that opens a session besides the printed
// bootstrap credential, and it is throttled so a guessed password cannot be
// walked through the space in minutes. A throttled request never blocks the
// bootstrap endpoint: the printed credential stays the way back in.
func (s *Server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req passwordLoginRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	nowT := s.deps.Now()
	if retryMS, ok := s.passwordLimiter.check(nowT); !ok {
		writeError(w, r, rateLimitedError(retryMS))
		return
	}
	now := nowT.UTC().UnixMilli()
	ctx := r.Context()

	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	record, recordErr := s.deps.Store.GetOperatorPassword(ctx, s.deps.Store.Read(), inst.ID)
	if recordErr != nil && !errors.Is(recordErr, sqlite.ErrNotFound) {
		writeError(w, r, storeError(recordErr))
		return
	}
	if recordErr != nil {
		record = nil
	}

	rejected := newError(http.StatusUnauthorized, CodePasswordRejected, "登录口令无效或未启用")
	if inst.Mode == sqlite.ModeRecovery || record == nil || req.Password == "" ||
		!operatorauth.Verify(req.Password, record.Iterations, record.Salt, record.Hash) {
		s.passwordLimiter.fail(nowT)
		s.auditPasswordFailure(r, "口令登录被拒绝")
		writeError(w, r, rejected)
		return
	}

	plainSession, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成会话"))
		return
	}
	csrfPlain, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成 CSRF 令牌"))
		return
	}
	sessionID := uuid.NewString()
	expiresAt := now + s.deps.SessionTTL.Milliseconds()
	sessionDigest := s.sessionDigest(plainSession)

	var identity sqlite.Identity
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		identity, err = s.deps.Store.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return err
		}
		if err := s.deps.Store.InsertSession(ctx, tx, sqlite.Session{
			ID:             sessionID,
			InstallationID: inst.ID,
			ActorID:        identity.Actor.ID,
			TokenHash:      sessionDigest,
			CSRFToken:      csrfPlain,
			CreatedAt:      now,
			LastSeenAt:     now,
			ExpiresAt:      expiresAt,
		}); err != nil {
			return err
		}
		// 首次登录前有效: the credential printed while nobody was logged in
		// closes behind this first session.
		if _, err := s.deps.Store.ExpireFirstSessionBootstrapTokens(ctx, tx, now); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   identity.Actor.ID,
			Action:    audit.ActionSessionPasswordLogin,
			Result:    audit.ResultOK,
			Summary:   "浏览器会话已通过管理员口令创建",
		}, now)
	})
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}

	s.passwordLimiter.succeed()
	state(r).actorID = identity.Actor.ID
	s.setSessionCookie(w, plainSession, expiresAt)
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: sessionView{
			SessionID:       sessionID,
			ActorID:         identity.Actor.ID,
			WorkspaceID:     identity.Workspace.ID,
			InstallationID:  inst.ID,
			CSRFToken:       csrfPlain,
			ExpiresAt:       expiresAt,
			Mode:            string(inst.Mode),
			ReadOnly:        inst.Mode == sqlite.ModeRecovery,
			PasswordEnabled: true,
		},
	}, false)
}

// passwordSetRequest is the body of PUT /api/v1/session/password.
type passwordSetRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// invalidNewPassword is the one answer a new password that breaks the length
// rule gets, wherever it is set from.
func invalidNewPassword() *apiError {
	return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
		"新口令长度需在 10 到 256 个字符之间")
}

// handlePasswordSet sets or replaces the administrator password. It requires a
// logged in session (guard: session, Origin, CSRF); replacing an existing
// password additionally requires the current one, through the same throttle as
// the login endpoint.
func (s *Server) handlePasswordSet(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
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

	var req passwordSetRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if err := operatorauth.ValidatePassword(req.NewPassword); err != nil {
		writeError(w, r, invalidNewPassword())
		return
	}

	nowT := s.deps.Now()
	now := nowT.UTC().UnixMilli()

	existing, err := s.deps.Store.GetOperatorPassword(ctx, s.deps.Store.Read(), inst.ID)
	if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
		writeError(w, r, storeError(err))
		return
	}
	if existing != nil {
		if retryMS, ok := s.passwordLimiter.check(nowT); !ok {
			writeError(w, r, rateLimitedError(retryMS))
			return
		}
		if req.CurrentPassword == "" ||
			!operatorauth.Verify(req.CurrentPassword, existing.Iterations, existing.Salt, existing.Hash) {
			s.passwordLimiter.fail(nowT)
			s.auditPasswordFailure(r, "更换口令时当前口令不正确")
			writeError(w, r, newError(http.StatusUnauthorized, CodePasswordRejected, "当前口令不正确"))
			return
		}
	}

	iterations := s.deps.PasswordIterations
	salt, hash, err := operatorauth.Hash(req.NewPassword, iterations)
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法派生口令哈希"))
		return
	}
	record := sqlite.OperatorPassword{
		InstallationID: inst.ID,
		Algorithm:      operatorauth.Algorithm,
		Iterations:     iterations,
		Salt:           salt,
		Hash:           hash,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.deps.Store.UpsertOperatorPassword(ctx, tx, record); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  inst.ID,
			Action:    audit.ActionSessionPasswordSet,
			Result:    audit.ResultOK,
			Summary:   "已设置管理员登录口令",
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
}

// passwordClearRequest is the body of POST /api/v1/session/password/clear.
type passwordClearRequest struct {
	CurrentPassword string `json:"current_password"`
}

// handlePasswordClear removes the administrator password. The current one must
// be presented: a stolen session cookie alone must not be able to take the
// password away and replace it.
func (s *Server) handlePasswordClear(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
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

	var req passwordClearRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	nowT := s.deps.Now()
	now := nowT.UTC().UnixMilli()

	existing, err := s.deps.Store.GetOperatorPassword(ctx, s.deps.Store.Read(), inst.ID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			writeError(w, r, newError(http.StatusUnauthorized, CodePasswordRejected, "尚未设置登录口令"))
			return
		}
		writeError(w, r, storeError(err))
		return
	}
	if retryMS, ok := s.passwordLimiter.check(nowT); !ok {
		writeError(w, r, rateLimitedError(retryMS))
		return
	}
	if req.CurrentPassword == "" ||
		!operatorauth.Verify(req.CurrentPassword, existing.Iterations, existing.Salt, existing.Hash) {
		s.passwordLimiter.fail(nowT)
		s.auditPasswordFailure(r, "清除口令时当前口令不正确")
		writeError(w, r, newError(http.StatusUnauthorized, CodePasswordRejected, "当前口令不正确"))
		return
	}

	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := s.deps.Store.DeleteOperatorPassword(ctx, tx, inst.ID); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  inst.ID,
			Action:    audit.ActionSessionPasswordClear,
			Result:    audit.ResultOK,
			Summary:   "已清除管理员登录口令",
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
}

// auditPasswordFailure records one refused password attempt. The summary names
// what was refused, never the password or a byte of its hash, and a failure to
// write the record must not change the answer the caller gets.
func (s *Server) auditPasswordFailure(r *http.Request, summary string) {
	now := s.nowMS()
	err := s.deps.Store.WriteTx(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   state(r).actorID,
			Action:    audit.ActionSessionPasswordFailed,
			Result:    audit.ResultDenied,
			Summary:   summary,
		}, now)
	})
	if err != nil {
		s.deps.Logger.Warn("audit_write_failed", "request_id", requestID(r))
	}
}
