package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Default tuning values from §3.1 and §3.4 of the implementation plan.
const (
	DefaultBusyTimeout   = 5 * time.Second
	DefaultMaxReadConns  = 4
	DefaultWriteAttempts = 3
	DefaultWriteBudget   = 5 * time.Second
)

// Config tunes one store instance. Zero values fall back to the defaults.
type Config struct {
	// Path is the database file. Only file backed stores are supported so a
	// temporary database can be inspected, backed up and restored.
	Path string
	// BusyTimeout is SQLite's own busy handler budget per statement.
	BusyTimeout time.Duration
	// MaxReadConns bounds the read pool ("读连接有限池化").
	MaxReadConns int
	// WriteAttempts bounds the retry loop of the serialized writer.
	WriteAttempts int
	// WriteBudget bounds the total time spent on one write transaction,
	// including retries.
	WriteBudget time.Duration
	// Now is the clock, UTC milliseconds are derived from it.
	Now func() time.Time
}

func (c Config) normalize() Config {
	if c.BusyTimeout <= 0 {
		c.BusyTimeout = DefaultBusyTimeout
	}
	if c.MaxReadConns <= 0 {
		c.MaxReadConns = DefaultMaxReadConns
	}
	if c.WriteAttempts <= 0 {
		c.WriteAttempts = DefaultWriteAttempts
	}
	if c.WriteBudget <= 0 {
		c.WriteBudget = DefaultWriteBudget
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// Store is one open control database.
//
// Two pools share the same file: a single connection writer that always starts
// an IMMEDIATE transaction, and a small read-only pool. Serializing writes in
// process keeps SQLite BUSY errors rare; the remaining cross-process contention
// is handled by the retry loop in WriteTx.
type Store struct {
	cfg   Config
	path  string
	write *sql.DB
	read  *sql.DB

	writeSem chan struct{}

	faultMu sync.Mutex
	fault   error
}

// Open creates (or opens) the database file and applies the connection
// pragmas. It does not migrate; call Migrate next.
func Open(cfg Config) (*Store, error) {
	cfg = cfg.normalize()
	if strings.TrimSpace(cfg.Path) == "" {
		return nil, errors.New("sqlite: empty database path")
	}
	abs, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve path: %w", err)
	}

	writeDB, err := sql.Open("sqlite", writeDSN(abs, cfg))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open writer: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	readDB, err := sql.Open("sqlite", readDSN(abs, cfg))
	if err != nil {
		writeDB.Close()
		return nil, fmt.Errorf("sqlite: open reader: %w", err)
	}
	readDB.SetMaxOpenConns(cfg.MaxReadConns)
	readDB.SetMaxIdleConns(cfg.MaxReadConns)
	readDB.SetConnMaxLifetime(0)

	// Open both pools eagerly so a broken file fails here rather than on the
	// first request.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := writeDB.PingContext(ctx); err != nil {
		writeDB.Close()
		readDB.Close()
		return nil, fmt.Errorf("sqlite: connect writer: %w", err)
	}
	if err := readDB.PingContext(ctx); err != nil {
		writeDB.Close()
		readDB.Close()
		return nil, fmt.Errorf("sqlite: connect reader: %w", err)
	}

	s := &Store{
		cfg:      cfg,
		path:     abs,
		write:    writeDB,
		read:     readDB,
		writeSem: make(chan struct{}, 1),
	}
	if err := s.ensureWAL(ctx); err != nil {
		writeDB.Close()
		readDB.Close()
		return nil, err
	}
	return s, nil
}

// ensureWAL switches the file to WAL once and records that the switch really
// happened, because a store that silently stayed in rollback journal mode would
// break the concurrent reader assumption.
func (s *Store) ensureWAL(ctx context.Context) error {
	var mode string
	if err := s.write.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("sqlite: read journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		if err := s.write.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
			return fmt.Errorf("sqlite: enable wal: %w", err)
		}
		if !strings.EqualFold(mode, "wal") {
			return fmt.Errorf("sqlite: wal unavailable, journal mode is %q", mode)
		}
	}
	return nil
}

// Path returns the absolute database file path.
func (s *Store) Path() string { return s.path }

// Clock returns the store clock in UTC milliseconds.
func (s *Store) Clock() func() time.Time { return s.cfg.Now }

// NowMS is the current time in UTC milliseconds.
func (s *Store) NowMS() int64 { return s.cfg.Now().UTC().UnixMilli() }

// Read returns the read-only pool. Every statement run on it is rejected by
// SQLite if it would write.
func (s *Store) Read() *sql.DB { return s.read }

// Close releases both pools.
func (s *Store) Close() error {
	var first error
	if err := s.read.Close(); err != nil {
		first = err
	}
	if err := s.write.Close(); err != nil && first == nil {
		first = err
	}
	return first
}

// Checkpoint truncates the WAL when the database is idle so read snapshots do
// not keep growing (§3.4 "监测 WAL 大小并在空闲 checkpoint").
func (s *Store) Checkpoint(ctx context.Context) error {
	rows, err := s.write.QueryContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	if err != nil {
		return fmt.Errorf("sqlite: wal checkpoint: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func writeDSN(path string, cfg Config) string {
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", cfg.BusyTimeout.Milliseconds()))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	return dsn(path, q)
}

func readDSN(path string, cfg Config) string {
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", cfg.BusyTimeout.Milliseconds()))
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "query_only(1)")
	q.Set("_txlock", "deferred")
	return dsn(path, q)
}

// dsn builds a SQLite file URI. Windows drive letters need the extra leading
// slash so the drive is not parsed as the URI authority.
func dsn(path string, q url.Values) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}
	return u.String()
}
