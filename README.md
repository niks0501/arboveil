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
| Start a preview | `up` |
| Investigate or retest | `logs`, `trace --errors`, `inbox`, `db reset`, `exec` |
| Stop services or remove runtime artifacts | `down`, `clean` |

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

## Configuration: `arboveil.toml` (Schema v2)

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
