package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

const maxLogBytes = 2 << 20
const truncMarker = "[...log truncado...]\n"

type Job struct {
	ID, AgentID                         int64
	TargetID                            *int64
	Kind                                protocol.JobKind
	Connection, Database, S3Key         string
	Meta                                map[string]string
	Status                              string
	Trigger                             string // schedule|manual
	CreatedAt                           time.Time
	StartedAt, FinishedAt, LastActivity *time.Time
	SizeBytes                           int64
	Sha256                              string
	Log, Error                          string
	DeletedAt                           *time.Time
}

type JobFilter struct {
	AgentID, TargetID *int64
	Status, Kind      string
	From, To          *time.Time
	Limit, Offset     int
}

const jobCols = `id, agent_id, target_id, kind, connection, database, s3_key, meta, status, trigger,
 created_at, started_at, finished_at, last_activity, size_bytes, sha256, log, error, deleted_at`

func scanJob(r scanner) (Job, error) {
	var j Job
	var tid, created, st, fin, la, del sql.NullInt64
	var kind, meta string
	if err := r.Scan(&j.ID, &j.AgentID, &tid, &kind, &j.Connection, &j.Database, &j.S3Key, &meta, &j.Status, &j.Trigger,
		&created, &st, &fin, &la, &j.SizeBytes, &j.Sha256, &j.Log, &j.Error, &del); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrNotFound
		}
		return Job{}, err
	}
	if tid.Valid {
		v := tid.Int64
		j.TargetID = &v
	}
	j.Kind = protocol.JobKind(kind)
	if err := json.Unmarshal([]byte(meta), &j.Meta); err != nil {
		return Job{}, err
	}
	j.CreatedAt = time.UnixMilli(created.Int64).UTC()
	j.StartedAt, j.FinishedAt, j.LastActivity, j.DeletedAt = fromMs(st), fromMs(fin), fromMs(la), fromMs(del)
	return j, nil
}

// CreateJob inserts a pending job. If Meta is non-nil, Meta["job-id"] is set
// to the new id within the same transaction. CreatedAt defaults to now.
func (s *Store) CreateJob(j Job) (Job, error) {
	if j.Status == "" {
		j.Status = StatusPending
	}
	if j.Trigger == "" {
		j.Trigger = "manual"
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = time.Now()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	var meta []byte
	if j.Meta != nil {
		if meta, err = json.Marshal(j.Meta); err != nil {
			return Job{}, err
		}
	} else {
		meta = []byte("null")
	}
	var tid any
	if j.TargetID != nil {
		tid = *j.TargetID
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO jobs (agent_id, target_id, kind, connection, database, s3_key, meta, status, trigger, created_at, size_bytes, sha256)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		j.AgentID, tid, string(j.Kind), j.Connection, j.Database, j.S3Key, string(meta), j.Status, j.Trigger, ms(j.CreatedAt), j.SizeBytes, j.Sha256).Scan(&id); err != nil {
		return Job{}, err
	}
	if j.Meta != nil {
		cp := make(map[string]string, len(j.Meta)+1)
		for k, v := range j.Meta {
			cp[k] = v
		}
		cp["job-id"] = strconv.FormatInt(id, 10)
		b, err := json.Marshal(cp)
		if err != nil {
			return Job{}, err
		}
		if _, err := tx.Exec(`UPDATE jobs SET meta = $1 WHERE id = $2`, string(b), id); err != nil {
			return Job{}, err
		}
	}
	out, err := scanJob(tx.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id = $1`, id))
	if err != nil {
		return Job{}, err
	}
	return out, tx.Commit()
}

func (s *Store) GetJob(id int64) (Job, error) {
	return scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id = $1`, id))
}

// ClaimNextJob atomically moves the oldest eligible pending job of the agent
// to running. A job is ineligible while the same (agent, connection) already
// has a running job. Returns nil, nil if nothing is claimable. Claims of the
// same agent are serialized by an advisory lock, so two concurrent claims
// never start two jobs on one connection.
func (s *Store) ClaimNextJob(agentID int64, now time.Time) (*Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockAgent(tx, agentID); err != nil {
		return nil, err
	}
	// FOR SHARE conflicts with RevokeAgentAt's row update: a revocation either
	// commits first (seen here) or waits until this claim commits.
	var revoked bool
	if err := tx.QueryRow(`SELECT revoked FROM agents WHERE id = $1 FOR SHARE`, agentID).Scan(&revoked); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if revoked {
		return nil, nil
	}
	// The outer status check is re-evaluated on the latest row version, so a
	// job expired or failed concurrently is not flipped back to running.
	row := tx.QueryRow(`UPDATE jobs SET status = 'running', started_at = $1, last_activity = $1
		WHERE status = 'pending' AND id = (SELECT p.id FROM jobs p WHERE p.agent_id = $2 AND p.status = 'pending'
			AND NOT EXISTS (SELECT 1 FROM jobs r WHERE r.agent_id = p.agent_id AND r.connection = p.connection AND r.status = 'running')
			ORDER BY p.created_at, p.id LIMIT 1)
		RETURNING `+jobCols, ms(now), agentID)
	j, err := scanJob(row)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

// StartJob refreshes last_activity of a running job owned by agentID.
func (s *Store) StartJob(agentID, id int64, now time.Time) error {
	res, err := s.db.Exec(`UPDATE jobs SET last_activity = $1, acked = TRUE WHERE id = $2 AND agent_id = $3 AND status = 'running'`, ms(now), id, agentID)
	if err != nil {
		return err
	}
	return s.runningResult(res, agentID, id)
}

// RequeueUnacked returns running jobs that were claimed before claimedBefore
// and never acknowledged via StartJob to pending (the claim response was lost).
func (s *Store) RequeueUnacked(claimedBefore, now time.Time) (int, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = 'pending', started_at = NULL, last_activity = NULL
		WHERE status = 'running' AND NOT acked AND started_at < $1`, ms(claimedBefore))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// runningResult maps a zero-row update to ErrNotFound (missing or another
// agent's job) or ErrConflict (job not running).
func (s *Store) runningResult(res sql.Result, agentID, id int64) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var owner int64
	if err := s.db.QueryRow(`SELECT agent_id FROM jobs WHERE id = $1`, id).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if owner != agentID {
		return ErrNotFound
	}
	return ErrConflict
}

// AppendLog appends text to the log of a running job owned by agentID (capped
// at 2 MiB keeping the tail) and updates last_activity.
func (s *Store) AppendLog(agentID, id int64, text string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur, status string
	var owner int64
	if err := tx.QueryRow(`SELECT log, status, agent_id FROM jobs WHERE id = $1 FOR UPDATE`, id).Scan(&cur, &status, &owner); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if owner != agentID {
		return ErrNotFound
	}
	if status != StatusRunning {
		return ErrConflict
	}
	cur += text
	if len(cur) > maxLogBytes {
		cur = strings.TrimPrefix(cur, truncMarker)
		tail := cur[len(cur)-(maxLogBytes-len(truncMarker)):]
		for len(tail) > 0 && !utf8.RuneStart(tail[0]) { // don't start mid-rune
			tail = tail[1:]
		}
		cur = truncMarker + tail
	}
	res, err := tx.Exec(`UPDATE jobs SET log = $1, last_activity = $2 WHERE id = $3 AND agent_id = $4 AND status = 'running'`, cur, ms(now), id, agentID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return tx.Commit()
}

// FinishJob finishes a running job owned by agentID. fin.Status must be
// success or failed (else ErrInvalid); a non-running job is ErrConflict.
func (s *Store) FinishJob(agentID, id int64, fin protocol.JobFinish, now time.Time) error {
	if fin.Status != protocol.StatusSuccess && fin.Status != protocol.StatusFailed {
		return ErrInvalid
	}
	res, err := s.db.Exec(`UPDATE jobs SET status = $1, finished_at = $2, last_activity = $2, size_bytes = $3, error = $4, sha256 = COALESCE(NULLIF($5::text, ''), sha256)
		WHERE id = $6 AND agent_id = $7 AND status = 'running'`,
		string(fin.Status), ms(now), fin.SizeBytes, fin.Error, fin.Sha256, id, agentID)
	if err != nil {
		return err
	}
	return s.runningResult(res, agentID, id)
}

func (s *Store) ListJobs(f JobFilter) ([]Job, error) {
	var w []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		w = append(w, cond+" $"+strconv.Itoa(len(args)))
	}
	if f.AgentID != nil {
		add("agent_id =", *f.AgentID)
	}
	if f.TargetID != nil {
		add("target_id =", *f.TargetID)
	}
	if f.Status != "" {
		add("status =", f.Status)
	}
	if f.Kind != "" {
		add("kind =", f.Kind)
	}
	if f.From != nil {
		add("created_at >=", ms(*f.From))
	}
	if f.To != nil {
		add("created_at <=", ms(*f.To))
	}
	q := `SELECT ` + jobCols + ` FROM jobs`
	if len(w) > 0 {
		q += ` WHERE ` + strings.Join(w, " AND ")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	off := f.Offset
	if off < 0 {
		off = 0
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args)+1) + ` OFFSET $` + strconv.Itoa(len(args)+2)
	args = append(args, limit, off)
	return s.queryJobs(q, args...)
}

func (s *Store) queryJobs(q string, args ...any) ([]Job, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) HasActiveBackup(targetID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE target_id = $1 AND kind = 'backup' AND status IN ('pending','running')`, targetID).Scan(&n)
	return n > 0, err
}

// ExpirePending marks pending jobs created before olderThan as expired, but
// only when their agent is offline (never seen, or last seen before
// seenBefore). Jobs waiting behind a running job of an online agent stay pending.
func (s *Store) ExpirePending(olderThan, seenBefore, now time.Time) (int, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = 'expired', finished_at = $1
		WHERE status = 'pending' AND created_at < $2
		AND agent_id IN (SELECT id FROM agents WHERE last_seen IS NULL OR last_seen < $3)`, ms(now), ms(olderThan), ms(seenBefore))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// FailStale fails running jobs whose last activity is before inactiveSince.
func (s *Store) FailStale(inactiveSince, now time.Time) (int, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = 'failed', error = 'agente parou de responder', finished_at = $1
		WHERE status = 'running' AND COALESCE(last_activity, started_at, created_at) < $2`, ms(now), ms(inactiveSince))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Store) SuccessfulBackups(targetID int64) ([]Job, error) {
	return s.queryJobs(`SELECT `+jobCols+` FROM jobs WHERE target_id = $1 AND kind = 'backup' AND status = 'success' AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC`, targetID)
}

func (s *Store) MarkDeleted(id int64, now time.Time) error {
	res, err := s.db.Exec(`UPDATE jobs SET deleted_at = $1 WHERE id = $2`, ms(now), id)
	return affectedOrNotFound(res, err)
}

// FailUnverified marks a successful job as failed because its backup could not
// be verified in S3. It is a no-op error (ErrConflict) unless status is success.
func (s *Store) FailUnverified(id int64, reason string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE jobs SET status = 'failed', error = $1 WHERE id = $2 AND status = 'success'`,
		"backup não verificado no S3: "+reason, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, gerr := s.GetJob(id); gerr != nil {
			return gerr
		}
		return ErrConflict
	}
	return nil
}
