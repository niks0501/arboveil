package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
	"github.com/niks0501/arboveil/internal/onboarding"
)

// A refused operation used to tell automation it was safe to bypass the refusal.
// Exercise the JSON a caller sees, including the default fail-open hook path.
func TestE2E_RefusalAdvice(t *testing.T) {
	bin, home := buildTestBinary(t), t.TempDir()
	secret := "sk_live_" + strings.Repeat("x", 16)
	repo := filepath.Join(t.TempDir(), secret)
	runGitClean(t, t.TempDir(), "init", "-b", "main", repo)
	base := fmt.Sprintf(`version=2
project="orders"
[proxy]
port=%d
[env]
files=[".env"]
[deps]
strategy="none"
`, pickFreePort(t))
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), base)
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "orders")
	defer func() { runCLI(t, bin, repo, home, "daemon", "stop", "--json") }()
	checkout := func(t *testing.T, branch string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), branch)
		runGitClean(t, repo, "worktree", "add", "-b", branch, dir)
		return dir
	}
	stop := func(t *testing.T, dir, want string, args ...string) {
		t.Helper()
		exit, out, stderr := runCLI(t, bin, dir, home, append([]string{"--json"}, args...)...)
		if strings.Contains(out+stderr, secret) {
			t.Fatalf("%s exposed a credential", want)
		}
		var got struct {
			OK       *bool
			Code     string
			Bypassed bool
			Details  map[string]any
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || exit != 1 || got.OK == nil || *got.OK || got.Bypassed || got.Code != want || got.Details["fallback_safe"] != false || got.Details["recommended_mode"] != "stop" || got.Details["category"] != "safety_guard" {
			t.Fatalf("want %s stop, got exit %d: %s %s", want, exit, out, stderr)
		}
		t.Logf("%s: exit %d, %v", want, exit, got.Details)
	}
	t.Run("main", func(t *testing.T) {
		stop(t, repo, "WORKTREE_IS_MAIN", "wt", "rm", "main", "--force")
	})
	t.Run("Git check", func(t *testing.T) {
		dir := checkout(t, "unverified")
		index := runGitClean(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
		mustWriteFile(t, index, "corrupt index")
		stop(t, repo, "WORKTREE_GIT_CHECK_FAILED", "wt", "rm", "unverified")
	})
	t.Run("host", func(t *testing.T) {
		// Use two real checkout paths whose short DNS suffixes collide.
		root := gitwt.NormalizePath(t.TempDir())
		seen := map[string]string{}
		for i := range 1<<16 + 1 {
			dir := filepath.Join(root, fmt.Sprint(i))
			slug := gitwt.WorktreeSlug(dir, "feat-orders")
			if other := seen[slug]; other != "" {
				runGitClean(t, repo, "worktree", "add", "-b", "feat/orders", other)
				runGitClean(t, repo, "worktree", "add", "-b", "feat-orders", dir)
				var first struct{ OK bool }
				runJSON(t, bin, other, home, 0, &first, "hydrate")
				if !first.OK {
					t.Fatal("first host was not registered")
				}
				stop(t, dir, "SLUG_COLLISION", "hydrate")
				return
			}
			seen[slug] = dir
		}
		t.Fatal("no colliding checkout paths")
	})
	t.Run("Redis hook", func(t *testing.T) {
		dir := checkout(t, "cache")
		mustWriteFile(t, filepath.Join(repo, ".env"), "REDIS_URL=rediss://:"+secret+"@localhost:6379/0\n")
		mustWriteFile(t, filepath.Join(dir, "arboveil.toml"), base+"[guard]\nredis_isolate=true\nredis_mode=\"db\"\n")
		for range 3 {
			stop(t, dir, "REDIS_SLOTS_EXHAUSTED", "hook", "session-start", "--fail-open")
		}
		h := health.LoadHealth(home)
		if len(h.Failures) != 3 || len(h.Breakers) != 0 {
			t.Fatalf("safety failures affected breaker: %+v", h)
		}
		for _, f := range h.Failures {
			if f.Code != "REDIS_SLOTS_EXHAUSTED" || f.Category != "safety_guard" || strings.Contains(f.Message, secret) {
				t.Fatal("lost or unredacted Redis refusal")
			}
		}
		wt, err := gitwt.Detect(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := onboarding.ManageStartup(wt, home, "install", "claude"); err != nil {
			t.Fatal(err)
		}
		payload := fmt.Sprintf(`{"hook_event_name":"SessionStart","source":"startup","cwd":%q,"session_id":"s-refusal"}`, dir)
		exit, out, stderr := runCLIWithInput(t, bin, dir, home, payload, nil, "hook", "session-start", "claude", "--fail-open")
		if strings.Contains(out+stderr, secret) {
			t.Fatal("native startup hook exposed a credential")
		}
		if exit != 1 || strings.TrimSpace(out) != "" || !strings.Contains(stderr, "error [REDIS_SLOTS_EXHAUSTED]:") {
			t.Fatalf("native startup hook lost REDIS_SLOTS_EXHAUSTED stop: exit %d: %q %q", exit, out, stderr)
		}
		h = health.LoadHealth(home)
		if len(h.Breakers) != 0 {
			t.Fatalf("native startup safety refusal opened breaker: %+v", h.Breakers)
		}
	})
	t.Run("shadow and changed lease", func(t *testing.T) {
		dir := checkout(t, "reporting")
		mustWriteFile(t, filepath.Join(repo, ".env"), "SHADOW_DATABASE_URL=file:./shadow.db\n")
		mustWriteFile(t, filepath.Join(repo, "orders.sqlite"), "")
		cfg := filepath.Join(dir, "arboveil.toml")
		mustWriteFile(t, cfg, base+"[database]\nmode=\"sqlite-backup\"\ngolden_path=\"orders.sqlite\"\nenv_key=\"DATABASE_URL\"\n")
		var setup struct{ Database db.Result }
		runJSON(t, bin, dir, home, 0, &setup, "hydrate")
		shadow := envfile.ShadowName(setup.Database.DBPath)
		if err := os.Remove(shadow); err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, shadow, "unowned")
		stop(t, dir, "SHADOW_DB_NOT_OWNED", "exec", "--no-hydrate", "--", "git", "status")
		mustWriteFile(t, cfg, base+"[database]\nmode=\"none\"\n")
		stop(t, dir, "LEASE_CHANGED", "hydrate")
	})
}
