package control

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/backup"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// RestoreResult reports what a restore did.
type RestoreResult struct {
	InstallationID         string
	Mode                   sqlite.InstallMode
	BootstrapCredential    string
	Backup                 backup.Manifest
	RevokedSessions        int64
	RevokedTickets         int64
	ExpiredBootstrapTokens int64
	TableCounts            map[string]int64
	// Blobs is how many material and rendered context objects were written
	// back into the restored data directory.
	Blobs int
}

// Restore copies a verified backup into a fresh data directory and leaves it
// in recovery read-only mode (§11.3).
//
// The order matters: the backup is verified, the copy is re-verified against
// the manifest (a corrupted copy is refused and removed), and only then does
// the new installation get its own identity, its revocation pass and a fresh
// bootstrap credential. Nothing from the previous installation grants write
// authority: sessions, tickets and unused bootstrap credentials are dead.
func Restore(ctx context.Context, fromDir, dataDir string, cfg Config) (RestoreResult, error) {
	var out RestoreResult

	report, err := backup.Verify(ctx, fromDir)
	if err != nil {
		return out, err
	}
	out.Backup = report.Manifest

	if existing := filepath.Join(dataDir, DatabaseFileName); fileExists(existing) {
		return out, fmt.Errorf("%w: %s", ErrTargetNotEmpty, existing)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return out, fmt.Errorf("control: create restore target: %w", err)
	}

	lock, err := sqlite.AcquireDirLock(dataDir)
	if err != nil {
		return out, err
	}
	defer lock.Release()

	source := filepath.Join(fromDir, report.Manifest.Database.File)
	target := filepath.Join(dataDir, DatabaseFileName)
	if err := copyFile(source, target); err != nil {
		return out, err
	}

	// Verify the copy itself, so a truncated copy never becomes a database the
	// service opens.
	copied, err := sqlite.Inspect(ctx, target)
	if err != nil {
		_ = os.Remove(target)
		return out, fmt.Errorf("control: inspect restored copy: %w", err)
	}
	if len(copied.Integrity) != 1 || copied.Integrity[0] != "ok" {
		_ = os.Remove(target)
		return out, fmt.Errorf("%w: integrity_check on the restored copy reported %v", backup.ErrVerification, copied.Integrity)
	}
	if len(copied.ForeignKeys) > 0 {
		_ = os.Remove(target)
		return out, fmt.Errorf("%w: foreign_key_check on the restored copy reported %d violations",
			backup.ErrVerification, len(copied.ForeignKeys))
	}
	if diffs := sqlite.TableCountDifferences(report.Manifest.TableCounts, copied.Tables); len(diffs) > 0 {
		_ = os.Remove(target)
		return out, fmt.Errorf("%w: restored copy differs from the manifest: %v", backup.ErrVerification, diffs)
	}
	if copied.ContentDigest != report.Manifest.ContentDigest {
		_ = os.Remove(target)
		return out, fmt.Errorf("%w: restored copy content digest does not match the manifest", backup.ErrVerification)
	}

	// The materials and rendered contexts the rows reference live outside the
	// database: a restore that copied only the database would leave every
	// confirmed plan unreadable. Each object is written back under the
	// reference the rows name and re-checked against its digest.
	restoredBlobs, blobErr := restoreBlobs(fromDir, dataDir, report.Manifest, copied)
	if blobErr != nil {
		_ = os.Remove(target)
		return out, blobErr
	}
	out.Blobs = restoredBlobs

	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	store, err := sqlite.Open(cfg.Store)
	if err != nil {
		return out, err
	}
	defer store.Close()
	if _, err := store.Migrate(ctx); err != nil {
		return out, err
	}

	now := cfg.Now().UTC().UnixMilli()
	newID := uuid.NewString()
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := store.TakeInstallation(ctx, tx, newID, now); err != nil {
			return err
		}
		revokedSessions, err := store.RevokeAllSessions(ctx, tx, now, "installation_restored")
		if err != nil {
			return err
		}
		out.RevokedSessions = revokedSessions
		revokedTickets, err := store.RevokeAllTickets(ctx, tx, now)
		if err != nil {
			return err
		}
		out.RevokedTickets = revokedTickets
		expired, err := store.ExpireOpenBootstrapTokens(ctx, tx, now)
		if err != nil {
			return err
		}
		out.ExpiredBootstrapTokens = expired
		// Pairing credentials were issued by the sessions of the previous
		// installation; they die with them.
		if _, err := store.RevokeAllPairingCredentials(ctx, tx, now, "installation_restored"); err != nil {
			return err
		}
		// The administrator password of the previous installation is not
		// inherited: the copy is read-only and must not be a way in with a
		// password that belonged to another identity.
		clearedPasswords, err := store.DeleteAllOperatorPasswords(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := store.EnsurePersonalIdentity(ctx, tx, now); err != nil {
			return err
		}
		return store.AppendAudit(ctx, tx, audit.Event{
			ObjectID: newID,
			Action:   audit.ActionRecoveryRestored,
			Result:   audit.ResultOK,
			Summary: fmt.Sprintf(
				"从备份恢复：备份安装 %s 于 %d 写出，新安装 %s 进入只读恢复模式；撤销会话 %d、ticket %d、引导凭据 %d、清除管理员口令 %d",
				report.Manifest.InstallationID, report.Manifest.CreatedAt, newID,
				revokedSessions, revokedTickets, expired, clearedPasswords),
		}, now)
	})
	if err != nil {
		return out, fmt.Errorf("control: restore bookkeeping: %w", err)
	}

	if err := writeInstallMarker(dataDir, newID); err != nil {
		return out, err
	}
	// A new session key: the restored copy must not accept any cookie the
	// backed-up installation handed out, even one whose row escaped revocation.
	sessionKey, err := newSessionKey()
	if err != nil {
		return out, err
	}
	if err := writeSessionKey(dataDir, sessionKey); err != nil {
		return out, err
	}

	plain, digest, err := newCredential()
	if err != nil {
		return out, err
	}
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return store.InsertBootstrapToken(ctx, tx, sqlite.BootstrapToken{
			ID:             uuid.NewString(),
			InstallationID: newID,
			Hash:           digest,
			CreatedAt:      now,
			ExpiresAt:      now + cfg.BootstrapTTL.Milliseconds(),
		})
	})
	if err != nil {
		return out, err
	}

	out.InstallationID = newID
	out.Mode = sqlite.ModeRecovery
	out.BootstrapCredential = plain
	out.TableCounts = copied.Tables
	return out, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// restoreBlobs writes the material and rendered context objects of a backup
// into the restored data directory, under the content addressed references the
// rows of the restored database point at.
//
// Content addressing makes this self-verifying: the bytes read from the backup
// must hash to the reference they claim, so a swapped or truncated object is
// refused instead of being restored. A backup of a database with no such rows
// carries no objects and restores nothing extra.
func restoreBlobs(fromDir, dataDir string, manifest backup.Manifest, copied *sqlite.Inspection) (int, error) {
	if len(manifest.Blobs) == 0 {
		return 0, nil
	}
	// The restored rows and the manifest must name exactly the same objects,
	// otherwise the copy would carry a plan that cannot be rebuilt.
	referenced := map[string]bool{}
	for _, ref := range copied.BlobRefs {
		referenced[ref] = true
	}
	for _, digest := range copied.RenderedDigests {
		referenced[blob.RefPrefix+digest] = true
	}
	if len(referenced) != len(manifest.Blobs) {
		return 0, fmt.Errorf("%w: restored database references %d objects, the manifest carries %d",
			backup.ErrVerification, len(referenced), len(manifest.Blobs))
	}

	store, err := blob.New(dataDir)
	if err != nil {
		return 0, err
	}
	restored := 0
	for _, entry := range manifest.Blobs {
		if !referenced[entry.Ref] {
			return restored, fmt.Errorf("%w: the backup carries %s which the restored database does not reference",
				backup.ErrBadBlob, entry.Ref)
		}
		source, err := backup.BlobPath(fromDir, entry.Ref)
		if err != nil {
			return restored, err
		}
		content, err := os.ReadFile(source)
		if err != nil {
			if os.IsNotExist(err) {
				return restored, fmt.Errorf("%w: %s is missing from the backup", backup.ErrMissingBlob, entry.Ref)
			}
			return restored, fmt.Errorf("control: read backup object %s: %w", entry.Ref, err)
		}
		digest, ref, size, err := store.Put(content)
		if err != nil {
			return restored, fmt.Errorf("control: restore object %s: %w", entry.Ref, err)
		}
		if ref != entry.Ref || digest != entry.Digest || size != entry.Size {
			// The object on disk is not the one the manifest describes: the
			// restored copy would not be what was backed up.
			return restored, fmt.Errorf("%w: %s does not match the manifest (%s, %d bytes)",
				backup.ErrVerification, entry.Ref, digest, size)
		}
		restored++
	}
	return restored, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("control: open backup snapshot: %w", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("control: create restored database: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("control: copy backup snapshot: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// CreateBackup snapshots a control database into dir. It works on a live
// database: VACUUM INTO writes a consistent snapshot without stopping writers.
// The material content and rendered contexts the database references are
// copied alongside it, so the backup is a complete control copy (§3.4).
func CreateBackup(ctx context.Context, dataDir, outDir string, cfg Config) (backup.Manifest, error) {
	cfg.DataDir = dataDir
	cfg = cfg.normalize()
	store, err := sqlite.Open(cfg.Store)
	if err != nil {
		return backup.Manifest{}, err
	}
	defer store.Close()
	if _, err := store.Migrate(ctx); err != nil {
		return backup.Manifest{}, err
	}
	blobs, err := blob.New(dataDir)
	if err != nil {
		return backup.Manifest{}, err
	}
	return backup.Create(ctx, store, outDir, backup.Options{
		AppVersion: Version,
		Now:        cfg.Now,
		Blobs:      blobs,
	})
}

// VerifyBackup checks a backup directory and returns its report.
func VerifyBackup(ctx context.Context, dir string) (backup.Report, error) {
	return backup.Verify(ctx, dir)
}
