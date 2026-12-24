package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Options tunes a backup.
type Options struct {
	// AppVersion is recorded in the manifest so a restore knows what wrote it.
	AppVersion string
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
	// MinFreeBytes overrides the free space requirement. Zero means "require
	// three times the database size plus one mebibyte".
	MinFreeBytes int64
	// Blobs is the local content store the database references. Every object a
	// row points at is copied into the backup, so a restore yields a control
	// service that can still read the materials and rebuild the rendered
	// context of a confirmed plan (§3.4). It may be nil only when the database
	// references no objects at all, as an older schema does.
	Blobs *blob.Store
}

// Create writes a consistent backup into dir.
//
// It refuses to overwrite anything that is already there, checks free space
// first, and writes the manifest only after the snapshot has been verified, so
// an interrupted backup never looks like a valid one.
func Create(ctx context.Context, st *sqlite.Store, dir string, opts Options) (Manifest, error) {
	var m Manifest
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return m, fmt.Errorf("backup: create target directory: %w", err)
	}
	for _, name := range []string{DatabaseName, ManifestName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return m, fmt.Errorf("%w: %s", ErrExists, filepath.Join(dir, name))
		} else if !errors.Is(err, os.ErrNotExist) {
			return m, fmt.Errorf("backup: stat target: %w", err)
		}
	}

	// Space check before spending IO. A control database is small; refusing
	// early is cheaper than a half written snapshot.
	size := int64(0)
	if info, err := os.Stat(st.Path()); err == nil {
		size = info.Size()
	}
	need := opts.MinFreeBytes
	if need <= 0 {
		need = 3*size + 1<<20
	}
	if free, known, err := availableBytes(dir); err == nil && known {
		if free < need {
			return m, fmt.Errorf("%w: %d bytes free, %d bytes required in %s", ErrInsufficientSpace, free, need, dir)
		}
	}

	snapshot := filepath.Join(dir, DatabaseName)
	if err := st.VacuumInto(ctx, snapshot); err != nil {
		_ = os.Remove(snapshot)
		return m, fmt.Errorf("backup: snapshot: %w", err)
	}

	inspection, err := sqlite.Inspect(ctx, snapshot)
	if err != nil {
		_ = os.Remove(snapshot)
		return m, fmt.Errorf("backup: inspect snapshot: %w", err)
	}
	if len(inspection.Integrity) != 1 || inspection.Integrity[0] != "ok" {
		_ = os.Remove(snapshot)
		return m, fmt.Errorf("%w: integrity check on a fresh snapshot reported %v", ErrVerification, inspection.Integrity)
	}
	if len(inspection.ForeignKeys) > 0 {
		_ = os.Remove(snapshot)
		return m, fmt.Errorf("%w: foreign key check on a fresh snapshot reported %d violations",
			ErrVerification, len(inspection.ForeignKeys))
	}

	// The database is only half of a control backup: the material content and
	// the rendered context of the confirmed plans live outside it, and a copy
	// without them cannot rebuild what the user confirmed.
	blobs, blobFiles, err := copyBlobs(inspection, opts.Blobs, dir)
	if err != nil {
		_ = os.Remove(snapshot)
		discardBlobCopies(dir, blobFiles)
		return m, err
	}

	digest, snapshotSize, err := digestFile(snapshot)
	if err != nil {
		_ = os.Remove(snapshot)
		discardBlobCopies(dir, blobFiles)
		return m, fmt.Errorf("backup: digest snapshot: %w", err)
	}

	installID, installMode := "", ""
	if inspection.Installation != nil {
		installID = inspection.Installation.ID
		installMode = string(inspection.Installation.Mode)
	}

	m = Manifest{
		FormatVersion:  FormatVersion,
		CreatedAt:      now().UTC().UnixMilli(),
		AppVersion:     opts.AppVersion,
		SchemaVersion:  inspection.SchemaVersion,
		InstallationID: installID,
		InstallMode:    installMode,
		Database: DatabaseRef{
			File:   DatabaseName,
			Size:   snapshotSize,
			Digest: digest,
		},
		ContentDigest:  inspection.ContentDigest,
		TableCounts:    inspection.Tables,
		AuditHighWater: inspection.AuditHighWater,
		EventHighWater: inspection.EventHighWater,
		Blobs:          blobs,
		Excluded:       DefaultExcluded(),
	}
	if err := WriteManifest(dir, m); err != nil {
		_ = os.Remove(snapshot)
		_ = os.Remove(filepath.Join(dir, ManifestName))
		discardBlobCopies(dir, blobFiles)
		return Manifest{}, err
	}
	// Keep the snapshot readable only by the owner.
	if err := os.Chmod(snapshot, 0o600); err != nil {
		return m, fmt.Errorf("backup: restrict snapshot permissions: %w", err)
	}
	return m, nil
}

// digestFile returns the sha256 of a file and its size.
func digestFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(sum.Sum(nil)), n, nil
}
