package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
)

// Inspection is a read-only health report for a database file that is not
// opened as a live store, such as a backup snapshot or a restore candidate.
type Inspection struct {
	SchemaVersion  int
	Tables         map[string]int64
	ContentDigest  string
	Integrity      []string
	ForeignKeys    []ForeignKeyViolation
	AuditHighWater int64
	EventHighWater int64
	Installation   *Installation
	// BlobRefs are the blob references the rows themselves hold, and
	// RenderedDigests the digests of the rendered contexts those rows name.
	// Together they say which objects outside the database a complete copy
	// must carry; a database from before those tables existed has none.
	BlobRefs        []string
	RenderedDigests []string
}

// Inspect opens path read-only and immutable, so inspecting a backup can never
// modify it, and reports the facts a restore needs to prove.
func Inspect(ctx context.Context, path string) (*Inspection, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve %s: %w", path, err)
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	q.Add("_pragma", "foreign_keys(1)")
	db, err := sql.Open("sqlite", dsn(abs, q))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s read only: %w", path, err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	in := &Inspection{}
	if in.Integrity, err = IntegrityCheck(ctx, db); err != nil {
		return nil, err
	}
	if in.ForeignKeys, err = ForeignKeyViolations(ctx, db); err != nil {
		return nil, err
	}

	in.Tables, err = TableCounts(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, ok := in.Tables["schema_migrations"]; ok {
		var version sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&version); err != nil {
			return nil, fmt.Errorf("sqlite: schema version: %w", err)
		}
		in.SchemaVersion = int(version.Int64)
	}
	if _, ok := in.Tables["audit_events"]; ok {
		if in.AuditHighWater, err = auditHighWater(ctx, db); err != nil {
			return nil, err
		}
	}
	if _, ok := in.Tables["business_events"]; ok {
		if in.EventHighWater, err = eventHighWater(ctx, db); err != nil {
			return nil, err
		}
	}
	if _, ok := in.Tables["installation"]; ok {
		var (
			ignored  int
			id, mode string
			created  int64
			actv     sql.NullInt64
			updated  int64
		)
		err := db.QueryRowContext(ctx,
			`SELECT singleton, installation_id, mode, created_at, activated_at, updated_at FROM installation WHERE singleton = 1`).
			Scan(&ignored, &id, &mode, &created, &actv, &updated)
		if err != nil && err != sql.ErrNoRows {
			return nil, fmt.Errorf("sqlite: read installation: %w", err)
		}
		if err == nil {
			inst := &Installation{ID: id, Mode: InstallMode(mode), CreatedAt: created, UpdatedAt: updated}
			if actv.Valid {
				v := actv.Int64
				inst.ActivatedAt = &v
			}
			in.Installation = inst
		}
	}
	if in.ContentDigest, err = ContentDigest(ctx, db); err != nil {
		return nil, err
	}
	if in.BlobRefs, in.RenderedDigests, err = BlobReferences(ctx, db); err != nil {
		return nil, err
	}
	return in, nil
}
