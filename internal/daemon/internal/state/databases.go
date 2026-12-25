package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// One inventory of what arboveil created on a server, and the lease each used template is linked to.
const databaseSchemaSQL = `
CREATE TABLE IF NOT EXISTS db_owned(endpoint TEXT NOT NULL,name TEXT NOT NULL,base TEXT NOT NULL,identity TEXT NOT NULL,last_used INTEGER NOT NULL,holder TEXT NOT NULL,target TEXT NOT NULL,PRIMARY KEY(endpoint,name));
CREATE TABLE IF NOT EXISTS db_lease_templates(worktree_path TEXT PRIMARY KEY REFERENCES worktrees(worktree_path) ON DELETE CASCADE,endpoint TEXT NOT NULL,name TEXT NOT NULL);
`

// DBTarget is a base database arboveil has derived others from, with what it takes to reach it again
// after every worktree that used it is gone. It holds no credential.
type DBTarget struct {
	Endpoint     string   `json:"endpoint"`
	Base         string   `json:"base"`
	Mode         string   `json:"mode"`
	Project      string   `json:"project"`
	MainRepoPath string   `json:"main_repo_path"`
	Key          string   `json:"key"`
	ConfigPath   string   `json:"config_path"`
	Files        []string `json:"files"`
	ExplicitDSN  bool     `json:"explicit_dsn"`
}

// DBTargets returns how to reach each server and base that still has something in the inventory.
func (s *Store) DBTargets() ([]DBTarget, error) {
	// SQLite takes a bare column from the row MAX picks, so the newest settings win.
	rows, err := s.db.Query(`SELECT target,MAX(last_used) FROM db_owned GROUP BY endpoint,base ORDER BY endpoint,base`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DBTarget
	for rows.Next() {
		var raw string
		var at int64
		var t DBTarget
		if err := rows.Scan(&raw, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// RecordOwned keeps the evidence that arboveil created a database: its server, base, name and the
// server's own identifier for it. A name alone never shows that. holder is the daemon that made it.
func (s *Store) RecordOwned(ctx context.Context, t DBTarget, name, identity, holder string) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO db_owned(endpoint,name,base,identity,last_used,holder,target) VALUES(?,?,?,?,?,?,?)`, t.Endpoint, name, t.Base, identity, s.now().UnixNano(), holder, string(raw))
	return err
}

// Owned returns when a recorded database was last used, or false when this one was never recorded.
func (s *Store) Owned(ctx context.Context, endpoint, base, name, identity string) (time.Time, bool, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT last_used FROM db_owned WHERE endpoint=? AND base=? AND name=? AND identity=?`, endpoint, base, name, identity).Scan(&at)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	return time.Unix(0, at), err == nil, err
}

func (s *Store) TouchOwned(ctx context.Context, endpoint, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE db_owned SET last_used=? WHERE endpoint=? AND name=?`, s.now().UnixNano(), endpoint, name)
	return err
}

func (s *Store) ForgetOwned(ctx context.Context, endpoint, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM db_owned WHERE endpoint=? AND name=?`, endpoint, name)
	return err
}

// PinTemplate records the template the worktree's database was made from; an empty name means none.
func (s *Store) PinTemplate(ctx context.Context, worktreePath, endpoint, name string) error {
	if name == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM db_lease_templates WHERE worktree_path=?`, worktreePath)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO db_lease_templates(worktree_path,endpoint,name) VALUES(?,?,?) ON CONFLICT(worktree_path) DO UPDATE SET endpoint=excluded.endpoint,name=excluded.name`, worktreePath, endpoint, name)
	return err
}

func (s *Store) PinnedTemplates(endpoint string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT name FROM db_lease_templates WHERE endpoint=?`, endpoint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// HeldElsewhere lists what a base's inventory holds that another daemon than holder made.
func (s *Store) HeldElsewhere(endpoint, base, holder string) ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM db_owned WHERE endpoint=? AND base=? AND holder<>? ORDER BY name`, endpoint, base, holder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
