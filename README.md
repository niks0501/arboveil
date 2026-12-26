<p align="center">
  <img src="docs/assets/arboveil-logo.png" width="160" alt="Three parallel branches, each inside its own glass prism">
</p>
<h1 align="center">arboveil</h1>
<p align="center">Run and test parallel Git worktrees without sharing ports, cookies or databases.</p>
<p align="center"><code>Go 1.27.5</code> &nbsp; <code>Windows · macOS · Linux</code> &nbsp; <code>Single static binary</code></p>

[Preview the versioned documentation locally](site/README.md) · Includes an interactive worktree example, release history and a searchable reference.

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
| Runtime state | Tracks leases, routes, database clones, worktree slots and Redis databases in `~/.arboveil/state.db` (or `$ARBOVEIL_HOME/state.db`). |
| Test data | Uses SQLite backups, PostgreSQL templates or separate MySQL/MariaDB databases, migrated per branch. |
| Side effects | Routes `MAIL_PORT` and `ARBOVEIL_WEBHOOK_URL` to the local inbox and redacts secrets. |

### Contributor invariants

Arboveil lets people and agents run, verify and remove one worktree without changing another worktree or risking the original checkout. When rules conflict, protect data and secrets first, then truthful outcomes, then compatibility, then speed. Prefer a Go package boundary, then a runtime owner check, then a test at the cheapest layer that observes the rule. Change a rule and its test together.

| Promise | Code owner | Representative test | Coverage |
| --- | --- | --- | --- |
| Isolation: labels never establish ownership; main and sibling data survive | [`internal/gitwt`](internal/gitwt/gitwt.go), [`internal/daemon/hydrate.go`](internal/daemon/hydrate.go), [`internal/daemon/redis.go`](internal/daemon/redis.go), [`internal/envfile/sidecar.go`](internal/envfile/sidecar.go) | [`TestE2E_FiveParallelWorktreesTraceInboxResetAndGC`](internal/cli/e2e_test.go), [`TestRedisAssignsOnlyConfirmedEmptyDatabases`](internal/daemon/redis_test.go), [`TestIsolateLocalSidecars`](internal/envfile/sidecar_test.go) | Covered |
| Single daemon writer: only the daemon changes the registry | [`internal/daemon/internal/state`](internal/daemon/internal/state/state.go) (private import) | [`TestDoctorReadOnlyStateDB`](internal/cli/diagnostics_test.go) | Covered by `TestSingleStateWriterBoundary` |
| Privacy: configured mail and webhooks stay local; diagnostics hide secrets | [`internal/envfile`](internal/envfile/envfile.go), [`internal/sink`](internal/sink/sink.go), [`internal/redact`](internal/redact/redact.go), [`internal/proxy`](internal/proxy/proxy.go), [`internal/envfile/copy.go`](internal/envfile/copy.go) | [`TestMarshalIndentedJSONScrubsEscapedSecretCharacters`](internal/redact/redact_test.go), [`TestCopyFilesGuards`](internal/envfile/copy_test.go), [`TestTraceAndStatusHideRequestURLSecretsWhilePreservingUpstream`](internal/cli/trace_privacy_test.go) | Partial: user commands can bypass injected endpoints |
| Deterministic selection: equivalent inputs choose the same service, whatever the start order | [`internal/config`](internal/config/config.go) (`MachinePort`, `ServiceOrder`), [`internal/proxy`](internal/proxy/proxy.go) (`selectTarget`) | [`TestConfigLoadAndServiceOrder`](internal/config/config_test.go) | Covered |
| Safe reuse: `up` reuses only a matching live stack; spares go to one claimant | [`internal/daemon/session.go`](internal/daemon/session.go), [`internal/db/standby.go`](internal/db/standby.go), [`internal/daemon/shared.go`](internal/daemon/shared.go) | [`TestMySQLStandby`](internal/db/mysql_test.go), [`TestInterruptedSQLiteHydrate` and `TestMySQLInterruptedHydrate`](internal/daemon/hydrate_interrupt_test.go), [`TestWarmInputContents`](internal/daemon/content_test.go), [`TestWarmLockContents`](internal/cli/content_test.go), [`TestEnsureSharedStartsOnce`](internal/daemon/shared_test.go) | Interrupted setup and retry run on SQLite; MySQL tests require a disposable MariaDB or MySQL via `ARBOVEIL_TEST_MYSQL` |
| Lifecycle: only ready services get traffic; sleep can wake, explicit stop cannot | [`internal/supervisor`](internal/supervisor/supervisor.go), [`internal/daemon/preview.go`](internal/daemon/preview.go), [`internal/proxy`](internal/proxy/proxy.go), [`internal/cli/exec.go`](internal/cli/exec.go) | [`TestPreviewSleepAndWake`](internal/cli/sleep_test.go), [`TestPreviewLimitNeverStopsABusyPreview`](internal/daemon/preview_limit_test.go), [`TestExecStopsGrandchildren`](internal/cli/exec_e2e_test.go) | Covered |
| Verified cleanup: removal rechecks the lease and preserves what it cannot verify | [`internal/daemon/fleet.go`](internal/daemon/fleet.go) (`remove`), [`internal/cli/wt.go`](internal/cli/wt.go), [`internal/gitwt`](internal/gitwt/gitwt.go), [`internal/deps`](internal/deps/deps.go), [`internal/db/gc.go`](internal/db/gc.go), [`internal/redisdb/redisdb.go`](internal/redisdb/redisdb.go) | [`TestRemoveRefusesStaleLeaseAfterReplacement`](internal/daemon/fleet_stale_cleanup_test.go), [`TestE2E_WTRemoveRefusesOnFailedGitStatusCheck`](internal/cli/part3_e2e_test.go), [`TestDBGCKeepsOrphanedLeases`](internal/daemon/dbgc_test.go), [`TestFlushRefusesOtherDatabasesAndHosts`](internal/redisdb/redisdb_test.go) | Stale-lease refusal and unforced `wt rm` refusal on failed Git checks are covered |
| Truthful automation: one redacted machine result with meaningful exit status | [`internal/cli`](internal/cli/cli.go), [`internal/aperr`](internal/aperr/errors.go), [`internal/onboarding`](internal/onboarding/onboarding.go) | [`TestE2E_HookSubcommandsQuietAndClean`](internal/cli/part3_e2e_test.go), [`TestSchemasRejectMalformedPayloads`](internal/cli/schemas_test.go), [`TestSkillUpgrade`](internal/onboarding/skill_test.go) | [Output schemas](docs/schemas) checked against real CLI results by `TestSchemasCompileAndValidateAllOutputs` |
| Standalone performance: a CGO-free binary with measured warm and proxy budgets | [`internal/cli`](internal/cli/latency_test.go), [`internal/proxy`](internal/proxy/latency_test.go), [CI](.github/workflows/ci.yml) | [`TestWarmCommands`](internal/cli/latency_test.go) | Partial: cross-compiling proves no runtime behavior |

Gaps are open defects or missing checks, not accepted behavior. Close one by adding its check with the owning change.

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
| Release finished worktrees, keeping checkouts | `clean --merged [--dry-run]` |
| Start a preview | `up`, `status` |
| Investigate or retest | `logs`, `trace --errors`, `inbox`, `db reset`, `exec` |
| Stop services or remove runtime artifacts | `down`, `clean` |

## Install

[Install or update Arboveil](https://niks0501.github.io/arboveil/docs/install/) with a checked PowerShell or POSIX shell command, or use your existing package manager. Run inside the agent’s environment as its user, including on servers. Put the install directory on that user’s or service’s PATH and restart the agent. Update with the same method.

- **Scoop (Windows):** with Git, add the bucket once: `scoop bucket add arboveil https://github.com/niks0501/scoop-arboveil`. Install with `scoop install arboveil/arboveil`; update with `scoop update arboveil`.
- **Homebrew (macOS and Linux):** `brew install niks0501/arboveil/arboveil`; update with `brew upgrade niks0501/arboveil/arboveil`.
- **npm (Node 18 or newer):** `npm install -g @niks0501/arboveil`; update with `npm update -g @niks0501/arboveil`. The launcher installs the matching platform package from `@niks0501`. A disposable Windows x64 install of 0.2.2 printed `arboveil 0.2.2`; other platforms and permanent PATH remain unverified.
- **Manual:** match your OS and CPU (amd64 or arm64), verify against `SHA256SUMS` at [GitHub Releases](https://github.com/niks0501/arboveil/releases), then extract. Replace only your manual copy when updating.
- **Go:** `go install github.com/niks0501/arboveil/cmd/arboveil@latest` (requires Go as declared in `go.mod`).

Fresh installs, upgrades from v0.2.0 to v0.2.2 and repeat updates passed with Scoop on Windows x64 and Homebrew on Ubuntu x64 and macOS ARM64 in [Native packages run 50976200733](https://github.com/niks0501/arboveil/actions/runs/50976200733). Pending: that run used the reviewed branch before merge; the main-branch run will replace it. Earlier checks at v0.2.0 covered the same routes. Other manager CPUs, permanent PATH, GUI launches and Gatekeeper remain unverified. Direct installer tests used real archives and staged scripts on all six targets.

Check the install with `arboveil --version`. Binaries built from a git checkout report `dev`.

Using Orca? Save [project Quick Commands](https://niks0501.github.io/arboveil/docs/agents/#orca-quick-commands) to preview, check and stop services from a linked worktree’s tab bar without startup hooks.

Using T3 Code? Append the three actions from [the template](docs/integrations/t3.json) to your project’s `t3.json` scripts without replacing other settings, then [import them individually](https://niks0501.github.io/arboveil/docs/agents/#t3-code-actions) for linked worktree threads. The template needs a release newer than v0.2.2.

Already using Playwright Test? After an authorized preview, the [opt-in example](docs/integrations/arboveil-preview) checks the assigned linked checkout and running service before using the injected origin. [Follow the setup and safety checks](https://niks0501.github.io/arboveil/docs/agents/#playwright-test). Keep your normal config and CI command.

### Optional agent skill

Every package embeds [internal/onboarding/SKILL.md](internal/onboarding/SKILL.md) without installing instructions or hooks on install or startup. See [Choose a scope](site/src/agents.md#choose-a-scope) for the `arboveil skill` install, status, update and uninstall commands, host visibility paths and project-level shadowing. Limit global operations with `--targets codex,gemini,claude,antigravity` or `--user-home`, check [docs/schemas/skill.schema.json](docs/schemas/skill.schema.json) for JSON state, and uninstall managed copies before removing the package. For repository instructions without hooks, use `arboveil integrate --harnesses codex,gemini,antigravity,claude-skill --json`; reserve hook-enabling `claude` and `all` targets for trusted projects.

#### Parallel check replies (guide v4)

For authorized parallel previews or tests, follow the task-reply format, revision/build verification, privacy rules and cleanup-owner boundaries in [SKILL.md](internal/onboarding/SKILL.md#parallel-preview-or-test-reply) and [site/src/agents.md](site/src/agents.md#choose-a-scope). Use the project's runner or the [optional Playwright example](docs/integrations/arboveil-preview), and see [Troubleshooting parallel previews](#troubleshooting-parallel-previews) for `doctor --parallel --json`.

#### When Arboveil fails: fallback to the default workflow

Preflight commands, the `fallback_safe` safety gate (including NTFS junction protection and guarded-isolation prompts) and the five-harness default workflows are defined in [SKILL.md](internal/onboarding/SKILL.md#preflight) ([Safety gate](internal/onboarding/SKILL.md#safety-gate), [Default workflow per harness](internal/onboarding/SKILL.md#default-workflow-per-harness)) and summarized in [Five fallback paths](site/src/agents.md#five-fallback-paths).

### Optional startup in a trusted checkout

Read the [host rules and access changes](https://niks0501.github.io/arboveil/docs/agents/#trusted-startup). Keep inherited secrets out of project commands. Never reuse agent credentials or automate trust approvals. Review the checkout, including `arboveil.toml`, dependencies and project commands, first. Hydration can run those commands with your environment. It does **not** start a preview. Put `arboveil` on the agent's PATH, then select one or more hosts explicitly in each intended worktree:

```sh
arboveil inspect --json
arboveil integrate --startup codex,gemini,antigravity,claude --json
arboveil doctor --json
```

To undo that startup integration:

```sh
arboveil integrate --remove-startup codex,gemini,antigravity,claude --json
```

| Host | Project file | Host-side checks (not granted by Arboveil) |
|---|---|---|
| [Codex](https://developers.openai.com/codex/hooks/) | `.codex/hooks.json` (main checkout) | Trust the project and review the exact definition in `/hooks`. Codex ignores a linked worktree's `.codex/hooks.json` and runs the main checkout's copy with the worktree as `cwd`; check inline TOML and policy. |
| [Gemini CLI](https://geminicli.com/docs/hooks/reference/) | `.gemini/settings.json` | Trust the folder, check hook enablement and review project commands. |
| [Antigravity App, CLI and IDE](https://antigravity.google/docs/hooks/) | `.agents/hooks.json` | Trust the workspace and enable hooks. Only a single workspace matching the conversation cwd is supported. |
| [Claude Code](https://code.claude.com/docs/en/hooks) | `.claude/settings.json` | Review settings before launch. Noninteractive `-p` can run project hooks without an interactive trust prompt. |

`startup_worktree` is the **current** checkout, and `startup_hooks` reports each host's effective hook file (`scope: "main"` for Codex; `scope: "worktree"` for Gemini, Antigravity and Claude), not host discovery. Setup records a per-worktree, per-host approval under the Arboveil runtime home (`startup/`) for the current checkout and resolved configuration, including main-checkout fallback. For Codex in a linked worktree, setup writes `.codex/hooks.json` in the main checkout, ensures an empty `.codex/` directory exists in the linked worktree (so Codex 0.177.3 loads the project hook layer), and approves only the current worktree, leaving the main checkout and unapproved sibling worktrees unhydrated. `--remove-startup codex` revokes the current checkout's approval and removes the main-checkout handler only once no other registered checkout still holds a valid Codex approval. `inspect` and `doctor` read Codex state from the main checkout and never report an ignored linked-worktree `.codex/hooks.json` as configured. Use the same private home outside the project at runtime. No valid config means no approval. After changing config or copying settings to another checkout, review and repeat setup. This check does not sandbox project code or authenticate agent input. Keep host trust controls enabled.

Setup checks all selected destinations before writing. It collapses exact duplicates, migrates the original standalone Claude startup entry and refuses ambiguous edits. Removal preserves sibling handlers, other events and settings; it does not restore the original startup command. Neither operation changes global agent settings. Existing `--harnesses` options do not install these adapters.

Only fresh `SessionStart` events qualify. Antigravity uses `conversationId` and `workspacePaths`; the others use `session_id`, `source` and `cwd`. Replays, resumes, ambiguous paths and unapproved configurations do nothing. A session claim stays in the runtime home even on failure to avoid rerunning project commands; retry explicitly with `arboveil hydrate`. Gemini and Antigravity receive `{}`; Codex and Claude receive no context. Failures use stderr and exit 1, not a blocking decision.

Arboveil leaves Git in charge of Claude worktree creation. The legacy Claude `WorktreeRemove` event only fires for worktrees created by a custom `WorktreeCreate` hook. Arboveil requires an explicit, still-registered linked root and only cleans runtime resources. For normal Git worktrees, use `arboveil clean` in the intended checkout before removal or reconcile verified orphans with `arboveil ls --json`. Session end is not removal. No Arboveil hook deletes a checkout.

## Quick Start

Start in a trusted repository with Arboveil installed. Review the generated configuration before running project commands. No integration is required.

```bash
arboveil inspect --json
arboveil init --defaults --json
arboveil doctor --json

# Create and hydrate a worktree, then start or inspect services
arboveil wt new feat/demo --json
# Change into the returned worktree_path, or pass --cwd with that path.
cd "<worktree_path>"
arboveil up --json
arboveil status --json

# Inspect logs, 5xx traces and captured emails/webhooks
arboveil logs --json
arboveil trace --errors --json
arboveil inbox --json

# Only when explicitly intended: reset data, stop services or clean artifacts
arboveil db reset --json
arboveil down --json
arboveil clean --json
# Return to the main checkout before requesting removal
cd "<main_checkout>"
arboveil wt rm feat/demo --json
```

## Configuration: `arboveil.toml` (Schema v2)

```toml
version = 2
project = "myapp"
idle_sleep = "15m" # "0" disables automatic service sleep

[env]
files = [".env"]
default_policy = "copy-safe" # copy-safe | template-only | strict
share = ["OPENAI_API_KEY"]
rewrite = { APP_URL = "${ORIGIN}", VITE_API_URL = "${ORIGIN}/api" }
suffix = ["CACHE_PREFIX", "SESSION_COOKIE"]
copy_files = ["certs/*.pem", ".env.testing"] # gitignored files to copy from the main checkout

[services.api]
cmd = "php artisan serve --host=127.0.0.1 --port=${PORT}"
ready = "http://127.0.0.1:${PORT}/up"
route = "/"
# cwd = "api"
# depends_on = ["vite"]

[services.vite]
cmd = "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort"
ready = "tcp://127.0.0.1:${PORT}"
hmr = true
# hmr_paths = ["/docs/_next/webpack-hmr"] # extra hot-reload paths for this service

[deps]
strategy = "auto" # auto | store | cow | hash-pool | install | none
paths = ["node_modules", "vendor"]
lockfiles = ["package-lock.json", "composer.lock"]
mutable_entries = ["@acme/generated"] # node_modules folders each worktree writes

[database]
mode = "mysql" # none | sqlite-backup | pg-template | mysql
env_key = "DB_DATABASE"
migrate_cmd = "php artisan migrate --seed --force"
template_source = "auto" # auto | migrate | base
schema_paths = []        # extra files or directories that change the schema

[guard]
mail_sink = true
webhook_sink = true
redis_isolate = true
redis_mode = "auto" # auto | db | prefix
storage_isolate = true
block_live_keys = true

# Backing services every worktree shares; Arboveil never stops them.
[shared_services.postgres]
ready = "tcp://127.0.0.1:5432"
start_cmd = "docker compose up -d pgsql" # optional; runs in the main checkout
```

See [Redis isolation](#redis-isolation) and [Compose stacks and shared services](#compose-stacks-and-shared-services). Machine-wide limits are not set here: `max_active_previews` belongs in `~/.arboveil/config.toml`, as in [Limiting running previews](#limiting-running-previews).

## Parallel worktrees

These need a release newer than v0.2.2.

- **Detection.** `inspect` and `init` read `package.json` scripts and dependencies (npm, pnpm, Yarn or Bun; Next.js, Nuxt, Astro, SvelteKit, Remix, Hono, Vite, Turborepo), `pyproject.toml`, `manage.py`, `Cargo.toml`, `go.mod` and `Gemfile`. They also pick up `.env.local` and `.env.*.local`, and isolate `DATABASE_URL` when no env file has `DB_DATABASE`. Review the suggested services before `up`.
- **Copied files.** `[env] copy_files` takes `.gitignore`-style patterns and copies only files Git ignores. It never follows links, leaves a file the worktree already has, skips files listed in `[env] files` (those are isolated) and blanks live keys in `.env` files, comments included, under `block_live_keys`. It does not search `node_modules`, `vendor`, `.venv`, `venv` or `target`. `doctor` suggests the setting when a repository has `.worktreeinclude`.
- **Writable dependencies.** Pooled `node_modules` keeps `.prisma`, `@prisma/client` and any `[deps] mutable_entries` as per-worktree copies. Run `hydrate --fresh-deps` in existing worktrees to apply it. `.venv` is never pooled or cloned; `uv` builds it in each worktree.
- **Remote branches.** `wt new <branch>` without `--base` continues `origin/<branch>`, as last fetched, when no local branch exists.
- **Finished work.** `clean --merged` releases the runtime of hydrated linked worktrees whose own commits are in `main`, `master` or the origin default branch. It skips dirty worktrees and never removes a checkout or branch. Squash and rebase merges are not detected.
- **Launcher guards.** `--linked-only` refuses the main checkout; `--expect-env <VAR>` refuses unless the variable is the absolute path of the current worktree.
- **Cursor and OpenCode.** `integrate --harnesses cursor,opencode` and `skill install --targets cursor,opencode` install the shared `.agents/skills` guide.

## Hot reload, service URLs and CORS

On a worktree's own host, `<worktree>.<project>.localhost`, WebSocket upgrades and the hot-reload paths of Vite, Next.js (`/_next/webpack-hmr`, `/_next/hmr`), webpack-dev-server (`/sockjs-node`) and Phoenix LiveView (`/live/websocket`, `/phoenix/live_reload/socket`) go to the service with `hmr = true`; with several, the alphabetically first. When a path belongs elsewhere, such as under a base path or to a second framework, name it on its service:

```toml
[services.web]
cmd = "npm run dev"
hmr_paths = ["/docs/_next/webpack-hmr", "/live"]
```

A listed prefix matches whole path segments and beats every other rule, `hmr` and `route` included. The longest match wins, then the alphabetically first service. A `<service>.<worktree>.<project>.localhost` host always reaches that service.

The proxy sends `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Port` and `X-Forwarded-Proto`, replacing what the client sent.

Each service started by `up` also gets:

| Variable | Value |
| --- | --- |
| `ARBOVEIL_INTERNAL_URL_<SERVICE>` | `http://127.0.0.1:<port>` for each service in the worktree, for server-side calls that need no DNS. The name is upper case, with `-` as `_`. |
| `ARBOVEIL_ALLOWED_ORIGINS` | The worktree's origin and each service's origin, comma-separated, for the app's CORS or trusted-origin setting. |

An `exec` command gets the internal URL of each of the worktree's services that is running when it starts.

Internal URLs exist only for the services of a running stack, not in `[env.rewrite]` or `.env`. They reach a service directly, so such calls are not traced. While an `exec` command runs, its worktree's preview is not put to sleep, whether or not the command calls a service. A stopped, sleeping or exited service gives `exec` no URL, and `exec` does not start or wake it: run `arboveil up` first. The `idle_sleep` window starts again when the command ends.

Arboveil never changes CORS headers. When a cross-origin request gets a 403 or 405, or a preflight gets an `Access-Control-Allow-Origin` that is missing or is neither `*` nor exactly that origin, its `trace` entry adds `origin` and `cors_error_hint`. A preflight answered with a success status is not an error, so look for it without `--errors`.

## Redis isolation

With `redis_isolate = true`, each linked worktree is kept apart on the server the main environment names with a Redis URL or `REDIS_HOST`. The main checkout is never rewritten. `redis_mode` picks how:

| `redis_mode` | A worktree gets |
| --- | --- |
| `auto` (default) | A numbered database from 1 to 15, or the key prefix `av_<slug>_` when none can be given: none is free and empty, the server cannot be asked, it is a Redis Cluster or it has fewer databases. |
| `db` | A numbered database, or `REDIS_SLOTS_EXHAUSTED`. |
| `prefix` | The key prefix only. |

A database is newly given to a worktree only when the server reports it empty. That needs a running server on a loopback address without TLS; a remote, TLS, unnamed or offline server gets the prefix (or an error under `db`). A worktree keeps what it was given until it is cleaned, its settings change or its path takes another branch. A number stored by an older release is kept only if its database is empty at the first hydrate. Cluster detection works only on a server that can be asked in this way, or from `REDIS_CLUSTER` settings.

Databases are shared out across every project on one server, skipping those any of a main checkout's env files names (and database 1 for Laravel, which caches there by default). Database mode sets `REDIS_DB` and `REDIS_CACHE_DB` and moves `REDIS_URL`, `REDIS_URI`, `SIDEKIQ_REDIS_URL`, `CELERY_BROKER_URL` and `CELERY_RESULT_BACKEND`; a URL that names another server is left alone. Both modes set `CACHE_PREFIX` and any `REDIS_PREFIX`, `HORIZON_PREFIX`, `BULLMQ_PREFIX` and `CELERY_PREFIX` present. Prefix mode also adds `REDIS_PREFIX`. It isolates only apps that read one of those prefixes; others share the main database. `[env.rewrite]` can use `${REDIS_URL}`, `${REDIS_PREFIX}` and `${WORKTREE_SLOT}`, a small number unique to each worktree on the machine.

`clean`, `wt rm` and `db reset` empty the worktree's own database with `FLUSHDB ASYNC` and report it as `redis_flush`. **A database given to a worktree is that worktree's**: keys another app writes there afterwards are deleted with it. Only a loopback server without TLS that the main environment names is flushed, never database 0, and a clean is never blocked when the server is down. A database left behind that way still holds keys, so it is not given out again until you empty it. Prefix-mode keys are not deleted. While an `arboveil exec` command runs, its database is given to no other worktree and `clean` leaves its keys. That hold lives in the daemon: it ends if the daemon stops or the command loses its connection to it, even if a process the command started keeps running, so stop such processes before you clean.

After an upgrade, stop an older daemon with `arboveil daemon stop`; requests that depend on these rules refuse it with `DAEMON_OUTDATED`.

Set `redis_isolate = false` for projects that do not use Redis.

## Compose stacks and shared services

These need a release newer than v0.2.2. Arboveil does not run or override Compose stacks per worktree.

**Lints.** `inspect --json` and `doctor --parallel` read the Compose file at the repository root (`compose.yaml`, `compose.yml`, `docker-compose.yaml` or `docker-compose.yml`, the first found). They list recognized backing services and warn about a fixed `container_name`, a hardcoded host port, a fixed volume `name`, `network_mode: host` and a Meilisearch service with no memory cap. The check is static and reads that one file: override files, `include` and `extends` are not followed.

**Project name.** With a Compose file, or a `COMPOSE_PROJECT_NAME` already in an env file, a linked worktree gets `COMPOSE_PROJECT_NAME=<project>_av_<slug>`, so its own `docker compose` calls cannot touch another checkout's containers or volumes. Arboveil never stops or removes them; run `docker compose down` in the worktree before `wt rm` if you started a stack there. To keep one name everywhere, add it to `[env] share`.

**One shared stack.** Name the backing services every worktree should use together:

```toml
[shared_services.postgres]
ready = "tcp://127.0.0.1:5432"            # or http://127.0.0.1:7700/health
start_cmd = "docker compose up -d pgsql"  # optional; runs in the main checkout
```

`hydrate`, `up`, `exec` and `wt new` probe each one. When one does not answer, its `start_cmd` runs once in the main checkout, however many worktrees are waiting, and setup waits up to a minute for the probe. Without a `start_cmd`, or if it fails, setup stops with `SHARED_SERVICE_NOT_READY`. Arboveil never stops a shared service. `start_cmd` is a project command from `arboveil.toml`, so review it like a hook. In a worktree, `docker compose exec` against the shared stack needs `-p <main project name>`.

**Local sidecars.** With `storage_isolate = true`, a linked worktree's env files are renamed as follows. Nothing is contacted or deleted.

| When | A worktree gets |
| --- | --- |
| Every S3 endpoint variable set is on this computer | `<bucket>-av-<slug>` for `AWS_BUCKET`, `S3_BUCKET`, `MINIO_BUCKET` and their common variants |
| Every Meilisearch host set is on this computer | `av_<slug>_` appended to `SCOUT_PREFIX` or `MEILISEARCH_PREFIX` |
| `AWS_ENDPOINT_URL` is on this computer at port 4566 (LocalStack) | A 12-digit `AWS_ACCESS_KEY_ID`, which LocalStack treats as a separate account |

**Create the bucket yourself**, for example in a `post_hydrate` hook or on application start: a new name starts empty, and `clean` leaves it behind. A new LocalStack account starts without the queues or tables made in the default one. A key in `[env] share` or `suffix` is left as it is. `[env.rewrite]` can use `${SLUG_DNS}`, the worktree slug as a host label.

## Sleeping previews and fleet status

Open [localhost:1355](http://localhost:1355/) to see each worktree's branch, preview state, uncommitted and ahead or behind counts, overlapping worktrees, resident memory of its running processes, a link per service, recorded 5xx answers and unread inbox messages. It links to read-only, redacted log and trace pages; like the inbox, anything on this machine can open them. Memory and Git are read only when the page is opened. The page uses no JavaScript or external assets. Refresh for a new snapshot, or send `Accept: application/json` for the route list. `status --json` and `ls --json` include `preview_state`.

After 15 minutes without preview traffic the daemon stops the worktree's service processes, keeping its routes, isolated database, `.env` and inbox. Set the top-level `idle_sleep` duration to `"0"` for background workers or clients using upstream ports directly. Open HTTP streams, WebSockets and running `exec` commands keep a preview awake; visiting the fleet or inbox does not. The next routed request waits for readiness. Concurrent requests share one startup, including WebSocket upgrades. A failed wake returns 503; retry after fixing the service. If a sleep fails partway, the next routed request checks the services and restarts any that stopped. Run `up --restart` to apply new settings. Explicit `down`, `clean` and daemon shutdown disable automatic wake.

## Database branches

`migrate_cmd` runs in the worktree, with that worktree's environment, so each branch applies its own migrations. `template_source` picks what a new PostgreSQL or MySQL database starts from:

| `template_source` | A new database is |
| --- | --- |
| `auto` (default) | Built by `migrate_cmd`. Without one, a copy of the main database, or empty when the main database does not exist. |
| `migrate` | Built by `migrate_cmd` alone, empty without one. |
| `base` | A copy of the main database, then `migrate_cmd` if set. A missing main database is an error. |

PostgreSQL copies a database only while nothing else is connected to it. Arboveil never ends sessions on the main database to copy it: it stops with `PG_BASE_BUSY`, so stop the app or set `template_source = "migrate"`. On PostgreSQL 18 with `file_copy_method = clone`, copies use `STRATEGY = FILE_COPY`. A `db reset` before the first hydrate migrates with the settings hydrate would write; when `migrate_cmd` is set and, under enabled Redis, mail or webhook isolation, would still be given the main checkout's service, it stops with `DB_RESET_NEEDS_HYDRATE` until you run `hydrate`.

PostgreSQL templates are keyed by `migrate_cmd`, `env_key`, `template_source`, local script arguments, `database/{migrations,seeders,schema}`, `migrations`, `prisma`, `drizzle`, `alembic`, `db/migrate`, `db/schema.rb`, `db/structure.sql`, `supabase/migrations`, `schema.sql` and `schema_paths`.

SQLite differs in two ways: without `migrate_cmd` it always copies the golden file, even with `template_source = "migrate"`, and `base` with no golden file is an error. The golden file comes from `golden_path`, a SQLite URI or path in the env file (`file:./dev.db`, `sqlite:///dev.db`), or a usual location including `prisma/dev.db`. The worktree's copy is migrated with `migrate_cmd`; with no golden file, `migrate_cmd` creates the database.

In a linked worktree, URL values keep their scheme (including `+driver`), credentials, host and query. `DATABASE_URL`, `DIRECT_URL`, `GOOSE_DBSTRING`, `SQLALCHEMY_DATABASE_URI` and `PGDATABASE`, when present in an env file or in the shell that runs a hook or `exec` command, move to the worktree's database. Services of a project with a database never take database addresses or passwords from the daemon's own environment, and a request that sends no environment is not filled from it. `SHADOW_DATABASE_URL` on the same server (same port and host name, `localhost` and `127.0.0.1` counting as one) moves to a second database of the worktree's own; on SQLite, to a second file beside the worktree's copy.

`gc --db` removes databases nothing uses: templates no worktree came from and staging databases of interrupted builds. `--dry-run` lists them; `--keep-templates N` keeps the N most recently used unused templates. The daemon does the same hourly, keeping templates used in the last 24 hours. Only databases Arboveil recorded creating are dropped, and only while the main checkout's settings still name that server and database. Databases with open sessions stay, and others that merely look like its own, including those made by earlier versions, are reported as skipped. MySQL and MariaDB give a database no identity, so a spare left by a stopped daemon is reported and never dropped; drop it yourself if it is unused. `gc --db` leaves the databases of worktrees to `clean` and the daemon's own cleanup.

Arboveil likewise uses or drops a shadow database or file only if it created it: an existing one under that name stops hydration with `SHADOW_DB_NOT_OWNED` before any env file names it, and ownership is checked again before a saved setup is reused. A shadow address Arboveil cannot verify stops with `SHADOW_DB_UNVERIFIED`, including one a service's `env` sets in a linked worktree, and `env_key` cannot be `SHADOW_DATABASE_URL`. On MySQL and MariaDB, Arboveil marks each database it makes with a procedure named `_arboveil_owner`, which needs the `CREATE ROUTINE` privilege. It reuses, resets or removes a database only while that mark matches its record, so a database that a tool dropped and made again, or whose mark was removed, stops setup and is left in place. A PostgreSQL, MySQL or MariaDB database that already has a worktree database's name, with no record of Arboveil creating it, stops setup with `DB_NOT_OWNED` and is left in place by cleanup. This includes worktree databases made by earlier versions: remove one you no longer need, then hydrate again. A database that only has a template's name is left as it is, and the worktree's database is built by itself. `db reset` on PostgreSQL and MySQL runs through the daemon. Stop an older daemon after upgrading.

### MySQL and MariaDB

With `migrate_cmd`, the first isolated hydration provisions normally. The daemon then builds one spare per project in the background. A new checkout can claim it once (`database.warm: true`); the daemon replenishes it asynchronously. An empty or mismatched pool falls back to normal provisioning. The key covers the connection, command, local script arguments, `database/{migrations,seeders,schema}`, the other schema locations listed above and `schema_paths`. Put schema inputs there. A spare is not prepared with `template_source = "base"`. Migration commands must honor the injected database environment over on-disk defaults and be safe to run in the background without other side effects. Use the returned database name rather than constructing one from the branch. Run `db reset` on a hydrated worktree to recreate that exact database. A normal daemon shutdown retires unclaimed spares.

Without `migrate_cmd` under `auto`, or with `template_source = "base"`, hydration copies current seed data on demand instead of caching a stale snapshot. It recreates foreign keys, dependent views and triggers under the connecting user. Grant access to read definitions and create these objects. Use migrations for stored routines, external schema dependencies or different security definers.

## Repeated commands and cleanup

If the first setup fails after Arboveil records the database lease, retry with the same settings. To change database mode, run `arboveil clean` in that worktree first or setup returns `LEASE_CHANGED`.

- `hydrate --json` and `up --json` each use one authenticated daemon request when warm. Explicit hydration still runs configured hooks. Hooks, migrations and installs inherit the invoking shell’s environment, passed over the authenticated local connection.
- Before reusing setup, the daemon compares each watched file with its own previous SHA-256 fingerprint: configured environment sources and generated copies, examples and templates, dependency lockfiles and the worktree dependency manifest. A timestamp change alone is harmless. Any byte change, including a different line ending, triggers setup again, not necessarily a reinstall. Reading large files can slow repeated commands. Environment fingerprints stay in daemon memory only.
- Profile, storage, database, golden copy, dependency, pool and mutable cache paths still use size and modification time. Use `--fresh-deps` to force a refresh. An older daemon keeps its old checks until it exits. Its replacement builds new fingerprints and can reuse compatible saved dependencies.
- `up --json` reports `reused: true` when it reuses a running stack with the same configuration and environment. Use `up --restart` after changing application code that does not hot-reload. Independent services start together; each dependency wave waits for readiness. Windows launches plain executables directly, retaining the shell for scripts and shell operators.
- `status --json` returns the current lease, services, origins, database, up to five recent 5xx traces with matching stderr, unread inbox count and `browser_profile_dir` without starting application services. Pass this directory to the browser as its user data directory. Close the browser before `clean`: the profile is temporary and lives under `.arboveil`.
- `ls --json` reconciles orphaned worktrees and fetches service status in one request. It returns the last completed Git checks (dirty, merged, commits ahead and behind, and `overlaps` with other worktrees) immediately and, after responding, refreshes snapshots older than one second in the background, one Git process at a time. If a branch has not been checked, `git_checked_at` is absent and the flags are not yet known. Use `ls --refresh` to wait for a new check before acting on branch state.
- `gc --deps --keep 3` retains the three most recently used **unused** pools and all live pools. Without `--keep`, it removes all unused pools. Background cleanup removes unused pools after 30 days and evicts the oldest unused pools when total size exceeds 5 GB. `clean` removes only the current lease and its managed resources. On macOS and Linux a starting daemon first stops service process groups that a killed daemon left behind, matching each process ID against its recorded start time. A group whose first process has already exited cannot be verified, so it is not signalled and can still hold its port. The daemon alone writes `state.db` and can exit after inactivity when no running or sleeping previews or exec children remain and no unread captures remain. Captures reset the idle timer; an inbox listing that returns every message marks them read, allowing it to exit after inactivity.
- `--compact` (`-c`) prints the same JSON on one line. `logs --summary` gives line and error counts with the last error per service; `ls --summary` gives one short row per worktree.
- `logs`, `trace` and `inbox` filter with `--since <duration or time>` and `--grep <regexp>`, applied to the redacted text. `logs` and `trace` also take `--service`, `trace` and `inbox` take `--path <substring>`, and `trace` takes `--status 404,5xx`. `--wait <duration>` returns at the first match, including one already recorded (narrow it with `--since`), and otherwise ends with `timed_out: true` after at most 60 seconds. The daemon sleeps until something arrives. A filtered inbox listing that leaves messages out marks none read.
- The last 200 lines of each service, up to 2 KiB each, survive `down`, `up --restart`, idle sleep and a failed start, marked `exited_session: true`. A healthy start or `clean` drops them, and they are held in daemon memory only. When a 5xx has no stderr, `trace` shows stdout lines that read as errors, prefixed `[stdout]`.
- `ls --overlaps` names the files another worktree of the repository also changed, by commits since the base branch or uncommitted work (at most 500 paths each). It is advice: Git may still merge them cleanly. The checks do not refresh the index or write objects.
- `gc --db` removes unused database templates and abandoned builds; see [Database branches](#database-branches).
- Switching branches in a database-backed worktree replaces its old isolated copy after verifying the original target. Local changes in that old copy do not carry over.
- Keep database credentials in the main checkout's env files. Cleanup records the server identity and env source, not passwords. If an explicit DSN disappears with the configuration or the server no longer matches, restore the original settings so cleanup can retry safely.
- `doctor --json` exits 1 for failures, including invalid hook JSON, broken junction writes and unreachable configured databases. Wildcard DNS can differ between the browser and OS, so a failed OS lookup is a warning.

### Running commands in a worktree

`arboveil exec [flags] -- <command>` hydrates the worktree if needed, then runs the command with its isolated environment, including `ARBOVEIL_BROWSER_PROFILE_DIR` and the internal URLs of running services. The command starts in your current directory when that is inside the worktree, and at the worktree root otherwise. Its exit code is returned unchanged; on macOS and Linux a command ended by a signal returns 128 plus the signal number.

| Flag | Effect |
| --- | --- |
| `--timeout <duration>` | Stop the command and everything it started after `90s`, `5m` and so on. Exits 124 (`EXEC_TIMEOUT` in JSON). |
| `--service <name>` | Run in that service's directory with its configured environment. |
| `--port` | Set `PORT` to a currently unused loopback port. |
| `--no-hydrate` | Never install, migrate or run hooks. Fails with `NOT_HYDRATED` unless the running daemon completed a hydration and the checkout, branch, settings, env files, database file and your shell's database variables are still the same. A restarted daemon needs one hydration first. |
| `--max-output-bytes <n>` | With `--json`, keep at most `n` bytes of each stream (default 32768), half from the start and half from the end. |
| `--full-output` | With `--json`, keep everything. |

JSON output reports `stdout_truncated`, `stderr_truncated`, `stdout_total_bytes` and `stderr_total_bytes`. A truncated stream carries a `[... output truncated ...]` line, which is not counted toward the limit.

A timeout or SIGTERM stops the whole process tree, so test runners do not leave browsers or workers behind. Cancelling also stops programs the command detached, such as a browser or server in a session of its own. The one exception is an Arboveil daemon that a nested `arboveil` call started; on Windows it is still stopped if the outer `arboveil` itself is killed. On Windows a command cannot break away from the job, so a program that requires breakaway fails to start. Processes a command leaves running after it finishes on its own are not touched. If `arboveil` is killed, the tree is stopped too. On macOS and Linux the daemon does it from the command's process group and environment mark, so a process that cleared its environment can survive such a forced stop, once nothing else shows it is the command's, and keep its port. That takes leaving the command's process group, through a new session or `setpgid`, or a command that had already exited while the process still held its output open. The daemon cannot do it if it was stopped in the meantime, and on those systems `exec` fails with `DAEMON_OUTDATED` while a daemon from an older version is running, until `arboveil daemon stop`.

At a terminal, the command is given the terminal: Ctrl+C and Ctrl+Z go to it as usual, so a shell or database prompt keeps working, while SIGINT or SIGTERM sent to `arboveil` itself is passed on and then stops the tree. This holds with piped output or redirected input too. Another program in the same pipeline, such as a pager, can still read the terminal; until the command reads it again, Ctrl+C and SIGINT are passed to the command without stopping the tree, and Ctrl+Z does not pause it; SIGTERM still stops the tree. Once every other program in that pipeline has exited, the first such interrupt also returns the terminal to the command. When Ctrl+C ends the command, whatever it leaves behind is stopped. With `--json`, Ctrl+C and SIGINT stop the tree. On macOS, a process that cleared its environment, left the command's process group (through a new session or `setpgid`) and lost its parent before the cancellation cannot be traced, and keeps running. On Windows the console delivers Ctrl+C to every process in it, and whatever the command leaves behind is then stopped.

### Troubleshooting parallel previews

Run `arboveil doctor --parallel --json` in the affected checkout before starting another preview. Omit `--json` for text. The same configuration rules apply: an explicit `--config` wins; otherwise doctor looks in the current checkout, then main. Service numbers start at 1 in sorted service-name order.

| Check in `checks[]` | What to review |
| --- | --- |
| `parallel_command_port` | Replace a literal `--port 3000` or `--port=3000` with the assigned `${PORT}`, or let the app read its environment. |
| `parallel_env_port` | Remove a fixed numeric `PORT` from the service environment. |
| `parallel_ready_port` | Point the loopback HTTP, HTTPS or TCP probe at the assigned port, not another checkout's server. |
| `parallel_cwd` | Use a directory in this checkout rather than starting the service from a sibling. |
| `parallel_migrations` | Several checkouts change one migration directory. Merge one and recreate the others' migrations on top of it. |
| `parallel_alembic_heads` | Alembic revisions across checkouts have more than one head. Merge them or change `down_revision`. |
| `parallel_compose_*` | Fix the setting in the Compose file, or share one stack. See [Compose stacks](#compose-stacks-and-shared-services). |

Older binaries may silently ignore the flag. Look for `parallel_config`: absent means unsupported or unknown, `warn` means diagnosis unavailable, and `ok` means only that the static review ran. Check the rest of the report separately. Intentional sharing can trigger warnings. Opaque scripts (including those reading `process.env.PORT`), shell expansion, regex probes and filesystem links remain unverified. No result proves isolation or authorizes bypass.

The port and directory checks read only settings already loaded, and the Compose checks read only the root Compose file. The migration checks also ask Git which files each checkout changed and read Alembic revision files in those migration directories. None of them starts services, probes endpoints, writes files or applies fixes. Normal doctor still runs, including local tool, network and configured database probes and a temporary linked write. A passing run can reset open project breakers even with warnings. Existing failures still exit 1.

### Shared proxy settings

Set `ARBOVEIL_PROXY_PORT` or put `[proxy]` and `port = 1355` on separate lines in `~/.arboveil/config.toml` (under `ARBOVEIL_HOME` if set). The environment takes precedence. Legacy project ports are only a fallback when starting the daemon. Restart the daemon after changing the port. `[env].ports` is deprecated and ignored; use `${PORT}` in service commands and `${ORIGIN}` in env rewrites.

### Limiting running previews

Set `max_active_previews = 3` on its own line, above any section, in `~/.arboveil/config.toml` (under `ARBOVEIL_HOME` if set), or set `ARBOVEIL_MAX_ACTIVE_PREVIEWS`, which takes precedence. The default `0` sets no limit. Restart the daemon after changing it.

When a preview starts or wakes past the limit, the daemon sleeps the idle preview that was visited least recently; its next visit wakes it. Nothing polls for this. A preview with a request, stream or `exec` command open is never stopped, so the limit can be exceeded until those finish. Previews with `idle_sleep = "0"` keep running and do not count toward it.

### Local mail sink

With `[guard] mail_sink = true`, a worktree gets a loopback SMTP port. Hydration sets `MAIL_HOST` and `MAIL_PORT`, and points `SMTP_URL`, `SMTP_HOST`, `SMTP_PORT`, `EMAIL_HOST`, `EMAIL_PORT`, `MAILER_DSN` and `MAIL_SERVER` at it where the env file already has them. `${SMTP_URL}` is available in `[env.rewrite]`. The sink offers no TLS, so hydration also switches off TLS mail settings the env file has on: `EMAIL_USE_TLS`, `EMAIL_USE_SSL`, `EMAIL_SECURE`, `MAIL_USE_TLS`, `MAIL_USE_SSL`, `MAIL_STARTTLS`, `MAIL_SSL_TLS`, `MAIL_SECURE`, `SMTP_SECURE`, `SMTP_TLS`, `SMTP_SSL`, `SMTP_USE_TLS`, `SMTP_USE_SSL`, `SMTP_STARTTLS`, `SMTP_ENABLE_STARTTLS` and `SMTP_REQUIRE_TLS`, and turns `MAIL_SCHEME=smtps` into `smtp`. The main checkout's files are not edited. A TLS setting fixed in code or named otherwise needs turning off yourself.

The daemon listens only while the worktree is in use. `hydrate`, `up`, `exec` and a preview wake open the port; `down`, `clean` and preview sleep close it, except that sleep leaves it open while an `exec` command runs. A restarted daemon opens none until a worktree is used again. Captured mail stays in the inbox until `clean` or a daemon exit. If another program took the port meanwhile, the worktree moves to a new one and its env files follow; restart anything you started yourself.

### Measuring warm paths

Run `go test -bench . -run '^$' ./internal/cli ./internal/proxy` for benchmarks. On an idle development machine with Git and Node, set `ARBOVEIL_LATENCY=1` and run `go test -v -count=1 -run 'TestWarmCommands|TestLoopbackOverhead' ./internal/cli ./internal/proxy` to enforce timing budgets. The CI gate runs packages serially and enforces relaxed timing budgets: 2 ms detection, 25 ms hydration and reuse, 50 ms list, and 1 ms proxy overhead. The warm test measures the Go command runner, including JSON and loopback RPC, without OS process launch. It targets medians below 0.5 ms for cached detection, 12 ms for hydration, 15 ms for service reuse and 40 ms for a five-worktree list with current or expired Git snapshots (not `ls --refresh`). The proxy test reports the direct and routed p99 for each of five fixed sample windows and budgets their median delta in CI. The strict run instead budgets the aggregate p99 delta at 0.5 ms.

### Measuring Windows launches and shutdowns

On an idle Windows machine with Git, Node 24 and Go, run this opt-in benchmark from a trusted checkout in PowerShell. It uses the Node/SQLite fixture and five linked worktrees in a new temporary repository, with no remotes, npm or installation.

```powershell
$exe = Join-Path $env:TEMP ("arboveil-" + [guid]::NewGuid() + ".exe")
go build -o $exe ./cmd/arboveil
if ($LASTEXITCODE -ne 0) { throw "Build failed" }
try {
    node bench/windows-lifecycle.mjs $exe 20
    if ($LASTEXITCODE -ne 0) { throw "Benchmark failed" }
} finally { Remove-Item -LiteralPath $exe }
```

Each round measures five services and then one. Native Node and managed starts alternate order. For paired trials, append a second trusted executable path after the round count; baseline and candidate alternate order with separate private homes. Use a multiple of four rounds to balance order against rollback width. The default is 12. Nothing runs in normal use or CI.

Read stdout as JSON Lines. Match rows by `round` and `size`. Durations are milliseconds. Final groups are `mode/size/rollback-width` with medians, nearest-rank p95 and maxima; p95 can equal the maximum for small samples. Require a successful exit and `fixtureRemoval` before using results.

- `fixtureSetup` builds the repository once. Native `setup` picks ports and copies databases. Managed `boot` starts the daemon separately. `start` runs from launch through all healthy responses, including managed CLI startup and provisioning but excluding those setup steps. `hydrate` reports the CLI's internal times. `reuse` checks the same service identities on a second `up`.
- `spawn`, `listen` and `healthy` are offsets from launch, with first and last values. Native uses spawn return, stdout and direct HTTP; managed uses service and log timestamps, then routed HTTP after all `up` calls return. `health` is the longest native probe or the managed batch of probes. These intervals overlap; launch spread does not measure lock contention.
- Managed rollback runs Git checks, live `status`, `down` through confirmed exits, stopped-lease checks (`lease`) and `clean` in separate phases, serially or up to five shops at once. `exits` samples PID disappearance every 2 ms from each CLI launch. `empty`, `shutdown` and `verify` cover zero leases, daemon exit and final checks of clones, PIDs, ports and the seed. `rollback` includes all those phases, not fixture removal. Native `down` only stops owned children.

On failure the benchmark drains the current batch and reconciles remaining leases before cleanup. If it cannot verify ownership or rollback, it fails and reports the retained temporary directory. Inspect that private state rather than forcing removal or targeting your usual daemon.
