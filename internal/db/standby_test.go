package db

import (
	"errors"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
)

// Task intent: a migration that cannot be stopped keeps its spare, stops
// removal for safety and any further spare for its project, without holding up
// other projects. Once stopped, its spare is disposed of.
func TestStandbyKeepsAnUnstoppedMigration(t *testing.T) {
	var p Standbys
	defer p.Close()
	o := Options{
		MainRepoRoot: t.TempDir(), WorktreeRoot: t.TempDir(), Project: "shop",
		MainEnv: map[string]string{"DB_HOST": "127.0.0.1", "DB_PORT": "1", "DB_DATABASE": "shop"},
		Config:  config.DatabaseConfig{Mode: "mysql", MigrateCmd: "node migrate.js", EnvKey: "DB_DATABASE"},
	}
	refused := errors.New("access denied")
	answer, disposed := refused, 0
	p.keep(o.WorktreeRoot, &stuck{
		project: project{o.MainRepoRoot, o.Project},
		stop: func() error {
			if !p.mu.TryLock() {
				return errors.New("every project's pool is held during the stop")
			}
			p.mu.Unlock()
			return answer
		},
		dispose: func() { disposed++ },
	})
	err := p.CancelWorktree(o.WorktreeRoot)
	if !errors.Is(err, refused) || aperr.From(err).Code != "MIGRATION_STILL_RUNNING" || disposed != 0 {
		t.Fatalf("got %v, disposed %d", err, disposed)
	}
	sibling := o
	sibling.WorktreeRoot = t.TempDir()
	p.Refill(t.Context(), sibling)
	if p.projects != nil {
		t.Fatal("another spare was started beside the unstopped one")
	}
	answer = nil
	for range 2 {
		if err := p.CancelWorktree(o.WorktreeRoot); err != nil || disposed != 1 {
			t.Fatalf("got %v, disposed %d", err, disposed)
		}
	}
	p.Refill(t.Context(), sibling)
	if p.projects == nil {
		t.Fatal("no spare was started once it stopped")
	}
}
