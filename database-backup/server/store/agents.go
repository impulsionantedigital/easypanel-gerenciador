package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

type Agent struct {
	ID        int64
	Name      string
	TokenHash []byte
	LastSeen  *time.Time
	Version   string
	Inventory []protocol.Connection
	Revoked   bool
}

const agentCols = `id, name, token_hash, last_seen, version, inventory, revoked`

type scanner interface{ Scan(...any) error }

func scanAgent(r scanner) (Agent, error) {
	var a Agent
	var ls sql.NullInt64
	var inv string
	var rev int
	if err := r.Scan(&a.ID, &a.Name, &a.TokenHash, &ls, &a.Version, &inv, &rev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Agent{}, ErrNotFound
		}
		return Agent{}, err
	}
	a.LastSeen = fromMs(ls)
	a.Revoked = rev != 0
	if err := json.Unmarshal([]byte(inv), &a.Inventory); err != nil {
		return Agent{}, err
	}
	return a, nil
}

func (s *Store) CreateAgent(name string, tokenHash []byte) (Agent, error) {
	res, err := s.db.Exec(`INSERT INTO agents (name, token_hash) VALUES (?, ?)`, name, tokenHash)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: agents.name") {
			return Agent{}, ErrConflict
		}
		return Agent{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Agent{}, err
	}
	return s.GetAgent(id)
}

func (s *Store) GetAgent(id int64) (Agent, error) {
	return scanAgent(s.db.QueryRow(`SELECT `+agentCols+` FROM agents WHERE id = ?`, id))
}

func (s *Store) AgentByTokenHash(h []byte) (Agent, error) {
	return scanAgent(s.db.QueryRow(`SELECT `+agentCols+` FROM agents WHERE token_hash = ?`, h))
}

func (s *Store) ListAgents() ([]Agent, error) {
	rows, err := s.db.Query(`SELECT ` + agentCols + ` FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) RevokeAgent(id int64) error { return s.RevokeAgentAt(id, time.Now()) }

// RevokeAgentAt revokes the agent and fails its pending jobs.
func (s *Store) RevokeAgentAt(id int64, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE agents SET revoked = 1 WHERE id = ?`, id)
	if err := affectedOrNotFound(res, err); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE jobs SET status = 'failed', error = 'agente revogado', finished_at = ?
		WHERE agent_id = ? AND status = 'pending'`, ms(now), id); err != nil {
		return err
	}
	return tx.Commit()
}

// TouchAgent records a heartbeat: last_seen is set to the current time.
func (s *Store) TouchAgent(id int64, version string, inv []protocol.Connection) error {
	return s.TouchAgentAt(id, version, inv, time.Now())
}

// TouchAgentAt is TouchAgent with an explicit clock.
func (s *Store) TouchAgentAt(id int64, version string, inv []protocol.Connection, now time.Time) error {
	if inv == nil {
		inv = []protocol.Connection{}
	}
	b, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE agents SET last_seen = ?, version = ?, inventory = ? WHERE id = ?`,
		ms(now), version, string(b), id)
	return affectedOrNotFound(res, err)
}

func affectedOrNotFound(res sql.Result, err error) error {
	if err != nil {
		return err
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
