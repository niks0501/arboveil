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
| Runtime state | Tracks leases, routes, database clones and Redis slots 1–15 in `~/.arboveil/state.db` (or `$ARBOVEIL_HOME/state.db`). |
| Test data | Uses SQLite backups, PostgreSQL templates or separate MySQL/MariaDB databases. |
| Side effects | Routes `MAIL_PORT` and `ARBOVEIL_WEBHOOK_URL` to the local inbox and redacts secrets. |

### Contributor invariants

Arboveil lets people and agents run, verify and remove one worktree without changing another worktree or risking the original checkout. When rules conflict, protect data and secrets first, then truthful outcomes, then compatibility, then speed. Prefer a Go package boundary, then a runtime owner check, then a test at the cheapest layer that observes the rule. Change a rule and its test together.

| Promise | Code owner | Representative test | Coverage |
| --- | --- | --- | --- |
| Isolation: labels never establish ownership; main and sibling data survive | [`internal/gitwt`](internal/gitwt/gitwt.go), [`internal/daemon/hydrate.go`](internal/daemon/hydrate.go) | [`TestE2E_FiveParallelWorktreesTraceInboxResetAndGC`](internal/cli/e2e_test.go) | Partial: no test for branch names that normalize to the same label |
| Single daemon writer: only the daemon changes the registry | [`internal/daemon/internal/state`](internal/daemon/internal/state/state.go) (private import) | [`TestDoctorReadOnlyStateDB`](internal/cli/diagnostics_test.go) | Partial: the compiler blocks imports, not raw SQL, so new state writes need review |
| Privacy: configured mail and webhooks stay local; diagnostics hide secrets | [`internal/envfile`](internal/envfile/envfile.go), [`internal/sink`](internal/sink/sink.go), [`internal/redact`](internal/redact/redact.go), [`internal/proxy`](internal/proxy/proxy.go) | [`TestMarshalIndentedJSONScrubsEscapedSecretCharacters`](internal/redact/redact_test.go) | Partial: `internal/sink` has no direct test; user commands can bypass injected endpoints |
| Deterministic selection: equivalent inputs choose the same service, whatever the start order | [`internal/config`](internal/config/config.go) (`MachinePort`, `ServiceOrder`), [`internal/proxy`](internal/proxy/proxy.go) (`selectTarget`) | [`TestConfigLoadAndServiceOrder`](internal/config/config_test.go) | Partial: unqualified hot reload has no ambiguity test |
| Safe reuse: `up` reuses only a matching live stack; spares go to one claimant | [`internal/daemon/session.go`](internal/daemon/session.go), [`internal/db/standby.go`](internal/db/standby.go) | [`TestMySQLStandby`](internal/db/mysql_test.go) | Partial: needs a disposable MariaDB or MySQL via `ARBOVEIL_TEST_MYSQL` and skips otherwise; lost-reply replay is untested; file stamps are not content hashes |
| Lifecycle: only ready services get traffic; sleep can wake, explicit stop cannot | [`internal/supervisor`](internal/supervisor/supervisor.go), [`internal/daemon/preview.go`](internal/daemon/preview.go), [`internal/proxy`](internal/proxy/proxy.go) | [`TestPreviewSleepAndWake`](internal/cli/sleep_test.go) | Partial: a failed sleep transition has no test |
| Verified cleanup: removal rechecks the lease and preserves what it cannot verify | [`internal/daemon/fleet.go`](internal/daemon/fleet.go) (`remove`), [`internal/cli/wt.go`](internal/cli/wt.go), [`internal/gitwt`](internal/gitwt/gitwt.go), [`internal/deps`](internal/deps/deps.go) | [`TestRemoveRefusesStaleLeaseAfterReplacement`](internal/daemon/fleet_stale_cleanup_test.go), [`TestE2E_WTRemoveRefusesOnFailedGitStatusCheck`](internal/cli/part3_e2e_test.go) | Stale-lease refusal and unforced `wt rm` refusal on failed Git checks are covered |
| Truthful automation: one redacted machine result with meaningful exit status | [`internal/cli`](internal/cli/cli.go), [`internal/aperr`](internal/aperr/errors.go), [`internal/onboarding`](internal/onboarding/onboarding.go) | [`TestE2E_HookSubcommandsQuietAndClean`](internal/cli/part3_e2e_test.go) | [Output schemas](docs/schemas) checked against real CLI results by `TestSchemasCompileAndValidateAllOutputs` |
| Standalone performance: a CGO-free binary with measured warm and proxy budgets | [`internal/cli`](internal/cli/latency_test.go), [`internal/proxy`](internal/proxy/latency_test.go), [CI](.github/workflows/ci.yml) | [`TestWarmCommands`](internal/cli/latency_test.go) | Partial: CI builds and tests Windows and Ubuntu only; cross-compiling proves no runtime behavior |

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
| Start a preview | `up`, `status` |
| Investigate or retest | `logs`, `trace --errors`, `inbox`, `db reset`, `exec` |
| Stop services or remove runtime artifacts | `down`, `clean` |

## Install

[Install or update Arboveil](https://niks0501.github.io/arboveil/docs/install/) with a checked PowerShell or POSIX shell command, or use your existing package manager. Run inside the agent’s environment as its user, including on servers. Put the install directory on that user’s or service’s PATH and restart the agent. Update with the same method.

- **Scoop (Windows):** with Git, add the bucket once: `scoop bucket add arboveil https://github.com/niks0501/scoop-arboveil`. Install with `scoop install arboveil/arboveil`; update with `scoop update arboveil`.
- **Homebrew (macOS and Linux):** `brew install niks0501/arboveil/arboveil`; update with `brew upgrade niks0501/arboveil/arboveil`.
- **Manual:** match your OS and CPU (amd64 or arm64), verify against `SHA256SUMS` at [GitHub Releases](https://github.com/niks0501/arboveil/releases), then extract. Replace only your manual copy when updating.
- **Go:** `go install github.com/niks0501/arboveil/cmd/arboveil@latest` (requires Go as declared in `go.mod`).

Fresh installs, upgrades from v0.1.0 to v0.2.0 and repeat updates passed with Scoop on Windows x64 and Homebrew on Ubuntu x64 and macOS ARM64. Other manager CPUs, permanent PATH, GUI launches and Gatekeeper remain unverified. Direct installer tests used real archives and staged scripts on all six targets.

Check the install with `arboveil --version`. Binaries built from a git checkout report `dev`.

Using Orca? Save [project Quick Commands](https://niks0501.github.io/arboveil/docs/agents/#orca-quick-commands) to preview, check and stop services from a linked worktree’s tab bar without startup hooks.

Using T3 Code? Append the three Bash actions from [the template](docs/integrations/t3.json) to your project’s `t3.json` scripts without replacing other settings. [Import them individually or use PowerShell](https://niks0501.github.io/arboveil/docs/agents/#t3-code-actions) for linked worktree threads.

Already using Playwright Test? After an authorized preview, the [opt-in example](docs/integrations/arboveil-preview) checks the assigned linked checkout and running service before using the injected origin. [Follow the setup and safety checks](https://niks0501.github.io/arboveil/docs/agents/#playwright-test). Keep your normal config and CI command.

### Optional agent skill

Every package embeds the same [guide](internal/onboarding/SKILL.md). Installing or starting Arboveil does not install instructions or hooks. Run these commands anywhere, even offline outside Git:

```bash
arboveil skill install --global --dry-run
arboveil skill install --global
arboveil skill status --global --json
```

After upgrading, optionally run `arboveil skill update --global`. To remove managed guides before uninstalling, run `arboveil skill uninstall --global`.

The default covers all four hosts. Limit any command with `--targets codex,gemini,claude,antigravity` or a subset. Selecting or removing either shared target affects both.

| User file | Visibility |
| --- | --- |
| `~/.agents/skills/arboveil/SKILL.md` | Codex, Gemini CLI and Antigravity App/CLI |
| `~/.claude/skills/arboveil/SKILL.md` | Claude Code |
| `~/.gemini/config/skills/arboveil/SKILL.md` | Antigravity including standalone IDE; App/CLI prefer this over the shared copy |

`~` means the OS user home (`USERPROFILE` on Windows, `HOME` on Unix). For a scoped install use `--user-home` with an existing absolute directory. For skill commands it overrides explicit `--home`, then the OS home. `ARBOVEIL_HOME` is runtime state, not a skill destination.

[Skill JSON](docs/schemas/skill.schema.json) shows the starting state and planned or performed action per destination, plus resulting Antigravity shadowing. Run status after upgrading the binary. Install fills missing locations; update only replaces known stale copies. Ownership is recorded in the guide, not an external registry. Arboveil recognizes exact bundled bytes, the SHA-256 digests of unchanged v1 and v2 guides and the original generator’s SHA-256. It refuses edited, unknown or unsafe destinations; back up and reconcile them yourself. Uninstall before removing the package: package managers leave these files behind. No command here sets global hooks or writes global `AGENTS.md`.

For a repository instead, `arboveil integrate --harnesses codex,gemini,antigravity,claude-skill --json` adds the shared guide, a marked `AGENTS.md` agreement and the Claude guide without hooks. `universal` (default), `agents`, `infinitary`, `codex`, `gemini`, `gemini-cli` and `antigravity` share one target. `claude-code` aliases `claude-skill`. The existing `claude` target also configures hooks; `all` includes Claude, Pi and Git execution. Use those only in trusted projects.

`--harnesses` and the project and skill sections of `inspect` target the main checkout even from a linked worktree. Commit and bring the files into other checkouts to share them there. Project instructions can shadow user instructions. `inspect --json` reports project `skill_states`; `doctor` checks integration files, not whether a live agent loaded them.

#### Parallel check replies (guide v3)

For an authorized parallel preview or test in a configured project, the worker replies in the existing task. No extra service, saved report or hook. Skip unrelated tasks; solo workflows stay the same.

> billing · 42ac19d dirty · `http://billing.shop.localhost:1355` · cart failed · branch-only (combined untested) · cleanup pending: host

Use a safe label and test ID, not paths, arguments, logs or secrets. Read HEAD and check Git status including untracked files before and after. Verify the actual local target and a fresh build marker covering the revision and edits. Recheck after changes or process reuse. If attribution is uncertain, report **unknown** even if the test exited successfully. Preserve failures. Only check combined changes when requested in a host-supplied checkout; never merge. Naming a cleanup owner does not authorize teardown.

Use the project's runner or the [optional Playwright example](docs/integrations/arboveil-preview). For requested [parallel diagnostics](#troubleshooting-parallel-previews), substitute `doctor --parallel --json` for ordinary doctor, not an additional probe. A passing doctor can reset project breakers; never clear one unasked.

#### When Arboveil fails: fallback to the default workflow

Guide v3 keeps the preflight (`arboveil version --json`, `arboveil bypass status --json`, `arboveil doctor --json` when indicated), safety gate and per-harness default workflow.

| Harness | Default workflow when Arboveil is unavailable |
| --- | --- |
| Infinitary | Never call `wt new`/`wt rm`; stay in the assigned task worktree, run native commands (`infinitary-load-axi` for heavy runs), preview with `infinitary-browser-axi --start` or `infinitary-stops-axi`, and note the fallback in the task report |
| Claude Code | Native checkout, `--worktree` or plain `git worktree`, local dev server; do not rely on `WorktreeRemove` |
| Codex | Active workspace, standard `git`, project scripts |
| Gemini CLI | Standard checkout and terminal commands |
| Antigravity App/CLI/IDE | Native workspace terminal and built-in browser preview |

Agents fail open only when an error is `fallback_safe: true`. They stop on `fallback_safe: false` (`LIVE_KEY_BLOCKED`, stale lease ownership, unverified destructive cleanup) and never recursively delete directories that may hold Arboveil NTFS junctions. By default coding, builds and unit tests continue immediately; unisolated live previews and migrations ask first when `arboveil.toml` configures database, mail, webhook, Redis or storage isolation guards (the user may choose warn-and-run instead).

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

## Sleeping previews and fleet status

Open [localhost:1355](http://localhost:1355/) to see worktrees, service names, preview states and inbox links. The page uses no JavaScript or external assets. Refresh for a new snapshot, or send `Accept: application/json` for the route list. `status --json` and `ls --json` include `preview_state`.

After 15 minutes without preview traffic the daemon stops the worktree's service processes, keeping its routes, isolated database, `.env` and inbox. Set the top-level `idle_sleep` duration to `"0"` for background workers or clients using upstream ports directly. Open HTTP streams and WebSockets keep a preview awake; visiting the fleet or inbox does not. The next routed request waits for readiness. Concurrent requests share one startup, including WebSocket upgrades. A failed wake returns 503; retry after fixing the service. Run `up --restart` to apply new settings. Explicit `down`, `clean` and daemon shutdown disable automatic wake.

### MySQL and MariaDB

With `migrate_cmd`, the first isolated hydration provisions normally. The daemon then builds one spare per project in the background. A new checkout can claim it once (`database.warm: true`); the daemon replenishes it asynchronously. An empty or mismatched pool falls back to normal provisioning. The key covers the connection, command, local script arguments, `database/{migrations,seeders,schema}`, `migrations`, `prisma`, `drizzle` and `schema.sql`. Put schema inputs there. Migration commands must honor the injected database environment over on-disk defaults and be safe to run in the background without other side effects. Use the returned database name rather than constructing one from the branch. Run `db reset` on a hydrated worktree to recreate that exact database. A normal daemon shutdown retires unclaimed spares.

Without `migrate_cmd`, hydration copies current seed data on demand instead of caching a stale snapshot. It recreates foreign keys, dependent views and triggers under the connecting user. Grant access to read definitions and create these objects. Use migrations for stored routines, external schema dependencies or different security definers.

## Repeated commands and cleanup

- `hydrate --json` and `up --json` each use one authenticated daemon request when warm. Hydration checks file sizes and nanosecond modification times, including the source and generated env files, dependency lockfiles and manifest. Use `--fresh-deps` to bypass reuse after changes that preserve timestamps. Explicit hydration still runs configured hooks. Hooks, migrations and installs inherit the invoking shell’s environment, passed over the authenticated local connection.
- `up --json` reports `reused: true` when it reuses a running stack with the same configuration and environment. Use `up --restart` after changing application code that does not hot-reload. Independent services start together; each dependency wave waits for readiness. Windows launches plain executables directly, retaining the shell for scripts and shell operators.
- `status --json` returns the current lease, services, origins, database, up to five recent 5xx traces with matching stderr, unread inbox count and `browser_profile_dir` without starting application services. Pass this directory to the browser as its user data directory. Close the browser before `clean`: the profile is temporary and lives under `.arboveil`.
- `ls --json` reconciles orphaned worktrees and fetches service status in one request. It returns the last completed Git dirty and merged checks immediately and, after responding, refreshes snapshots older than one second in the background, one Git process at a time. If a branch has not been checked, `git_checked_at` is absent and the flags are not yet known. Use `ls --refresh` to wait for a new check before acting on branch state.
- `gc --deps --keep 3` retains the three most recently used **unused** pools and all live pools. Without `--keep`, it removes all unused pools. Background cleanup removes unused pools after 30 days and evicts the oldest unused pools when total size exceeds 5 GB. `clean` removes only the current lease and its managed resources. The daemon alone writes `state.db`, restores SMTP port reservations on startup (or assigns a new port if occupied) and can exit after inactivity when no running or sleeping previews or exec children remain and no unread captures remain. Captures reset the idle timer; listing the inbox marks its messages read, allowing it to exit after inactivity.
- Switching branches in a database-backed worktree replaces its old isolated copy after verifying the original target. Local changes in that old copy do not carry over.
- Keep database credentials in the main checkout's env files. Cleanup records the server identity and env source, not passwords. If an explicit DSN disappears with the configuration or the server no longer matches, restore the original settings so cleanup can retry safely.
- `doctor --json` exits 1 for failures, including invalid hook JSON, broken junction writes and unreachable configured databases. Wildcard DNS can differ between the browser and OS, so a failed OS lookup is a warning.

### Troubleshooting parallel previews

Run `arboveil doctor --parallel --json` in the affected checkout before starting another preview. Omit `--json` for text. The same configuration rules apply: an explicit `--config` wins; otherwise doctor looks in the current checkout, then main. Service numbers start at 1 in sorted service-name order.

| Check in `checks[]` | What to review |
| --- | --- |
| `parallel_command_port` | Replace a literal `--port 3000` or `--port=3000` with the assigned `${PORT}`, or let the app read its environment. |
| `parallel_env_port` | Remove a fixed numeric `PORT` from the service environment. |
| `parallel_ready_port` | Point the loopback HTTP, HTTPS or TCP probe at the assigned port, not another checkout's server. |
| `parallel_cwd` | Use a directory in this checkout rather than starting the service from a sibling. |

Older binaries may silently ignore the flag. Look for `parallel_config`: absent means unsupported or unknown, `warn` means diagnosis unavailable, and `ok` means only that the static review ran. Check the rest of the report separately. Intentional sharing can trigger warnings. Opaque scripts (including those reading `process.env.PORT`), shell expansion, regex probes and filesystem links remain unverified. No result proves isolation or authorizes bypass.

The extra checks read only settings already loaded. They do not start services, inspect application code, probe endpoints, write files or apply fixes. Normal doctor still runs, including local tool, network and configured database probes and a temporary linked write. A passing run can reset open project breakers even with warnings. Existing failures still exit 1.

### Shared proxy settings

Set `ARBOVEIL_PROXY_PORT` or put `[proxy]` and `port = 1355` on separate lines in `~/.arboveil/config.toml` (under `ARBOVEIL_HOME` if set). The environment takes precedence. Legacy project ports are only a fallback when starting the daemon. Restart the daemon after changing the port. `[env].ports` is deprecated and ignored; use `${PORT}` in service commands and `${ORIGIN}` in env rewrites.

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
