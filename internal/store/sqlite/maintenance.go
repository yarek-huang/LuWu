package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// VacuumInto writes a consistent, standalone snapshot of the live database to
// dst using SQLite's own VACUUM INTO. The snapshot contains committed rows only
// and needs no WAL file, which is exactly what a backup must contain (§3.4).
// dst must not exist yet.
func (s *Store) VacuumInto(ctx context.Context, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("sqlite: snapshot target %s already exists", dst)
	}
	quoted := strings.ReplaceAll(dst, "'", "''")
	if _, err := s.write.ExecContext(ctx, "VACUUM INTO '"+quoted+"'"); err != nil {
		return fmt.Errorf("sqlite: vacuum into: %w", err)
	}
	return nil
}

// IntegrityCheck returns the rows produced by PRAGMA integrity_check. A healthy
// database yields exactly ["ok"].
func IntegrityCheck(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return nil, fmt.Errorf("sqlite: integrity_check: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

// ForeignKeyViolation is one row reported by PRAGMA foreign_key_check.
type ForeignKeyViolation struct {
	Table  string
	RowID  sql.NullInt64
	Parent string
	FKID   int64
}

// ForeignKeyViolations lists rows that break a foreign key. A database that
// enforced foreign_keys=ON for its whole life yields none.
func ForeignKeyViolations(ctx context.Context, q Querier) ([]ForeignKeyViolation, error) {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, fmt.Errorf("sqlite: foreign_key_check: %w", err)
	}
	defer rows.Close()
	var out []ForeignKeyViolation
	for rows.Next() {
		var v ForeignKeyViolation
		if err := rows.Scan(&v.Table, &v.RowID, &v.Parent, &v.FKID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// TableCounts returns the row count of every user table. Backup manifests and
// restore verification compare these maps.
func TableCounts(ctx context.Context, q Querier) (map[string]int64, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	out := make(map[string]int64, len(tables))
	for _, t := range tables {
		var n int64
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM "`+strings.ReplaceAll(t, `"`, `""`)+`"`).Scan(&n); err != nil {
			return nil, fmt.Errorf("sqlite: count %s: %w", t, err)
		}
		out[t] = n
	}
	return out, nil
}

// TableCountDifferences compares two count maps and returns a deterministic
// list of differences. Nil means the maps agree.
func TableCountDifferences(want, got map[string]int64) []string {
	keys := make([]string, 0, len(want)+len(got))
	seen := map[string]bool{}
	for k := range want {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range got {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var diffs []string
	for _, k := range keys {
		w, wok := want[k]
		g, gok := got[k]
		switch {
		case !wok:
			diffs = append(diffs, fmt.Sprintf("%s: missing in manifest, %d rows in database", k, g))
		case !gok:
			diffs = append(diffs, fmt.Sprintf("%s: %d rows in manifest, table missing in database", k, w))
		case w != g:
			diffs = append(diffs, fmt.Sprintf("%s: manifest %d rows, database %d rows", k, w, g))
		}
	}
	return diffs
}

// ContentDigest is a deterministic digest of every row in every user table.
// Two databases with the same logical content produce the same value, even
// though their files differ (SQLite bumps the page header on each snapshot).
// Backup manifests and restore verification compare it, which is what makes
// "备份恢复可重复" checkable rather than a byte comparison.
func ContentDigest(ctx context.Context, q Querier) (string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return "", fmt.Errorf("sqlite: list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return "", err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()

	sum := sha256.New()
	for _, table := range tables {
		quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		fmt.Fprintf(sum, "table:%s\n", table)

		cols, err := columnNames(ctx, q, quoted)
		if err != nil {
			return "", err
		}
		order := make([]string, len(cols))
		for i := range cols {
			order[i] = strconv.Itoa(i + 1)
		}
		query := "SELECT * FROM " + quoted
		if len(order) > 0 {
			query += " ORDER BY " + strings.Join(order, ", ")
		}
		rowRows, err := q.QueryContext(ctx, query)
		if err != nil {
			return "", fmt.Errorf("sqlite: dump %s: %w", table, err)
		}
		if err := hashRows(sum, rowRows); err != nil {
			rowRows.Close()
			return "", err
		}
		rowRows.Close()
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func columnNames(ctx context.Context, q Querier, quotedTable string) ([]string, error) {
	rows, err := q.QueryContext(ctx, "PRAGMA table_info("+quotedTable+")")
	if err != nil {
		return nil, fmt.Errorf("sqlite: table info %s: %w", quotedTable, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notNull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func hashRows(sum io.Writer, rows *sql.Rows) error {
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	values := make([]any, len(cols))
	pointers := make([]any, len(cols))
	for i := range values {
		pointers[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		for i, v := range values {
			if i > 0 {
				fmt.Fprint(sum, "\x1f")
			}
			switch t := v.(type) {
			case nil:
				fmt.Fprint(sum, "\x00")
			case []byte:
				fmt.Fprintf(sum, "b%d:%s", len(t), t)
			case string:
				fmt.Fprintf(sum, "s%d:%s", len(t), t)
			case int64:
				fmt.Fprintf(sum, "i%d", t)
			case float64:
				fmt.Fprintf(sum, "f%v", t)
			default:
				fmt.Fprintf(sum, "?%v", t)
			}
		}
		fmt.Fprint(sum, "\n")
	}
	return rows.Err()
}

// BlobReferences lists what a database points at outside itself: the blob
// references stored in its own rows (material content and the frozen rows of
// every input snapshot) and the rendered context digest of each snapshot. The
// rendered document is content addressed, so its reference follows from the
// digest and only the digest is a column.
//
// A database from before those tables existed simply has none, which is what
// keeps an older backup restorable.
func BlobReferences(ctx context.Context, q Querier) (refs, renderedDigests []string, err error) {
	collect := func(table, expr string) ([]string, error) {
		present, err := tableExists(ctx, q, table)
		if err != nil || !present {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT `+expr+` FROM `+table+` ORDER BY 1`)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list %s references: %w", table, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var value sql.NullString
			if err := rows.Scan(&value); err != nil {
				return nil, err
			}
			if value.Valid && value.String != "" {
				out = append(out, value.String)
			}
		}
		return out, rows.Err()
	}

	set := map[string]bool{}
	for _, table := range []string{"material_versions", "context_materials"} {
		values, err := collect(table, "blob_ref")
		if err != nil {
			return nil, nil, err
		}
		for _, v := range values {
			set[v] = true
		}
	}
	for ref := range set {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	if renderedDigests, err = collect("input_snapshots", "rendered_digest"); err != nil {
		return nil, nil, err
	}
	return refs, renderedDigests, nil
}

// tableExists reports whether a table is part of this database, so a query
// against a table added by a later migration can be skipped on an older file
// instead of failing.
func tableExists(ctx context.Context, q Querier, name string) (bool, error) {
	var n int64
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		return false, fmt.Errorf("sqlite: look up table %s: %w", name, err)
	}
	return n > 0, nil
}
