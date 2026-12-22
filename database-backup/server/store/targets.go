package store

import (
	"database/sql"
	"errors"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

type Target struct {
	ID, AgentID          int64
	Connection, Database string
	DBType               protocol.DBType
	Enabled              bool
	Cron, FolderTpl      string
	Retention            int
	Missing              bool
}

const targetCols = `id, agent_id, connection, database, db_type, enabled, cron, folder_tpl, retention, missing`

func scanTarget(r scanner) (Target, error) {
	var t Target
	var en, miss int
	var typ string
	if err := r.Scan(&t.ID, &t.AgentID, &t.Connection, &t.Database, &typ, &en, &t.Cron, &t.FolderTpl, &t.Retention, &miss); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Target{}, ErrNotFound
		}
		return Target{}, err
	}
	t.DBType = protocol.DBType(typ)
	t.Enabled, t.Missing = en != 0, miss != 0
	return t, nil
}

// SyncTargets reconciles targets with an agent inventory. New databases get
// defaults; targets no longer reported are marked Missing and restored when
// they reappear. Connections reporting an Error have unknown inventory, so
// their targets are left untouched.
func (s *Store) SyncTargets(agentID int64, inv []protocol.Connection) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	errConns := map[string]bool{}
	present := map[[2]string]bool{}
	for _, c := range inv {
		if c.Error != "" {
			errConns[c.Name] = true
			continue
		}
		for _, d := range c.Databases {
			present[[2]string{c.Name, d}] = true
			if _, err := tx.Exec(`INSERT INTO targets (agent_id, connection, database, db_type) VALUES (?,?,?,?)
				ON CONFLICT (agent_id, connection, database) DO UPDATE SET missing = 0, db_type = excluded.db_type`,
				agentID, c.Name, d, string(c.Type)); err != nil {
				return err
			}
		}
	}
	rows, err := tx.Query(`SELECT id, connection, database FROM targets WHERE agent_id = ?`, agentID)
	if err != nil {
		return err
	}
	var gone []int64
	for rows.Next() {
		var id int64
		var c, d string
		if err := rows.Scan(&id, &c, &d); err != nil {
			rows.Close()
			return err
		}
		if !errConns[c] && !present[[2]string{c, d}] {
			gone = append(gone, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range gone {
		if _, err := tx.Exec(`UPDATE targets SET missing = 1 WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListTargets() ([]Target, error) {
	rows, err := s.db.Query(`SELECT ` + targetCols + ` FROM targets ORDER BY agent_id, connection, database`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetTarget(id int64) (Target, error) {
	return scanTarget(s.db.QueryRow(`SELECT `+targetCols+` FROM targets WHERE id = ?`, id))
}

// UpdateTarget updates the user-editable fields (enabled, cron, folder, retention).
func (s *Store) UpdateTarget(t Target) error {
	res, err := s.db.Exec(`UPDATE targets SET enabled = ?, cron = ?, folder_tpl = ?, retention = ? WHERE id = ?`,
		b2i(t.Enabled), t.Cron, t.FolderTpl, t.Retention, t.ID)
	return affectedOrNotFound(res, err)
}
