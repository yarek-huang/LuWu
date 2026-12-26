package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// readInstallMarker returns the installation id recorded in the data
// directory, or "" when the marker file is missing.
func readInstallMarker(dataDir string) (string, error) {
	body, err := os.ReadFile(filepath.Join(dataDir, installMarker))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("control: read install marker: %w", err)
	}
	return strings.TrimSpace(string(body)), nil
}

// writeInstallMarker records which installation owns this data directory. A
// restored or copied database does not carry a matching marker, which is how
// the service notices it must not inherit write authority.
func writeInstallMarker(dataDir, installationID string) error {
	path := filepath.Join(dataDir, installMarker)
	if err := os.WriteFile(path, []byte(installationID+"\n"), 0o600); err != nil {
		return fmt.Errorf("control: write install marker: %w", err)
	}
	return nil
}

// prepareInstallation resolves the installation identity. It reports whether a
// new identity was created (an empty database or a recovered copy), which is
// what forces a new session key; the startup bootstrap credential is issued
// afterwards by issueStartupCredential, once the session count is known.
func (c *Control) prepareInstallation(ctx context.Context) (bool, error) {
	marker, err := readInstallMarker(c.cfg.DataDir)
	if err != nil {
		return false, err
	}
	now := c.cfg.Now().UTC().UnixMilli()
	newID := uuid.NewString()
	newInstallation := false

	err = c.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		inst, err := c.store.Installation(ctx, tx)
		switch {
		case errors.Is(err, sqlite.ErrNotFound):
			// Empty database: a brand new installation. There is no previous
			// authority to inherit, so it starts writable.
			if err := c.store.InsertInstallation(ctx, tx, newID, sqlite.ModeActive, now); err != nil {
				return err
			}
			if err := c.store.AppendAudit(ctx, tx, audit.Event{
				Action:  audit.ActionInstallCreated,
				Result:  audit.ResultOK,
				Summary: "初始化空数据库并创建新的安装身份（可写）",
			}, now); err != nil {
				return err
			}
			created, err := c.store.Installation(ctx, tx)
			if err != nil {
				return err
			}
			c.installation = *created
			newInstallation = true

		case err != nil:
			return err

		case marker == inst.ID:
			// Ordinary restart: keep the stored mode.
			c.installation = *inst

		default:
			// The database carries an installation the data directory does not
			// know, or the marker was lost: this is a copied or restored copy.
			// Give it a fresh identity and hold it read-only.
			c.previousInstall = inst.ID
			c.recoveredCopy = true
			if err := c.store.TakeInstallation(ctx, tx, newID, now); err != nil {
				return err
			}
			revokedSessions, err := c.store.RevokeAllSessions(ctx, tx, now, "installation_recovered")
			if err != nil {
				return err
			}
			revokedTickets, err := c.store.RevokeAllTickets(ctx, tx, now)
			if err != nil {
				return err
			}
			expiredTokens, err := c.store.ExpireOpenBootstrapTokens(ctx, tx, now)
			if err != nil {
				return err
			}
			// The administrator password of the old installation must not be
			// inherited by the copy: drop it explicitly rather than relying on
			// the identity mismatch alone.
			clearedPasswords, err := c.store.DeleteAllOperatorPasswords(ctx, tx)
			if err != nil {
				return err
			}
			if err := c.store.AppendAudit(ctx, tx, audit.Event{
				Action: audit.ActionRecoveryDetected,
				Result: audit.ResultOK,
				Summary: fmt.Sprintf(
					"检测到恢复副本，创建新安装身份并进入只读恢复模式；撤销会话 %d、ticket %d、引导凭据 %d、清除管理员口令 %d",
					revokedSessions, revokedTickets, expiredTokens, clearedPasswords),
			}, now); err != nil {
				return err
			}
			created, err := c.store.Installation(ctx, tx)
			if err != nil {
				return err
			}
			c.installation = *created
			newInstallation = true
		}

		identity, err := c.store.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return err
		}
		c.identity = identity
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("control: prepare installation: %w", err)
	}

	if newInstallation {
		if err := writeInstallMarker(c.cfg.DataDir, c.installation.ID); err != nil {
			return false, err
		}
	}
	return newInstallation, nil
}
