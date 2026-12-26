package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// tokenBytes is the entropy of every credential the service issues.
const tokenBytes = 32

// newToken returns a random credential. It is handed to the browser or the
// local terminal once; what is stored is a digest, never the value (see
// sessionDigest and ticketDigest).
func newToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// hashCode is the unkeyed digest of a bootstrap credential. Bootstrap
// credentials keep a plain SHA-256 on purpose: a printed credential that has
// not been used yet stays valid for its whole TTL, including across a restart,
// which is exactly how the operator gets back in when a restart invalidated
// the browser sessions (see instanceKey).
func hashCode(plain string) []byte {
	sum := sha256.Sum256([]byte(plain))
	return sum[:]
}

// sessionContext is the authenticated caller of a request.
type sessionContext struct {
	session sqlite.Session
	actorID string
}

type sessionKey struct{}

func sessionFrom(ctx context.Context) *sessionContext {
	if sc, ok := ctx.Value(sessionKey{}).(*sessionContext); ok {
		return sc
	}
	return nil
}

// touchThreshold throttles last_seen_at updates so a read does not turn into a
// write on every request.
const touchThresholdMS = 60_000

// resolveSession turns the session cookie into an authenticated session, or an
// API error. Revoked, unknown, expired, idle and foreign-installation sessions
// are all refused here.
func (s *Server) resolveSession(r *http.Request) (*sessionContext, *apiError) {
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		return nil, newError(http.StatusUnauthorized, CodeUnauthenticated, "缺少会话 Cookie")
	}
	sess, err := s.deps.Store.SessionByTokenHash(r.Context(), s.deps.Store.Read(), s.sessionDigest(cookie.Value))
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return nil, newError(http.StatusUnauthorized, CodeSessionInvalid, "会话无效")
		}
		return nil, storeError(err)
	}
	if sess.RevokedAt != nil {
		return nil, newError(http.StatusUnauthorized, CodeSessionInvalid, "会话已失效")
	}
	now := s.nowMS()
	if now >= sess.ExpiresAt {
		return nil, newError(http.StatusUnauthorized, CodeSessionExpired, "会话已过期")
	}
	if s.deps.IdleTTL > 0 && now-sess.LastSeenAt >= s.deps.IdleTTL.Milliseconds() {
		return nil, newError(http.StatusUnauthorized, CodeSessionExpired, "会话因空闲过久而失效")
	}
	inst, err := s.deps.Store.Installation(r.Context(), s.deps.Store.Read())
	if err != nil {
		return nil, storeError(err)
	}
	if inst.ID != sess.InstallationID {
		// A session issued by a previous installation is never valid, even if
		// restoring somehow failed to revoke it.
		return nil, newError(http.StatusUnauthorized, CodeSessionInvalid, "会话不属于当前安装")
	}

	if now-sess.LastSeenAt >= touchThresholdMS {
		seenAt := now
		sessionID := sess.ID
		if err := s.deps.Store.WriteTx(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return s.deps.Store.TouchSession(ctx, tx, sessionID, seenAt)
		}); err != nil {
			// Losing a last_seen update must never fail the request.
			s.deps.Logger.Warn("session_touch_failed", "request_id", requestID(r))
		}
		sess.LastSeenAt = now
	}
	state(r).actorID = sess.ActorID
	return &sessionContext{session: *sess, actorID: sess.ActorID}, nil
}

// requireSession authenticates a request and stores the session in the context.
func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) (*http.Request, *sessionContext, bool) {
	sc, apiErr := s.resolveSession(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, false
	}
	ctx := context.WithValue(r.Context(), sessionKey{}, sc)
	return r.WithContext(ctx), sc, true
}

// checkCSRF compares the CSRF header with the token bound to the session.
func (s *Server) checkCSRF(r *http.Request, sc *sessionContext) *apiError {
	got := r.Header.Get(CSRFHeader)
	if got == "" {
		return newError(http.StatusForbidden, CodeCSRFRequired, "缺少 CSRF 令牌")
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(sc.session.CSRFToken)) != 1 {
		return newError(http.StatusForbidden, CodeCSRFInvalid, "CSRF 令牌不匹配")
	}
	return nil
}

// guard is the standard admission chain for a state changing request:
// authenticate, then Origin, then CSRF. Scope checks happen inside the write
// transaction, before the idempotency lookup (§4.1 ordering).
func (s *Server) guard(w http.ResponseWriter, r *http.Request) (*http.Request, *sessionContext, bool) {
	r, sc, ok := s.requireSession(w, r)
	if !ok {
		return r, nil, false
	}
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, false
	}
	if apiErr := s.checkCSRF(r, sc); apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, false
	}
	return r, sc, true
}

// sessionView is the body of a session response.
type sessionView struct {
	SessionID       string `json:"session_id"`
	ActorID         string `json:"actor_id"`
	WorkspaceID     string `json:"workspace_id"`
	InstallationID  string `json:"installation_id"`
	CSRFToken       string `json:"csrf_token"`
	ExpiresAt       int64  `json:"expires_at"`
	Mode            string `json:"mode"`
	ReadOnly        bool   `json:"read_only"`
	PasswordEnabled bool   `json:"password_enabled"`
}

// passwordEnabled reports whether the current installation has a usable
// administrator password. A recovery read-only copy never does, even if the
// row survived the restore: it must not become a way into a copy that is only
// meant to be inspected.
func (s *Server) passwordEnabled(ctx context.Context, inst *sqlite.Installation) bool {
	if inst == nil || inst.Mode == sqlite.ModeRecovery {
		return false
	}
	if _, err := s.deps.Store.GetOperatorPassword(ctx, s.deps.Store.Read(), inst.ID); err != nil {
		return false
	}
	return true
}

// bootstrapRequest exchanges the printed credential for a session.
type bootstrapRequest struct {
	Token string `json:"token"`
}

// handleBootstrap exchanges a single use credential for an
// HttpOnly/SameSite=Strict session cookie plus a CSRF token.
//
// Two credential families open a session, and both are exchanged here, in the
// request body:
//
//   - the bootstrap credential the control service printed to the trusted
//     terminal at startup (or at restore). It belongs to the installation and
//     survives a restart;
//   - the pairing credential a logged in end issued for another end (a second
//     browser, the desktop shell). It belongs to the issuing session and dies
//     with it.
//
// Neither is ever accepted from a URL: a credential in a query string ends up
// in a history, a referrer and a proxy log, so the body is the only carrier.
// A refused pairing credential reads exactly like a refused bootstrap one.
func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req bootstrapRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if req.Token == "" {
		writeError(w, r, newError(http.StatusUnauthorized, CodeBootstrapTokenRejected,
			"引导凭据无效、已使用或已过期"))
		return
	}

	ctx := r.Context()
	now := s.nowMS()
	rejected := newError(http.StatusUnauthorized, CodeBootstrapTokenRejected,
		"引导凭据无效、已使用或已过期")

	token, err := s.deps.Store.BootstrapTokenByHash(ctx, s.deps.Store.Read(), hashCode(req.Token))
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			// Not a printed bootstrap credential. It may be a pairing
			// credential from another end; that family has its own table and
			// its own (shorter, session bound) lifetime.
			view, cookie, cookieExpiresAt, apiErr := s.redeemPairingCredential(r, req.Token)
			if apiErr != nil {
				writeError(w, r, apiErr)
				return
			}
			s.setSessionCookie(w, cookie, cookieExpiresAt)
			s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
			return
		}
		writeError(w, r, storeError(err))
		return
	}
	if token.UsedAt != nil || now >= token.ExpiresAt {
		writeError(w, r, rejected)
		return
	}

	plainSession, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成会话"))
		return
	}
	sessionDigest := s.sessionDigest(plainSession)
	csrfPlain, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成 CSRF 令牌"))
		return
	}

	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}

	sessionID := uuid.NewString()
	expiresAt := now + s.deps.SessionTTL.Milliseconds()
	var identity sqlite.Identity

	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		consumed, err := s.deps.Store.ConsumeBootstrapToken(ctx, tx, token.ID, now, sessionID)
		if err != nil {
			return err
		}
		if !consumed {
			return errBootstrapRejected
		}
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
		// 首次登录前有效: the credential that stayed open while nobody was
		// logged in closes behind the first session, in the same transaction.
		if _, err := s.deps.Store.ExpireFirstSessionBootstrapTokens(ctx, tx, now); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   identity.Actor.ID,
			Action:    audit.ActionSessionBootstrap,
			Result:    audit.ResultOK,
			Summary:   "浏览器会话已通过一次性引导凭据创建",
		}, now)
	})
	if err != nil {
		if errors.Is(err, errBootstrapRejected) {
			writeError(w, r, rejected)
			return
		}
		writeError(w, r, storeError(err))
		return
	}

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
			PasswordEnabled: s.passwordEnabled(ctx, inst),
		},
	}, false)
}

// errBootstrapRejected is the internal signal for a credential that lost the
// single use race.
var errBootstrapRejected = errors.New("httpapi: bootstrap credential already used")

func (s *Server) setSessionCookie(w http.ResponseWriter, value string, expiresAtMS int64) {
	expires := time.UnixMilli(expiresAtMS).UTC()
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		// SameSite=Strict: a cross site page cannot even send the cookie.
		SameSite: http.SameSiteStrictMode,
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// handleSessionInfo returns the current session, including the CSRF token the
// page needs after a reload. The cookie stays HttpOnly, so the token is the
// only credential the script ever sees.
func (s *Server) handleSessionInfo(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	inst, err := s.deps.Store.Installation(r.Context(), s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	identity, err := s.deps.Store.EnsurePersonalIdentity(r.Context(), s.deps.Store.Read(), s.nowMS())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: sessionView{
			SessionID:       sc.session.ID,
			ActorID:         sc.session.ActorID,
			WorkspaceID:     identity.Workspace.ID,
			InstallationID:  inst.ID,
			CSRFToken:       sc.session.CSRFToken,
			ExpiresAt:       sc.session.ExpiresAt,
			Mode:            string(inst.Mode),
			ReadOnly:        inst.Mode == sqlite.ModeRecovery,
			PasswordEnabled: s.passwordEnabled(r.Context(), inst),
		},
	}, false)
}

// handleSessionRotate replaces the cookie and the CSRF token, invalidating the
// previous session so a leaked old cookie stops working.
func (s *Server) handleSessionRotate(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	now := s.nowMS()

	plainSession, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成会话"))
		return
	}
	sessionDigest := s.sessionDigest(plainSession)
	csrfPlain, err := newToken()
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "无法生成 CSRF 令牌"))
		return
	}

	newID := uuid.NewString()
	expiresAt := now + s.deps.SessionTTL.Milliseconds()
	oldID := sc.session.ID

	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := s.deps.Store.RevokeSession(ctx, tx, oldID, now, "rotated"); err != nil {
			return err
		}
		if _, err := s.deps.Store.RevokeSessionTickets(ctx, tx, oldID, now); err != nil {
			return err
		}
		// A credential issued by the previous session dies with it, in the
		// same transaction, so a rotation cannot leave a live pairing
		// credential behind.
		if _, err := s.deps.Store.RevokeOpenPairingCredentials(ctx, tx, oldID, now, "rotated"); err != nil {
			return err
		}
		if err := s.deps.Store.InsertSession(ctx, tx, sqlite.Session{
			ID:             newID,
			InstallationID: sc.session.InstallationID,
			ActorID:        sc.session.ActorID,
			TokenHash:      sessionDigest,
			CSRFToken:      csrfPlain,
			CreatedAt:      now,
			LastSeenAt:     now,
			ExpiresAt:      expiresAt,
		}); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  oldID,
			Action:    audit.ActionSessionRotate,
			Result:    audit.ResultOK,
			Summary:   "会话已轮换，旧 Cookie 与旧 ticket 失效",
		}, now)
	})
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}

	inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.setSessionCookie(w, plainSession, expiresAt)
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: sessionView{
			SessionID:       newID,
			ActorID:         sc.session.ActorID,
			InstallationID:  sc.session.InstallationID,
			CSRFToken:       csrfPlain,
			ExpiresAt:       expiresAt,
			Mode:            string(inst.Mode),
			ReadOnly:        inst.Mode == sqlite.ModeRecovery,
			PasswordEnabled: s.passwordEnabled(ctx, inst),
		},
	}, false)
}

// handleSessionLogout revokes the session and every ticket it issued.
func (s *Server) handleSessionLogout(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	now := s.nowMS()
	err := s.deps.Store.WriteTx(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := s.deps.Store.RevokeSession(ctx, tx, sc.session.ID, now, "logout"); err != nil {
			return err
		}
		if _, err := s.deps.Store.RevokeSessionTickets(ctx, tx, sc.session.ID, now); err != nil {
			return err
		}
		// 注销失效: every unused pairing credential this session handed out
		// stops working with it. The redemption path re-checks the issuing
		// session as well, so the guarantee does not depend on this pass alone.
		if _, err := s.deps.Store.RevokeOpenPairingCredentials(ctx, tx, sc.session.ID, now, "logout"); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  sc.session.ID,
			Action:    audit.ActionSessionRevoke,
			Result:    audit.ResultOK,
			Summary:   "会话已注销",
		}, now)
	})
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.clearSessionCookie(w)
	s.writeResult(w, r, result{status: http.StatusOK, data: map[string]any{"revoked": true}}, false)
}
