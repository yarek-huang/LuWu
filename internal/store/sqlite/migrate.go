package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/migrations"
)

// Migration is one append-only schema step.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

const schemaMigrationsDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL,
    checksum   TEXT    NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT`

// LoadMigrations parses `*.sql` files from fsys. File names are
// `<version>_<name>.sql`; versions must be unique and start above zero.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("sqlite: read migrations: %w", err)
	}
	seen := map[int]string{}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".sql")
		parts := strings.SplitN(base, "_", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("sqlite: migration %q must be named <version>_<name>.sql", e.Name())
		}
		version, err := strconv.Atoi(parts[0])
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("sqlite: migration %q has an invalid version", e.Name())
		}
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("sqlite: migrations %q and %q share version %d", prev, e.Name(), version)
		}
		seen[version] = e.Name()
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("sqlite: read %s: %w", e.Name(), err)
		}
		sum := sha256.Sum256(body)
		out = append(out, Migration{
			Version:  version,
			Name:     parts[1],
			SQL:      string(body),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// Migrate applies every pending embedded migration and returns how many were
// applied. Running it repeatedly is a no-op, and an already applied migration
// whose SQL changed is refused instead of being silently re-run.
func (s *Store) Migrate(ctx context.Context) (int, error) {
	return s.MigrateFS(ctx, migrations.FS)
}

// MigrateFS is Migrate with an explicit migration source (used by tests).
func (s *Store) MigrateFS(ctx context.Context, fsys fs.FS) (int, error) {
	all, err := LoadMigrations(fsys)
	if err != nil {
		return 0, err
	}
	if err := s.WriteRaw(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, schemaMigrationsDDL)
		return err
	}); err != nil {
		return 0, fmt.Errorf("sqlite: create schema_migrations: %w", err)
	}

	applied := map[int]string{}
	rows, err := s.read.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return 0, fmt.Errorf("sqlite: read schema_migrations: %w", err)
	}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			rows.Close()
			return 0, err
		}
		applied[v] = sum
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	pending := 0
	for _, m := range all {
		if sum, ok := applied[m.Version]; ok {
			if sum != m.Checksum {
				return pending, fmt.Errorf("%w: migration %04d_%s was modified after being applied",
					ErrChecksumMismatch, m.Version, m.Name)
			}
			continue
		}
		mig := m
		if err := s.WriteRaw(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, mig.SQL); err != nil {
				return fmt.Errorf("apply %04d_%s: %w", mig.Version, mig.Name, err)
			}
			_, err := tx.ExecContext(ctx,
				`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
				mig.Version, mig.Name, mig.Checksum, time.Now().UTC().UnixMilli())
			return err
		}); err != nil {
			return pending, fmt.Errorf("sqlite: migrate: %w", err)
		}
		pending++
	}
	return pending, nil
}

// SchemaVersion is the highest applied migration version, 0 for an empty file.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var version *int
	err := s.read.QueryRowContext(ctx,
		`SELECT max(version) FROM schema_migrations`).Scan(&version)
	if err != nil {
		if Classify(err) == KindOther && strings.Contains(err.Error(), "no such table") {
			return 0, nil
		}
		return 0, fmt.Errorf("sqlite: schema version: %w", err)
	}
	if version == nil {
		return 0, nil
	}
	return *version, nil
}
