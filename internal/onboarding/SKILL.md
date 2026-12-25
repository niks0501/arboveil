---
name: arboveil
description: Use Arboveil for isolated Git worktree previews, service status, browser profiles and 5xx diagnostics in configured projects, with a preflight and a per-harness fallback to the default workflow when Arboveil fails.
---
<!-- managed by arboveil skill v4 -->

# Isolated worktree previews

Skip this for unrelated tasks. Loading this guide authorizes no setup or execution.
Check `arboveil version --json`, the intended Git checkout and `arboveil.toml`.
Use `arboveil inspect --json` for setup questions. If configuration is missing,
stop and ask before initializing. Never install hooks or run untrusted project
commands just because this skill is present. Integration writes the main checkout;
uncommitted instructions there do not appear in linked checkouts.

## Preflight

Before the first Arboveil command of a task:

1. Run `arboveil version --json` and `arboveil bypass status --json`. If the binary is
   missing, `ARBOVEIL_DISABLE=1` is set, a bypass is on or the breaker is open, use
   the default workflow below. Do not turn bypass off or reset a breaker unasked.
2. If Arboveil commands were healthy, run `arboveil doctor --json` once when anything
   looks wrong (parse errors, hook drift, package-manager or Git changes). Read
   `fallback_safe`, `recommended_mode` and `fallback_hint` in its output and in
   error `details`; they are advice to review, not commands to run blindly.
3. Arboveil is optional tooling. A failure never justifies skipping your task.

## Safety gate

Fail open (use the default workflow) only when the error says `fallback_safe: true`,
or has no classification and is plainly a tooling failure: missing binary, hook
timeout or payload drift, Git metadata parse error, daemon or proxy startup failure,
dependency-engine failure.

Always stop and report, never fall back, when `fallback_safe` is `false` or the code is
`LIVE_KEY_BLOCKED`, a stale or changed lease (`LEASE_CHANGED`, `LEASE_REPLACE_FAILED`),
or a removal that could not be verified (dirty or unpushed worktree, failed Git check,
unsafe dependency target). Falling back would skip the protection the guard gave.
Never recursively delete a directory that may hold Arboveil dependency links (NTFS
junctions or symlinks): recursive deletion can follow them into shared stores.
Use `arboveil clean --json` or leave the directory in place.

Guard policy while Arboveil is unavailable (default ask-when-guarded):

- Coding, builds, linting and unit tests: continue immediately in the default workflow.
- Live previews without Arboveil isolation, and database migrations: if `arboveil.toml`
  configures `[database]` (mode other than `none`) or `[guard]` mail, webhook, Redis or
  storage isolation, ask the user first. Without those guards, continue and note it.
- If the user chose warn-and-run, continue and state the missing isolation in your report.

## Default workflow per harness

Use the harness's own workflow, and say in your final report that Arboveil was bypassed and why.

| Harness | Fallback |
| --- | --- |
| Infinitary | Never call `arboveil wt new` or `wt rm`. Stay in the assigned task worktree. Run the project's native build, test and dev commands; wrap heavy runs in `infinitary-load-axi run`. Preview with `infinitary-browser-axi open <url> --start '<command>'` or register cleanup with `infinitary-stops-axi add`. |
| Claude Code | Use the native checkout or `claude --worktree`, or plain `git worktree add`; run the project's dev server locally. Do not rely on a WorktreeRemove hook for cleanup; remove with `git worktree remove` after checking status. |
| Codex | Work in the active workspace with standard `git` and the project's scripts directly. |
| Gemini CLI | Use the standard checkout and terminal commands. |
| Antigravity App, CLI, IDE | Use the native workspace terminal and the built-in browser preview. |

Fallback never skips verification: run the project's tests and check the result yourself.

## Normal workflow

1. For an explicitly requested new worktree use `arboveil wt new <branch> --json`
   (not under Infinitary, which assigns its own worktree).
   Read `worktree_path` from the result; for an existing checkout verify its path.
   Use that exact quoted path as `--cwd` on every worktree command, not the parent repository.
2. For an authorized preview run `arboveil --cwd "<worktree_path>" up --json`.
   Healthy services can be reused. Use `--restart` only when a restart is intended.
   Check `arboveil --cwd "<worktree_path>" status --json` without starting services.
3. Read the actual `origin` and `browser_profile_dir` from the JSON. Open that origin
   with that isolated browser user-data directory. Never guess a port, substitute
   a raw localhost URL or use a personal profile. If the values are missing, treat
   it as an Arboveil failure and apply the safety gate.
4. For HTTP 5xx inspect `recent_5xx` and `arboveil --cwd "<worktree_path>" trace --errors --json`.
   Correlate backend stderr and response snippets; keep secrets out of reports.
   Use `doctor --json` for setup failures and `inbox --json` for captured mail or webhooks.
5. Check exit status and `ok`. On failure read `code`, `reason`, optional `details` and
   `fix_command`; review the suggestion rather than executing it automatically.
   Use matching-version Draft 2020-12 contracts under `docs/schemas/` (e.g.
   `wt-new.schema.json`, `up.schema.json`, `status.schema.json`, `error.schema.json`).
   Upstream: https://github.com/niks0501/arboveil/tree/main/docs/schemas (main may differ).
6. Close the isolated browser before teardown. Require explicit intent and verify the
   target before `down`, `db reset`, `clean`, orphan cleanup or `wt rm`. Never infer
   permission to use `--force`, discard changes or recursively delete dependency links.

## Small output, bounded commands and limits

These need a release newer than v0.2.2. An older binary may ignore an unknown flag,
so confirm `arboveil --help` lists a guard before relying on it.

- Add `--compact` (`-c`) for the same JSON on one line; with `exec`, put it before the command.
- `--linked-only` refuses the main checkout; `--expect-env <VAR>` refuses unless
  that variable holds the current worktree's absolute path. Never drop either to
  get past its refusal.
- `arboveil --cwd "<worktree_path>" exec --json --timeout 5m -- <command>` stops
  the whole process tree at the limit. `--service <name>` uses that service's
  directory and environment; `--no-hydrate` never installs, migrates or runs hooks
  and fails with `NOT_HYDRATED`. Output is truncated unless `--full-output`.
- Read less: `logs --summary`, `ls --summary`, and on `logs`, `trace` and `inbox`
  `--since 5m` or `--grep <regexp>`; `logs` and `trace` take `--service`, `trace`
  and `inbox` take `--path`, `trace` takes `--status 5xx`. Instead of polling, use
  `--wait 30s` (at most 60s; `timed_out: true` means no match).
- `gc --db --dry-run --json` lists unused database templates and abandoned builds.
  Run `gc --db` only on request.
- `max_active_previews` (top of `~/.arboveil/config.toml`, or
  `ARBOVEIL_MAX_ACTIVE_PREVIEWS`) sleeps the least recently visited idle preview
  past the limit. It is the user's machine setting; change it only when asked.
- `[shared_services.<name>]` in `arboveil.toml` (`ready`, optional `start_cmd`)
  is one backing stack for all worktrees. `start_cmd` is a project command: review
  it like a hook. Arboveil never stops a shared service, and neither should you.

## Parallel preview or test reply

Only for an authorized parallel check in a configured project. Keep solo work
unchanged. Stay in the host-assigned checkout. Test combined changes only on
request in a separate checkout supplied by the host; never merge to make one.

- For requested conflict diagnosis, use `doctor --parallel --json` **instead of**
  ordinary doctor, not as an extra probe. A pass can reset project breakers;
  never run it to clear one unasked. Older binaries may ignore the flag:
  missing `parallel_config` means unknown, `warn` unavailable, `ok` only a
  static review. Check individual warnings; none prove isolation.
- At the verified root, check `git rev-parse --verify HEAD` and independently run
  `git status --porcelain=v1 --untracked-files=all --ignore-submodules=none`
  before and after testing. Only successful empty status means clean; changes
  mean dirty. Failed or incomplete readings are unknown. Keep filenames private.
- Match the running service and checked local origin to the assignment. For
  Playwright Test, use the opt-in `docs/integrations/arboveil-preview` example
  when adopted (exec can hydrate; check trust first). Otherwise use the project's
  own runner bound to that origin. Verify the actual destination and a fresh
  app/build marker tied to the tested revision and any edits. Status, Git and a
  matching URL alone cannot prove what ran. Recheck after changes or reuse;
  rebuild/restart only if authorized and retest. Without proof report unknown,
  not a pass. Preserve observed failures.

Reply to the lead in the existing task, not a new file or channel. Use a safe
label, actual revision and checkout state, checked local origin (scheme, host
and port only), short test ID and result, scope, and cleanup state and owner.
Use unknown for missing or sensitive fields. No paths, arguments, logs or secrets.

> billing · 42ac19d dirty · http://billing.shop.localhost:1355 · cart failed · branch-only (combined untested) · cleanup pending: host
