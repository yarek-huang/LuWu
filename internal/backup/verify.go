package backup

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Report is the outcome of verifying a backup directory. Verification never
// runs node programs and never modifies the backup.
type Report struct {
	Manifest       Manifest
	ContentDigest  string
	SchemaVersion  int
	TableCounts    map[string]int64
	IntegrityOK    bool
	IntegrityNotes []string
	ForeignKeyViol int
	// Blobs is how many material and rendered context objects the backup
	// carries. Every one of them was checked against its own digest.
	Blobs int
}

// Verify checks a backup directory against its manifest and returns a report.
// Any mismatch is reported as an error; the report is still filled in so the
// caller can show the difference.
func Verify(ctx context.Context, dir string) (Report, error) {
	var report Report

	m, err := ReadManifest(dir)
	if err != nil {
		return report, err
	}
	report.Manifest = m

	snapshot := filepath.Join(dir, m.Database.File)
	digest, size, err := digestFile(snapshot)
	if err != nil {
		return report, fmt.Errorf("%w: read snapshot: %v", ErrVerification, err)
	}
	if size != m.Database.Size {
		return report, fmt.Errorf("%w: snapshot is %d bytes, manifest says %d", ErrVerification, size, m.Database.Size)
	}
	if digest != m.Database.Digest {
		return report, fmt.Errorf("%w: snapshot digest %s does not match manifest %s", ErrVerification, digest, m.Database.Digest)
	}

	inspection, err := sqlite.Inspect(ctx, snapshot)
	if err != nil {
		return report, fmt.Errorf("%w: inspect snapshot: %v", ErrVerification, err)
	}
	report.ContentDigest = inspection.ContentDigest
	report.SchemaVersion = inspection.SchemaVersion
	report.TableCounts = inspection.Tables
	report.IntegrityNotes = inspection.Integrity
	report.IntegrityOK = len(inspection.Integrity) == 1 && inspection.Integrity[0] == "ok"
	report.ForeignKeyViol = len(inspection.ForeignKeys)

	switch {
	case !report.IntegrityOK:
		return report, fmt.Errorf("%w: integrity_check reported %v", ErrVerification, inspection.Integrity)
	case len(inspection.ForeignKeys) > 0:
		return report, fmt.Errorf("%w: foreign_key_check reported %d violations", ErrVerification, len(inspection.ForeignKeys))
	case inspection.SchemaVersion != m.SchemaVersion:
		return report, fmt.Errorf("%w: schema version %d in database, %d in manifest",
			ErrVerification, inspection.SchemaVersion, m.SchemaVersion)
	case inspection.ContentDigest != m.ContentDigest:
		return report, fmt.Errorf("%w: content digest %s does not match manifest %s",
			ErrVerification, inspection.ContentDigest, m.ContentDigest)
	}
	if diffs := sqlite.TableCountDifferences(m.TableCounts, inspection.Tables); len(diffs) > 0 {
		return report, fmt.Errorf("%w: table counts differ: %v", ErrVerification, diffs)
	}
	if inspection.AuditHighWater != m.AuditHighWater {
		return report, fmt.Errorf("%w: audit high water %d in database, %d in manifest",
			ErrVerification, inspection.AuditHighWater, m.AuditHighWater)
	}
	if inspection.EventHighWater != m.EventHighWater {
		return report, fmt.Errorf("%w: event high water %d in database, %d in manifest",
			ErrVerification, inspection.EventHighWater, m.EventHighWater)
	}
	// The objects outside the database are part of what was backed up: they
	// must be the exact set the rows name and must still hash to themselves.
	if err := verifyBlobs(dir, m, inspection); err != nil {
		return report, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	report.Blobs = len(m.Blobs)
	return report, nil
}
