package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const databaseSchemaSQL = `
CREATE TABLE IF NOT EXISTS db_targets(endpoint TEXT NOT NULL,base TEXT NOT NULL,target TEXT NOT NULL,PRIMARY KEY(endpoint,base));
CREATE TABLE IF NOT EXISTS db_templates(endpoint TEXT NOT NULL,name TEXT NOT NULL,last_used INTEGER NOT NULL,PRIMARY KEY(endpoint,name));
CREATE TABLE IF NOT EXISTS db_lease_templates(worktree_path TEXT PRIMARY KEY REFERENCES worktrees(worktree_path) ON DELETE CASCADE,name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS db_warm(endpoint TEXT NOT NULL,base TEXT NOT NULL,name TEXT NOT NULL,owner TEXT NOT NULL,PRIMARY KEY(endpoint,name));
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

func (s *Store) TrackDBTarget(ctx context.Context, t DBTarget) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO db_targets(endpoint,base,target) VALUES(?,?,?) ON CONFLICT(endpoint,base) DO UPDATE SET target=excluded.target`, t.Endpoint, t.Base, string(raw))
	return err
}

func (s *Store) DBTargets() ([]DBTarget, error) {
	rows, err := s.db.Query(`SELECT target FROM db_targets ORDER BY endpoint,base`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DBTarget
	for rows.Next() {
		var raw string
		var t DBTarget
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UseTemplate records that the worktree's database came from a template just now.
func (s *Store) UseTemplate(ctx context.Context, worktreePath, endpoint, name string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO db_templates(endpoint,name,last_used) VALUES(?,?,?) ON CONFLICT(endpoint,name) DO UPDATE SET last_used=excluded.last_used`, endpoint, name, time.Now().Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO db_lease_templates(worktree_path,name) VALUES(?,?) ON CONFLICT(worktree_path) DO UPDATE SET name=excluded.name`, worktreePath, name)
	return err
}

// SeeTemplate returns when a template was last used, taking one never recorded as used now.
func (s *Store) SeeTemplate(ctx context.Context, endpoint, name string, record bool) (time.Time, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT last_used FROM db_templates WHERE endpoint=? AND name=?`, endpoint, name).Scan(&at)
	if err == sql.ErrNoRows {
		at, err = time.Now().Unix(), nil
		if record {
			_, err = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO db_templates(endpoint,name,last_used) VALUES(?,?,?)`, endpoint, name, at)
		}
	}
	return time.Unix(at, 0), err
}

func (s *Store) ForgetTemplate(ctx context.Context, endpoint, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM db_templates WHERE endpoint=? AND name=?`, endpoint, name)
	return err
}

// LeaseTemplates lists the templates a current lease was made from.
func (s *Store) LeaseTemplates() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT name FROM db_lease_templates`)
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

// RecordWarm notes a spare database before it is created, with the daemon that holds it.
func (s *Store) RecordWarm(ctx context.Context, endpoint, base, name, owner string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO db_warm(endpoint,base,name,owner) VALUES(?,?,?,?)`, endpoint, base, name, owner)
	return err
}

// WarmSpares maps the spares recorded for a base to the daemon that made each.
func (s *Store) WarmSpares(endpoint, base string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT name,owner FROM db_warm WHERE endpoint=? AND base=?`, endpoint, base)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			return nil, err
		}
		out[name] = owner
	}
	return out, rows.Err()
}

func (s *Store) ForgetWarm(ctx context.Context, endpoint, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM db_warm WHERE endpoint=? AND name=?`, endpoint, name)
	return err
}
