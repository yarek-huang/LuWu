package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// DefaultPairingTTL is how long a pairing credential lives. It is minutes, not
// hours: the credential is meant to be handed from one end to another right
// after the click that asked for it, so a leak has almost no window to be used
// in.
const DefaultPairingTTL = 5 * time.Minute

// pairingView is the body of the pairing credential response. The credential
// is present only in the answer to the click that created it: there is no
// endpoint that reads it back, and no store holds it.
type pairingView struct {
	CredentialID string `json:"credential_id"`
	// Credential is the one time value to hand to the other end. It is never
	// put in a URL, a log line, an audit summary or a database column.
	Credential string `json:"credential"`
	IssuedBy   string `json:"issued_by_session"`
	IssuedAt   int64  `json:"issued_at"`
	ExpiresAt  int64  `json:"expires_at"`
	// Transport is how the value may be moved to the other end. The browser
	// shows it for a copy; it must never be turned into a link, because a URL
	// ends up in a history, a referrer and a log.
	Transport string `json:"transport"`
}

// handleIssuePairingCredential mints one short lived, single use credential for
// another end (a second browser or the desktop shell). It is only ever reached
// by an explicit click on an authenticated page: the standard guard applies, so
// the caller must present a live session cookie, the exact same Origin and the
// CSRF token bound to that session.
//
// The response is the one and only place the value appears. Issuing again
// retires the previous open credential of this session in the same transaction,
// so a session never has two usable pairing credentials at once.
func (s *Server) handleIssuePairingCredential(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	// A pairing credential is authentication plumbing, not a business action,
	// so — like bootstrap, rotation and logout — it takes no Idempotency-Key.
	// Nothing about it is written to the generic result store either: the
	// credential only exists in this response body.
	if _, apiErr := s.decodeBody(w, r, &struct{}{}); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	ctx := r.Context()
	now := s.nowMS()
	credentialID := uuid.NewString()
	// 256 bits derived from the instance key: the store keeps only the digest,
	// and the value itself never reaches a table, a log line or a backup.
	plain := s.pairingCredential(sc.session.ID, credentialID)
	expiresAt := now + s.deps.PairingTTL.Milliseconds()

	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// 恢复只读模式不签发任何新凭据：它是写入，与其它写入口同样先拒绝。
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return apiErr
		}
		// One live credential per session: the previous one is retired first,
		// in the same transaction that inserts its replacement.
		if _, err := s.deps.Store.RevokeOpenPairingCredentials(ctx, tx, sc.session.ID, now, "superseded"); err != nil {
			return err
		}
		if err := s.deps.Store.InsertPairingCredential(ctx, tx, sqlite.PairingCredential{
			ID:              credentialID,
			InstallationID:  sc.session.InstallationID,
			IssuedBySession: sc.session.ID,
			Hash:            s.pairingDigest(plain),
			CreatedAt:       now,
			ExpiresAt:       expiresAt,
		}); err != nil {
			return err
		}
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  credentialID,
			Action:    audit.ActionPairingIssue,
			Result:    audit.ResultOK,
			// The summary names the object, never the credential.
			Summary: "为本端签发给另一端的配对凭据（一次性，短期有效）",
		}, now)
	})
	if err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			writeError(w, r, apiErr)
			return
		}
		writeError(w, r, storeError(err))
		return
	}

	s.writeResult(w, r, result{
		status: http.StatusCreated,
		data: map[string]any{"pairing": pairingView{
			CredentialID: credentialID,
			Credential:   plain,
			IssuedBy:     sc.session.ID,
			IssuedAt:     now,
			ExpiresAt:    expiresAt,
			Transport:    "body",
		}},
	}, false)
}

// redeemPairingCredential tries the presented credential against the pairing
// family. It is called by the bootstrap endpoint after the printed bootstrap
// credential did not match, so the other end has exactly one way in: paste the
// value it was given, in the request body of the same exchange.
//
// Every refusal reads the same to the caller (BOOTSTRAP_TOKEN_REJECTED): which
// half of the credential did not work — unknown, spent, expired, revoked, or
// issued by a session that has since logged out — is not something a caller
// needs to know, and telling them would be an oracle. A store fault keeps its
// own answer: a busy database is not a wrong credential.
// It returns the new session, the cookie value that proves it and the expiry
// the cookie carries; the caller sets the cookie as it writes the response, so
// a refusal can never leave a cookie behind.
func (s *Server) redeemPairingCredential(r *http.Request, plain string) (sessionView, string, int64, *apiError) {
	ctx := r.Context()
	now := s.nowMS()
	sessionID := uuid.NewString()

	plainSession, err := newToken()
	if err != nil {
		return sessionView{}, "", 0, newError(http.StatusInternalServerError, CodeInternal, "无法生成会话")
	}
	sessionDigest := s.sessionDigest(plainSession)
	csrfPlain, err := newToken()
	if err != nil {
		return sessionView{}, "", 0, newError(http.StatusInternalServerError, CodeInternal, "无法生成 CSRF 令牌")
	}

	expiresAt := now + s.deps.SessionTTL.Milliseconds()
	var identity sqlite.Identity
	var inst *sqlite.Installation

	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		redemption, err := s.deps.Store.ConsumePairingCredential(ctx, tx, sqlite.PairingConsumeRequest{
			Hash:      s.pairingDigest(plain),
			SessionID: sessionID,
			Now:       now,
			IdleTTLMS: s.deps.IdleTTL.Milliseconds(),
		})
		if err != nil {
			return err
		}
		if !redemption.Consumed {
			return errPairingRejected
		}
		inst = redemption.Installation
		identity, err = s.deps.Store.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return err
		}
		// The paired end gets a session of its own: its own cookie, its own
		// CSRF token, its own expiry and its own logout.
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
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   identity.Actor.ID,
			ObjectID:  redemption.Credential.ID,
			Action:    audit.ActionSessionBootstrap,
			Result:    audit.ResultOK,
			Summary:   "另一端的配对凭据已换取独立会话",
		}, now)
	})
	if err != nil {
		if errors.Is(err, errPairingRejected) {
			return sessionView{}, "", 0, pairingRejectedError()
		}
		return sessionView{}, "", 0, storeError(err)
	}

	state(r).actorID = identity.Actor.ID
	return sessionView{
		SessionID:       sessionID,
		ActorID:         identity.Actor.ID,
		WorkspaceID:     identity.Workspace.ID,
		InstallationID:  inst.ID,
		CSRFToken:       csrfPlain,
		ExpiresAt:       expiresAt,
		Mode:            string(inst.Mode),
		ReadOnly:        inst.Mode == sqlite.ModeRecovery,
		PasswordEnabled: s.passwordEnabled(ctx, inst),
	}, plainSession, expiresAt, nil
}

// errPairingRejected is the internal signal for a pairing credential that did
// not redeem, for any reason. The caller turns it into the same unified
// rejection the bootstrap family answers with, so the two families cannot be
// told apart by a prober.
var errPairingRejected = errors.New("httpapi: pairing credential rejected")

// pairingRejectedError is the one answer a refused pairing credential gets.
func pairingRejectedError() *apiError {
	return newError(http.StatusUnauthorized, CodeBootstrapTokenRejected,
		"引导凭据无效、已使用或已过期")
}
