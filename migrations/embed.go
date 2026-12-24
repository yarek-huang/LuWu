// Package migrations holds the append-only SQLite schema migrations for the
// personal LuWu control service. Migrations are embedded so a single binary can
// upgrade an existing data directory without shipping loose files.
package migrations

import "embed"

// FS contains every `*.sql` migration file. File names must be of the form
// `<version>_<name>.sql`, for example `0001_control_entry.sql`.
//
//go:embed *.sql
var FS embed.FS
