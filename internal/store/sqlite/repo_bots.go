package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Bot is a reusable AI role inside a project. `enabled` only affects future
// dispatches; disabling a bot never rewrites a version or an existing run.
type Bot struct {
	ID               string
	ProjectID        string
	Name             string
	Enabled          bool
	MaxConcurrency   int64
	CurrentVersionID *string
	Revision         int64
	CreatedAt        int64
	UpdatedAt        int64
	ArchivedAt       *int64
}

// BotVersion is one immutable version of a bot. The content is the JSON the
// caller validated; the digest makes the frozen content comparable.
type BotVersion struct {
	ID            string
	BotID         string
	ProjectID     string
	Number        int64
	ConfigJSON    string
	ContentDigest string
	CreatedBy     string
	CreatedAt     int64
}

// InsertBot stores a bot without a version; InsertBotVersion follows in the
// same transaction so a bot never exists without its first version.
func (s *Store) InsertBot(ctx context.Context, q Querier, b Bot) error {
	enabled := 0
	if b.Enabled {
		enabled = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO bots (id, project_id, name, enabled, max_concurrency, current_version_id,
		                   revision, created_at, updated_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.ProjectID, b.Name, enabled, b.MaxConcurrency, b.CurrentVersionID,
		b.Revision, b.CreatedAt, b.UpdatedAt, b.ArchivedAt)
	if err != nil {
		if isConstraintError(err, "bots.project_id", "bots.name") {
			return fmt.Errorf("%w: bot %q already exists in this project", ErrConflict, b.Name)
		}
		return fmt.Errorf("sqlite: insert bot: %w", err)
	}
	return nil
}

// Bot loads one bot.
func (s *Store) Bot(ctx context.Context, q Querier, id string) (*Bot, error) {
	row := q.QueryRowContext(ctx, botSelect+` WHERE id = ?`, id)
	b, err := scanBot(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read bot: %w", err)
	}
	return b, nil
}

// ListBots returns the bots of a project.
func (s *Store) ListBots(ctx context.Context, q Querier, projectID string) ([]Bot, error) {
	rows, err := q.QueryContext(ctx,
		botSelect+` WHERE project_id = ? ORDER BY created_at ASC, name ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bots: %w", err)
	}
	defer rows.Close()
	var out []Bot
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

const botSelect = `SELECT id, project_id, name, enabled, max_concurrency, current_version_id,
	revision, created_at, updated_at, archived_at FROM bots`

func scanBot(row scanner) (*Bot, error) {
	var (
		b        Bot
		enabled  int
		current  sql.NullString
		archived sql.NullInt64
	)
	if err := row.Scan(&b.ID, &b.ProjectID, &b.Name, &enabled, &b.MaxConcurrency, &current,
		&b.Revision, &b.CreatedAt, &b.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	b.Enabled = enabled == 1
	if current.Valid {
		v := current.String
		b.CurrentVersionID = &v
	}
	if archived.Valid {
		v := archived.Int64
		b.ArchivedAt = &v
	}
	return &b, nil
}

// InsertBotVersion appends a version. The table is append only, so the content
// of a version a preflight or a run referenced can never be edited.
func (s *Store) InsertBotVersion(ctx context.Context, q Querier, v BotVersion) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO bot_versions (id, bot_id, project_id, number, config_json, content_digest, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.BotID, v.ProjectID, v.Number, v.ConfigJSON, v.ContentDigest, v.CreatedBy, v.CreatedAt)
	if err != nil {
		if isConstraintError(err, "bot_versions.bot_id", "bot_versions.number") {
			return fmt.Errorf("%w: bot version number %d already exists", ErrConflict, v.Number)
		}
		return fmt.Errorf("sqlite: insert bot version: %w", err)
	}
	return nil
}

// InsertBotVersionMaterial records one material selection of a version.
func (s *Store) InsertBotVersionMaterial(ctx context.Context, q Querier, versionID, projectID, materialID string, required bool, ordinal int) error {
	req := 0
	if required {
		req = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO bot_version_materials (bot_version_id, project_id, material_id, required, ordinal)
		 VALUES (?, ?, ?, ?, ?)`, versionID, projectID, materialID, req, ordinal)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: material selection %s cannot be recorded", ErrConflict, materialID)
		}
		return fmt.Errorf("sqlite: insert bot version material: %w", err)
	}
	return nil
}

// SetBotCurrentVersion points the bot at one of its own versions. The trigger
// refuses a version of another bot.
func (s *Store) SetBotCurrentVersion(ctx context.Context, q Querier, botID, versionID string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE bots SET current_version_id = ?, revision = revision + 1, updated_at = ? WHERE id = ?`,
		versionID, now, botID)
	if err != nil {
		if isConstraintError(err, "current_version_id") {
			return fmt.Errorf("%w: version %s does not belong to this bot", ErrConflict, versionID)
		}
		return fmt.Errorf("sqlite: set bot current version: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetBotEnabled flips the enabled flag. It affects future dispatches only.
func (s *Store) SetBotEnabled(ctx context.Context, q Querier, botID string, enabled bool, expectRevision, now int64) error {
	value := 0
	if enabled {
		value = 1
	}
	res, err := q.ExecContext(ctx,
		`UPDATE bots SET enabled = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`, value, now, botID, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: set bot enabled: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStaleRevision
	}
	return nil
}

// SetBotMaxConcurrency changes the local scheduling ceiling of a bot. Like the
// enabled flag it only affects future dispatches: runs that already hold a slot
// keep it, and a run that is unknown or isolated still counts (§3.4).
func (s *Store) SetBotMaxConcurrency(ctx context.Context, q Querier, botID string, maxConcurrency, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE bots SET max_concurrency = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`, maxConcurrency, now, botID, expectRevision)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: max_concurrency must be greater than zero: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: set bot max concurrency: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStaleRevision
	}
	return nil
}

// BotVersion loads one version of a bot.
func (s *Store) BotVersion(ctx context.Context, q Querier, id string) (*BotVersion, error) {
	var v BotVersion
	err := q.QueryRowContext(ctx,
		`SELECT id, bot_id, project_id, number, config_json, content_digest, created_by, created_at
		   FROM bot_versions WHERE id = ?`, id).
		Scan(&v.ID, &v.BotID, &v.ProjectID, &v.Number, &v.ConfigJSON, &v.ContentDigest,
			&v.CreatedBy, &v.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read bot version: %w", err)
	}
	return &v, nil
}

// NextBotVersionNumber returns the number the next version of a bot gets.
func (s *Store) NextBotVersionNumber(ctx context.Context, q Querier, botID string) (int64, error) {
	var max sql.NullInt64
	if err := q.QueryRowContext(ctx,
		`SELECT max(number) FROM bot_versions WHERE bot_id = ?`, botID).Scan(&max); err != nil {
		return 0, fmt.Errorf("sqlite: next bot version number: %w", err)
	}
	if !max.Valid {
		return 1, nil
	}
	return max.Int64 + 1, nil
}

// ListBotVersions returns the versions of a bot, newest first.
func (s *Store) ListBotVersions(ctx context.Context, q Querier, botID string) ([]BotVersion, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, bot_id, project_id, number, config_json, content_digest, created_by, created_at
		   FROM bot_versions WHERE bot_id = ? ORDER BY number DESC`, botID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bot versions: %w", err)
	}
	defer rows.Close()
	var out []BotVersion
	for rows.Next() {
		var v BotVersion
		if err := rows.Scan(&v.ID, &v.BotID, &v.ProjectID, &v.Number, &v.ConfigJSON,
			&v.ContentDigest, &v.CreatedBy, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
