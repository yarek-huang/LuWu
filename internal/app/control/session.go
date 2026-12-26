package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/operatorauth"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ErrRecoveryReadOnly is returned when a password change is asked of a
// read-only recovery copy: it may only be inspected, not made into a way in.
var ErrRecoveryReadOnly = errors.New("control: recovery copy is read-only")

// RevokeAllSessions ends every browser session, WebSocket ticket and pairing
// credential, retires unused bootstrap credentials, and rotates the session
// key on disk and in memory. It is the emergency brake for a leaked cookie: no
// session survives it, not even one a concurrent request already resolved.
func (c *Control) RevokeAllSessions(ctx context.Context, requestID string) (int64, error) {
	newKey, err := newSessionKey()
	if err != nil {
		return 0, err
	}
	// Rotate the key first: if the transaction below fails, every cookie is
	// dead anyway because its digest no longer resolves.
	if err := writeSessionKey(c.cfg.DataDir, newKey); err != nil {
		return 0, err
	}
	if c.api != nil {
		c.api.RotateSessionKey(newKey)
	}
	now := c.cfg.Now().UTC().UnixMilli()
	var revoked int64
	err = c.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		revoked, err = c.store.RevokeAllSessions(ctx, tx, now, "local_admin_revoke_all")
		if err != nil {
			return err
		}
		revokedTickets, err := c.store.RevokeAllTickets(ctx, tx, now)
		if err != nil {
			return err
		}
		revokedPairing, err := c.store.RevokeAllPairingCredentials(ctx, tx, now, "local_admin_revoke_all")
		if err != nil {
			return err
		}
		expired, err := c.store.ExpireOpenBootstrapTokens(ctx, tx, now)
		if err != nil {
			return err
		}
		return c.store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID,
			Action:    audit.ActionSessionRevoke,
			Result:    audit.ResultOK,
			Summary: fmt.Sprintf(
				"本机管理通道撤销全部会话并轮换会话密钥；撤销会话 %d、ticket %d、配对凭据 %d、引导凭据 %d",
				revoked, revokedTickets, revokedPairing, expired),
		}, now)
	})
	if err != nil {
		return 0, err
	}
	return revoked, nil
}

// revokeAllInDataDir runs the revocation pass against a data directory with
// the directory lock held and no service running. It is shared by the offline
// CLI path.
func revokeAllInDataDir(ctx context.Context, store *sqlite.Store, dataDir string, now int64, requestID string) (int64, error) {
	var revoked int64
	err := store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		revoked, err = store.RevokeAllSessions(ctx, tx, now, "local_admin_revoke_all")
		if err != nil {
			return err
		}
		revokedTickets, err := store.RevokeAllTickets(ctx, tx, now)
		if err != nil {
			return err
		}
		revokedPairing, err := store.RevokeAllPairingCredentials(ctx, tx, now, "local_admin_revoke_all")
		if err != nil {
			return err
		}
		expired, err := store.ExpireOpenBootstrapTokens(ctx, tx, now)
		if err != nil {
			return err
		}
		return store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID,
			Action:    audit.ActionSessionRevoke,
			Result:    audit.ResultOK,
			Summary: fmt.Sprintf(
				"离线命令撤销全部会话并轮换会话密钥；撤销会话 %d、ticket %d、配对凭据 %d、引导凭据 %d",
				revoked, revokedTickets, revokedPairing, expired),
		}, now)
	})
	if err != nil {
		return 0, err
	}
	// Discard the session key: the next start generates a new one, so every
	// cookie of the old key is dead too.
	if err := removeSessionKey(dataDir); err != nil {
		return revoked, err
	}
	return revoked, nil
}

// RevokeAllSessionsOffline revokes every session, ticket, pairing credential
// and unused bootstrap credential of a data directory with no service running,
// and discards the session key. It takes the data directory lock, so it can
// never race a running service (and refuses to if one is running).
func RevokeAllSessionsOffline(ctx context.Context, dataDir string, cfg Config) (int64, error) {
	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	store, release, err := openDataDir(ctx, dataDir, cfg)
	if err != nil {
		return 0, err
	}
	defer release()
	return revokeAllInDataDir(ctx, store, dataDir, cfg.Now().UTC().UnixMilli(), "")
}

// openDataDir takes the data directory lock and opens the store, applying any
// pending migration so an old directory can be maintained in place.
func openDataDir(ctx context.Context, dataDir string, cfg Config) (*sqlite.Store, func(), error) {
	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	lock, err := sqlite.AcquireDirLock(dataDir)
	if err != nil {
		return nil, nil, err
	}
	store, err := sqlite.Open(cfg.Store)
	if err != nil {
		_ = lock.Release()
		return nil, nil, err
	}
	if _, err := store.Migrate(ctx); err != nil {
		_ = store.Close()
		_ = lock.Release()
		return nil, nil, err
	}
	release := func() {
		_ = store.Close()
		_ = lock.Release()
	}
	return store, release, nil
}

// SetOperatorPasswordOffline sets the administrator password of a data
// directory with no service running. A read-only recovery copy is refused.
func SetOperatorPasswordOffline(ctx context.Context, dataDir, password string, cfg Config) (int64, error) {
	if err := operatorauth.ValidatePassword(password); err != nil {
		return 0, err
	}
	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	store, release, err := openDataDir(ctx, dataDir, cfg)
	if err != nil {
		return 0, err
	}
	defer release()

	now := cfg.Now().UTC().UnixMilli()
	inst, err := store.Installation(ctx, store.Read())
	if err != nil {
		return 0, err
	}
	if inst.Mode == sqlite.ModeRecovery {
		return 0, ErrRecoveryReadOnly
	}
	iterations := cfg.PasswordIterations
	if iterations <= 0 {
		iterations = operatorauth.DefaultIterations
	}
	salt, hash, err := operatorauth.Hash(password, iterations)
	if err != nil {
		return 0, err
	}
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := store.UpsertOperatorPassword(ctx, tx, sqlite.OperatorPassword{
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
		return store.AppendAudit(ctx, tx, audit.Event{
			ObjectID: inst.ID,
			Action:   audit.ActionSessionPasswordSet,
			Result:   audit.ResultOK,
			Summary:  "离线命令设置管理员登录口令",
		}, now)
	})
	if err != nil {
		return 0, err
	}
	return now, nil
}

// ClearOperatorPasswordOffline removes the administrator password of a data
// directory with no service running. A read-only recovery copy is refused.
func ClearOperatorPasswordOffline(ctx context.Context, dataDir string, cfg Config) error {
	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	store, release, err := openDataDir(ctx, dataDir, cfg)
	if err != nil {
		return err
	}
	defer release()

	now := cfg.Now().UTC().UnixMilli()
	inst, err := store.Installation(ctx, store.Read())
	if err != nil {
		return err
	}
	if inst.Mode == sqlite.ModeRecovery {
		return ErrRecoveryReadOnly
	}
	return store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := store.DeleteOperatorPassword(ctx, tx, inst.ID); err != nil {
			return err
		}
		return store.AppendAudit(ctx, tx, audit.Event{
			ObjectID: inst.ID,
			Action:   audit.ActionSessionPasswordClear,
			Result:   audit.ResultOK,
			Summary:  "离线命令清除管理员登录口令",
		}, now)
	})
}
