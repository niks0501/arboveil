# arboveil

**Isolated local runtime and verification plane for parallel git worktrees.**

`arboveil` is a single static Go binary with an on-demand local daemon (`arboveil daemon`) that turns every `git worktree` into an isolated local preview environment — eliminating port collisions, `localhost` cookie bleed, NTFS junction data-loss hazards, zombie dev servers, shared database corruption, and blind HTTP 500 debugging.

## Core capabilities (v0.1 Core Runtime Plane)

- **Named `*.localhost` Reverse Proxy (`:1355`)**: Routes `http://<wt-slug>.<project>.localhost:1355` and `http://<service>.<wt-slug>.<project>.localhost:1355` to OS-assigned ephemeral `127.0.0.1:0` ports bound at service launch. Supports HTTP/1.1, HTTP/2, SSE, and WebSocket / Vite HMR upgrades with full RFC 6265 browser cookie isolation.
- **Proxy Flight Recorder**: Retains the last 200 requests per worktree with response snippets on 4xx/5xx and correlated backend `stderr` lines exposed via `arboveil trace --errors --json`.
- **OS-Enforced Process Supervisor & Orphan GC**: Launches worktree service trees inside Win32 Job Objects (`CreateJobObjectW` + `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, assigned while suspended to eliminate spawn races) on Windows and POSIX process groups (`setpgid`) on macOS/Linux. Waits for `http://`, `tcp://`, or `regex:` readiness probes and automatically reaps orphaned worktrees against `git worktree list --porcelain`.
- **SQLite WAL State Store**: Persists leases, routes, DB clones, and isolated `REDIS_DB` slots (`1..15`) in `~/.arboveil/state.db` (or `$ARBOVEIL_HOME/state.db`) with `PRAGMA journal_mode=WAL` and `busy_timeout`.
- **Three-Tier Safe Dependency Engine**:
  1. Native offline store linking (`pnpm`, `bun`, `uv`)
  2. OS Copy-on-Write reflinks (APFS, Btrfs/XFS; Windows volumes fall back to Tier 3)
  3. Immutable lockfile-hashed read-only pool in `~/.arboveil/deps/<dep>-<sha256>/<dep>/` on NTFS (never linked to the main repository), protected by Windows deny-write ACLs on pool directories and files (and `0555`/`0444` modes on POSIX) so tools attempting to write into shared packages fail loudly instead of mutating sibling worktrees. Storing packages under a literal `node_modules/` directory lets Node resolve hoisted sibling dependencies through junction realpaths, while each worktree gets a real `node_modules/` directory with package entry links so `node_modules/.vite` and `node_modules/.cache` remain natively writable per worktree alongside `.next/cache`, `bootstrap/cache`, `public/hot`, and `storage/`. Composer `vendor/` uses the same entry-link layout with real per-worktree copies of `vendor/autoload.php`, `vendor/composer/`, and `vendor/bin/` so `App\` classes resolve to the active worktree. `arboveil clean` unlinks junctions via native Win32 `RemoveDirectoryW` without traversal.
- **Golden-Template Database Cloning & Side-Effect Guard**:
  - SQLite Online Backup API (`sqlite-backup`, WAL-safe)
  - PostgreSQL schema-hash template cloning (`pg-template`, `CREATE DATABASE ... WITH TEMPLATE`)
  - MySQL / MariaDB isolated databases (`mysql-pool` / `mysql-schema`)
  - Instant reset via `arboveil db reset --json`
  - Embedded local SMTP server (`MAIL_PORT`) and HTTP webhook catcher exposed at `http://inbox.<wt-slug>.<project>.localhost:1355` (browser UI and host route), at `http://127.0.0.1:1355/_arboveil/inbox/<project>/<wt-slug>/webhook` (injected as `ARBOVEIL_WEBHOOK_URL` so unmodified app HTTP clients reach the inbox without wildcard DNS), and via `arboveil inbox --json`
  - Automatic live-key detection (`sk_live_*`, `rk_live_*`, `AKIA*`, etc.) and secret redaction across all outputs and error envelopes.
- **Agent-First CLI Contract**: Strict stdout JSON / stderr log separation (`--json`), non-TTY auto-detection, self-healing `{ code, reason, fix_command }` error envelopes, Prompt-to-Setup (`inspect --json` -> `init --from-json`), and universal harness integration (`integrate`).

## Quick Start

```bash
# Build static binary
go build -o arboveil ./cmd/arboveil

# Inspect repository and generate arboveil.toml
arboveil inspect --json
arboveil init --defaults --json
arboveil integrate --json
arboveil doctor --json

# Hydrate and start services inside a git worktree
arboveil up --json

# Inspect logs, 5xx traces, captured emails/webhooks, and reset DB
arboveil logs --json
arboveil trace --errors --json
arboveil inbox --json
arboveil db reset --json

# Stop services or tear down worktree runtime artifacts safely
arboveil down --json
arboveil clean --json
```

## Example `arboveil.toml` (Schema v2)

```toml
version = 2
project = "myapp"

[proxy]
port = 1355

[env]
files = [".env"]
default_policy = "copy-safe" # copy-safe | template-only | strict
share = ["OPENAI_API_KEY"]
rewrite = { APP_URL = "${ORIGIN}", VITE_API_URL = "${ORIGIN}/api" }
suffix = ["CACHE_PREFIX", "SESSION_COOKIE"]

[services.api]
cmd = "php artisan serve --host=127.0.0.1 --port=${PORT}"
ready = "http://127.0.0.1:${PORT}/up"
route = "/"

[services.vite]
cmd = "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort"
ready = "tcp://127.0.0.1:${PORT}"
hmr = true

[deps]
strategy = "auto" # auto | store | cow | hash-pool | install | none
paths = ["node_modules", "vendor"]
lockfiles = ["package-lock.json", "composer.lock"]

[database]
mode = "mysql-pool" # none | sqlite-backup | pg-template | mysql-pool
env_key = "DB_DATABASE"
migrate_cmd = "php artisan migrate --seed --force"

[guard]
mail_sink = true
webhook_sink = true
redis_isolate = true
storage_isolate = true
block_live_keys = true
```
