<p align="center">
  <img src="docs/assets/arboveil-logo.png" width="160" alt="Three parallel branches, each inside its own glass prism">
</p>
<h1 align="center">arboveil</h1>
<p align="center">Run and test parallel Git worktrees without sharing ports, cookies or databases.</p>
<p align="center"><code>Go 1.27.5</code> &nbsp; <code>Windows · macOS · Linux</code> &nbsp; <code>Single static binary</code></p>

## Why arboveil

Open `auth.shop.localhost:1355` and `billing.shop.localhost:1355` side by side, each with its own services.

<p>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/why-arboveil-dark.svg">
  <img src="docs/diagrams/why-arboveil-light.svg" width="100%" alt="Instead of competing for port 3000, sharing cookies and data, leaving servers running, writing through NTFS links or sending live mail and webhooks, three worktrees use separate ports, database clones and local inboxes behind one proxy.">
</picture>
</p>

## Architecture

<p>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/architecture-dark.svg">
  <img src="docs/diagrams/architecture-light.svg" width="100%" alt="The browser, inbox and CLI use the local daemon on port 1355. It routes requests, records traces, stores leases and catches side effects. Each worktree gets its own supervised services, environment, database and Redis slot.">
</picture>
</p>

| Capability | What it does |
| --- | --- |
| Preview routing | Add a `<service>.` prefix to `<worktree>.<project>.localhost:1355` to reach a specific service. |
| Request history | Keeps 200 requests per worktree. `arboveil trace --errors --json` pairs error responses with backend logs. |
| Service supervision | Checks HTTP, TCP or regex readiness and reaps orphaned process trees when worktrees disappear. |
| Runtime state | Tracks leases, routes, database clones and Redis slots 1–15 in `~/.arboveil/state.db` (or `$ARBOVEIL_HOME/state.db`). |
| Test data | Uses SQLite backups, PostgreSQL templates or separate MySQL/MariaDB databases. |
| Side effects | Routes `MAIL_PORT` and `ARBOVEIL_WEBHOOK_URL` to the local inbox and redacts secrets. |

## Three-tier safe dependencies

<p>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/dependency-engine-dark.svg">
  <img src="docs/diagrams/dependency-engine-light.svg" width="100%" alt="Auto mode tries an offline pnpm, bun or uv store, then copy-on-write reflinks, then a read-only pool keyed by the lockfile hash. Package entries link to the pool while caches stay writable in each worktree.">
</picture>
</p>

On NTFS, package junctions point to the read-only pool, never the main repository. `arboveil clean` uses `RemoveDirectoryW` to remove junctions without following them.

## Workflow

<p>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/lifecycle-dark.svg">
  <img src="docs/diagrams/lifecycle-light.svg" width="100%" alt="Set up the repository once, launch each worktree, inspect requests and captured events, then stop or clean up. With --json, stdout carries JSON, stderr carries logs and errors include code, reason and fix_command.">
</picture>
</p>

| Goal | `arboveil` commands |
| --- | --- |
| Configure a repository | `inspect`, `init`, `integrate`, `doctor` |
| Create or remove a worktree | `wt new <branch>`, `wt rm <branch> [--force]` |
| Start a preview | `up`, `status` |
| Investigate or retest | `logs`, `trace --errors`, `inbox`, `db reset`, `exec` |
| Stop services or remove runtime artifacts | `down`, `clean` |

## Quick Start

```bash
# Build static binary
go build -o arboveil ./cmd/arboveil

# Inspect repository, generate arboveil.toml, and wire harness/Git hooks
arboveil inspect --json
arboveil init --defaults --json
arboveil integrate --harnesses universal,claude,pi,git --json
arboveil doctor --json

# Create and hydrate a worktree, then start or inspect services
arboveil wt new feat/demo --json
arboveil up --json
arboveil status --json

# Inspect logs, 5xx traces, captured emails/webhooks, and reset DB
arboveil logs --json
arboveil trace --errors --json
arboveil inbox --json
arboveil db reset --json

# Stop services, clean artifacts, or safely remove a worktree
arboveil down --json
arboveil clean --json
arboveil wt rm feat/demo --json
```

## Configuration: `arboveil.toml` (Schema v2)

```toml
version = 2
project = "myapp"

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
mode = "mysql" # none | sqlite-backup | pg-template | mysql
env_key = "DB_DATABASE"
migrate_cmd = "php artisan migrate --seed --force"

[guard]
mail_sink = true
webhook_sink = true
redis_isolate = true
storage_isolate = true
block_live_keys = true
```

## Repeated commands and cleanup

- `hydrate --json` and `up --json` each use one authenticated daemon request when warm. Hydration checks file sizes and nanosecond modification times, including the source and generated env files, dependency lockfiles and manifest. Use `--fresh-deps` to bypass reuse after changes that preserve timestamps. Explicit hydration still runs configured hooks. Hooks, migrations and installs inherit the invoking shell’s environment, passed over the authenticated local connection.
- `up --json` reports `reused: true` when it reuses a running stack with the same configuration and environment. Use `up --restart` after changing application code that does not hot-reload. Independent services start together; each dependency wave waits for readiness. Windows launches plain executables directly, retaining the shell for scripts and shell operators.
- `status --json` returns the current lease, services, origins, database, up to five recent 5xx traces with matching stderr, unread inbox count and `browser_profile_dir` without starting application services. Pass this directory to the browser as its user data directory. Close the browser before `clean`: the profile is temporary and lives under `.arboveil`.
- `ls --json` reconciles orphaned worktrees and fetches service status in one request. It returns the last completed Git dirty and merged checks immediately and refreshes snapshots older than one second in the background. If a branch has not been checked, `git_checked_at` is absent and the flags are not yet known. Use `ls --refresh` to wait for a new check before acting on branch state.
- `gc --deps --keep 3` retains the three most recently used **unused** pools and all live pools. Without `--keep`, it removes all unused pools. Background cleanup removes unused pools after 30 days and evicts the oldest unused pools when total size exceeds 5 GB. `clean` removes only the current lease and its managed resources. The daemon alone writes `state.db`, restores SMTP port reservations on startup (or assigns a new port if occupied) and can exit after inactivity when no services or exec children are active and no unread captures remain. Captures reset the idle timer; listing the inbox marks its messages read, allowing it to exit after inactivity.
- Switching branches in a database-backed worktree replaces its old isolated copy after verifying the original target. Local changes in that old copy do not carry over.
- Keep database credentials in the main checkout's env files. Cleanup records the server identity and env source, not passwords. If an explicit DSN disappears with the configuration or the server no longer matches, restore the original settings so cleanup can retry safely.
- `doctor --json` exits 1 for failures, including invalid hook JSON, broken junction writes and unreachable configured databases. Wildcard DNS can differ between the browser and OS, so a failed OS lookup is a warning.

### Shared proxy settings

Set `ARBOVEIL_PROXY_PORT` or put `[proxy]` and `port = 1355` on separate lines in `~/.arboveil/config.toml` (under `ARBOVEIL_HOME` if set). The environment takes precedence. Legacy project ports are only a fallback when starting the daemon. Restart the daemon after changing the port. `[env].ports` is deprecated and ignored; use `${PORT}` in service commands and `${ORIGIN}` in env rewrites.

### Measuring warm paths

Run `go test -bench . -run '^$' ./internal/cli ./internal/proxy` for benchmarks. On an idle development machine with Git and Node, set `ARBOVEIL_LATENCY=1` and run `go test -v -count=1 -run 'TestWarmCommands|TestLoopbackOverhead' ./internal/cli ./internal/proxy` to enforce timing budgets. The CI gate runs packages serially and enforces relaxed timing budgets: 2 ms detection, 25 ms hydration and reuse, 50 ms list, and 1 ms proxy overhead. The warm test measures the Go command runner, including JSON and loopback RPC, without OS process launch. It targets medians below 0.5 ms for cached detection, 12 ms for hydration, 15 ms for service reuse and 40 ms for a five-worktree list with current or expired Git snapshots (not `ls --refresh`). The proxy test reports the direct and routed p99 for each of five fixed sample windows and budgets their median delta in CI. The strict run instead budgets the aggregate p99 delta at 0.5 ms.
