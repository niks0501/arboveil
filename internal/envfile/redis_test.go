package envfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// Intent (20+ parallel worktrees without Redis collisions): a redis, rediss or valkey URL moves to the leased database
// and keeps its credentials, host and options; database 0 is never written.
func TestRewriteRedisURL(t *testing.T) {
	for _, c := range []struct {
		raw  string
		db   int
		want string
	}{
		{"redis://127.0.0.1:6379", 3, "redis://127.0.0.1:6379/3"},
		{"redis://user:p%40ss@localhost:6379/0?protocol=3", 4, "redis://user:p%40ss@localhost:6379/4?protocol=3"},
		{"rediss://:secret@cache.example.com:6380/1", 15, "rediss://:secret@cache.example.com:6380/15"},
		{"valkey://localhost/2?db=2", 7, "valkey://localhost/7?db=7"},
		{"amqp://guest@localhost/", 3, "amqp://guest@localhost/"},
		{"redis://localhost/2", 0, "redis://localhost/2"},
		{"redis://localhost/2", 16, "redis://localhost/2"},
	} {
		if got, _ := RewriteRedisURL(c.raw, c.db); got != c.want {
			t.Errorf("RewriteRedisURL(%q, %d) = %q, want %q", c.raw, c.db, got, c.want)
		}
	}
}

// Intent (20+ parallel worktrees without Redis collisions): present URL and prefix keys are isolated, a worktree without
// a database of its own gets the av_<slug>_ prefix, and [env.rewrite] can read
// ${REDIS_URL}, ${REDIS_PREFIX} and ${WORKTREE_SLOT}.
func TestIsolateRedisKeys(t *testing.T) {
	const main = "REDIS_HOST=127.0.0.1\nREDIS_PASSWORD=null\nCELERY_BROKER_URL=redis://localhost:6379/0\n" +
		"CELERY_RESULT_BACKEND=db+postgresql://localhost/app\nBULLMQ_PREFIX=bull\nSIDEKIQ_REDIS_URL=redis://127.0.0.1:6380/0\n"
	cfg := &config.Config{
		Env: config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "copy-safe", Rewrite: map[string]string{
			"APP_QUEUE":  "${REDIS_URL}",
			"APP_PREFIX": "${REDIS_PREFIX}",
			"APP_SLOT":   "${WORKTREE_SLOT}",
		}},
		Guard: config.GuardConfig{RedisIsolate: true},
	}
	for _, c := range []struct {
		name string
		db   int
		mode string
		want map[string]string
	}{
		{"own database", 5, "db", map[string]string{
			"REDIS_DB": "5", "CELERY_BROKER_URL": "redis://localhost:6379/5", "APP_QUEUE": "redis://127.0.0.1:6379/5",
			"CELERY_RESULT_BACKEND": "db+postgresql://localhost/app", "BULLMQ_PREFIX": "av_feat_x_",
			"REDIS_PREFIX": "", "APP_PREFIX": "av_feat_x_", "APP_SLOT": "22",
			// The queue on another server is not the leased one.
			"SIDEKIQ_REDIS_URL": "redis://127.0.0.1:6380/0",
		}},
		{"prefix only", 0, "prefix", map[string]string{
			"REDIS_DB": "", "CELERY_BROKER_URL": "redis://localhost:6379/0", "APP_QUEUE": "redis://127.0.0.1:6379",
			"BULLMQ_PREFIX": "av_feat_x_", "REDIS_PREFIX": "av_feat_x_", "CACHE_PREFIX": "av_feat_x_",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mainDir, wtDir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(mainDir, ".env"), []byte(main), 0o600); err != nil {
				t.Fatal(err)
			}
			rctx := RewriteContext{WorktreeSlug: "feat-x", RedisDB: c.db, RedisEndpoint: "127.0.0.1:6379", RedisMode: c.mode, WorktreeSlot: 22}
			if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, rctx, redact.NewMasker()); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(wtDir, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			doc := Parse(string(raw))
			for k, want := range c.want {
				if got, _ := doc.Get(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

// Intent (numbered settings and cleanup reach only the leased server): a server
// is identified only when a URL or REDIS_HOST names it, its address is the one
// dialed, and databases belong to the server that was named with them.
func TestReadRedisIdentifiesTheServer(t *testing.T) {
	for _, c := range []struct {
		env        map[string]string
		endpoint   string
		identified bool
	}{
		{map[string]string{"REDIS_HOST": "localhost", "REDIS_PORT": "06380"}, "127.0.0.1:6380", true},
		{map[string]string{"REDIS_URL": "redis://[::1]:6379"}, "[::1]:6379", true},
		{map[string]string{"REDIS_HOST": "127.0.0.2"}, "127.0.0.2:6379", true},
		{map[string]string{"REDIS_PREFIX": "app_"}, "127.0.0.1:6379", false},
		{map[string]string{"REDIS_URL": "127.0.0.1:6379/x y"}, "127.0.0.1:6379", false},
		{map[string]string{"REDIS_URL": "redis://[::1", "REDIS_HOST": "127.0.0.1"}, "127.0.0.1:6379", false},
		{map[string]string{"MIRROR": "redis://cache.example.com:6379/2"}, "127.0.0.1:6379", false},
		// The endpoint is stored and shown, so a password pasted here must not become one.
		{map[string]string{"REDIS_HOST": "redis://user:secret@127.0.0.1:6380"}, "127.0.0.1:6379", false},
		{map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_PORT": "secret@6380"}, "127.0.0.1:6379", false},
	} {
		if got := ReadRedis(c.env); got.Endpoint != c.endpoint || got.Identified != c.identified {
			t.Errorf("%v: %s identified %v, want %s %v", c.env, got.Endpoint, got.Identified, c.endpoint, c.identified)
		}
	}
	split := ReadRedis(map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_DB": "3", "MIRROR": "redis://127.0.0.1:6380/5"})
	if got := split.DatabasesOn("[::1]:6379"); len(got) != 1 || !got[3] {
		t.Errorf("databases on port 6379: %v", got)
	}
	if got := split.DatabasesOn("127.0.0.1:6380"); len(got) != 1 || !got[5] {
		t.Errorf("databases on port 6380: %v", got)
	}
	other := map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_URL": "redis://127.0.0.1:6380/0"}
	if LeaseServes(other, "127.0.0.1:6380") || LeaseServes(other, "127.0.0.1:6379") {
		t.Error("REDIS_DB would reach two servers under one lease")
	}
}
