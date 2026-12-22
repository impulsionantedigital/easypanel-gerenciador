// Package store is the central server's SQLite persistence layer.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go driver, registers "sqlite"
)

var (
	// ErrNotFound is returned by every Get*/lookup when the row does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict is returned when a state transition is not allowed.
	ErrConflict = errors.New("store: conflict")
	// ErrInvalid is returned for invalid input values.
	ErrInvalid = errors.New("store: invalid")
)

const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusSuccess = "success"
	StatusFailed  = "failed"
	StatusExpired = "expired"
)

// Store wraps the SQLite database.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	u := url.URL{Scheme: "file", Opaque: strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(path), RawQuery: q.Encode()}
	dsn := u.String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// A single connection serializes all access, which keeps claims atomic.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

var migrations = []string{`
CREATE TABLE agents (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  token_hash BLOB NOT NULL UNIQUE,
  last_seen INTEGER,
  version TEXT NOT NULL DEFAULT '',
  inventory TEXT NOT NULL DEFAULT '[]',
  revoked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE targets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  agent_id INTEGER NOT NULL REFERENCES agents(id),
  connection TEXT NOT NULL,
  database TEXT NOT NULL,
  db_type TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 0,
  cron TEXT NOT NULL DEFAULT '0 2 * * *',
  folder_tpl TEXT NOT NULL DEFAULT '',
  retention INTEGER NOT NULL DEFAULT 7,
  missing INTEGER NOT NULL DEFAULT 0,
  UNIQUE (agent_id, connection, database)
);
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  agent_id INTEGER NOT NULL REFERENCES agents(id),
  target_id INTEGER REFERENCES targets(id),
  kind TEXT NOT NULL,
  connection TEXT NOT NULL,
  database TEXT NOT NULL,
  s3_key TEXT NOT NULL DEFAULT '',
  meta TEXT NOT NULL DEFAULT 'null',
  status TEXT NOT NULL DEFAULT 'pending',
  trigger TEXT NOT NULL DEFAULT 'manual',
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  finished_at INTEGER,
  last_activity INTEGER,
  size_bytes INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '',
  log TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  deleted_at INTEGER
);
CREATE INDEX jobs_claim ON jobs (agent_id, status, id);
CREATE INDEX jobs_created ON jobs (created_at);
CREATE INDEX jobs_target ON jobs (target_id, status);
`, `
ALTER TABLE jobs ADD COLUMN acked INTEGER NOT NULL DEFAULT 0;
`, `
CREATE UNIQUE INDEX agents_name_unique ON agents (name);
`}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	err := s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&cur)
	if err != nil {
		return err
	}
	for i := cur; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func ms(t time.Time) int64 { return t.UTC().UnixMilli() }

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ms(*t)
}

func fromMs(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.UnixMilli(n.Int64).UTC()
	return &t
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// BackupTo writes a consistent copy of the database to path (which must not
// exist) using VACUUM INTO.
func (s *Store) BackupTo(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}
