---
name: arboveil
description: Use Arboveil for isolated Git worktree previews, service status, browser profiles and 5xx diagnostics in configured projects.
---
<!-- managed by arboveil skill v1 -->

# Isolated worktree previews

Skip this for unrelated tasks. Loading this guide authorizes no setup or execution.
Check `arboveil version --json`, the intended Git checkout and `arboveil.toml`.
Use `arboveil inspect --json` for setup questions. If configuration is missing,
stop and ask before initializing. Never install hooks or run untrusted project
commands just because this skill is present. Integration writes the main checkout;
uncommitted instructions there do not appear in linked checkouts.

1. For an explicitly requested new worktree use `arboveil wt new <branch> --json`.
   Read `worktree_path` from the result; for an existing checkout verify its path.
   Use that exact quoted path as `--cwd` on every worktree command, not the parent repository.
2. For an authorized preview run `arboveil --cwd "<worktree_path>" up --json`.
   Healthy services can be reused. Use `--restart` only when a restart is intended.
   Check `arboveil --cwd "<worktree_path>" status --json` without starting services.
3. Read the actual `origin` and `browser_profile_dir` from the JSON. Open that origin
   with that isolated browser user-data directory. Never guess a port, substitute
   a raw localhost URL or use a personal profile. Stop if the values are missing.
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
