// Package store is the central server's PostgreSQL persistence layer.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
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

// Store wraps the PostgreSQL database.
type Store struct {
	db *sql.DB
}

// Open connects to the PostgreSQL database at dsn (a postgres:// URL or a
// key=value string), waiting up to 60s for it to accept connections, and
// applies migrations.
func Open(dsn string) (*Store, error) {
	return OpenContext(context.Background(), dsn, 60*time.Second)
}

// OpenContext is Open with an explicit context and connection wait.
func OpenContext(ctx context.Context, dsn string, wait time.Duration) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := ping(ctx, db, wait); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: conectar: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	return s, nil
}

// ping retries until the database answers or wait elapses (the database
// container may start after the central).
func ping(ctx context.Context, db *sql.DB, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := db.PingContext(pctx)
		cancel()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrationLock is the advisory lock key that serializes migrations between
// central instances starting at the same time.
const migrationLock = 0x6462_6261_636b // "dbback"

var migrations = []string{`
CREATE TABLE agents (
  id BIGSERIAL PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  token_hash BYTEA NOT NULL UNIQUE,
  last_seen BIGINT,
  version TEXT NOT NULL DEFAULT '',
  inventory TEXT NOT NULL DEFAULT '[]',
  revoked BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE TABLE targets (
  id BIGSERIAL PRIMARY KEY,
  agent_id BIGINT NOT NULL REFERENCES agents(id),
  connection TEXT NOT NULL,
  database TEXT NOT NULL,
  db_type TEXT NOT NULL DEFAULT '',
  enabled BOOLEAN NOT NULL DEFAULT FALSE,
  cron TEXT NOT NULL DEFAULT '0 2 * * *',
  folder_tpl TEXT NOT NULL DEFAULT '',
  retention INTEGER NOT NULL DEFAULT 7,
  missing BOOLEAN NOT NULL DEFAULT FALSE,
  UNIQUE (agent_id, connection, database)
);
CREATE TABLE jobs (
  id BIGSERIAL PRIMARY KEY,
  agent_id BIGINT NOT NULL REFERENCES agents(id),
  target_id BIGINT REFERENCES targets(id),
  kind TEXT NOT NULL,
  connection TEXT NOT NULL,
  database TEXT NOT NULL,
  s3_key TEXT NOT NULL DEFAULT '',
  meta TEXT NOT NULL DEFAULT 'null',
  status TEXT NOT NULL DEFAULT 'pending',
  trigger TEXT NOT NULL DEFAULT 'manual',
  created_at BIGINT NOT NULL,
  started_at BIGINT,
  finished_at BIGINT,
  last_activity BIGINT,
  size_bytes BIGINT NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '',
  log TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  deleted_at BIGINT,
  acked BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX jobs_claim ON jobs (agent_id, status, id);
CREATE INDEX jobs_created ON jobs (created_at);
CREATE INDEX jobs_target ON jobs (target_id, status);
`}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("versão do esquema %d é mais nova que esta central (%d)", cur, len(migrations))
	}
	for i := cur; i < len(migrations); i++ {
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("migração %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES ($1)`, i+1); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// lockAgent serializes, within tx, the job state changes of one agent (claims
// must see each other's running jobs).
func lockAgent(tx *sql.Tx, agentID int64) error {
	_, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, $2)`, int32(1), int32(agentID))
	return err
}

// isUniqueViolation reports whether err is a unique violation of constraint.
func isUniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == constraint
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
