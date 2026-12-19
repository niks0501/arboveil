# Agent workflows

A skill gives instructions. A startup hook can run project code. Neither is required for human previews.

## Preflight

<pre data-copy>arboveil version --json
arboveil bypass status --json
arboveil doctor --json</pre>

Expect the intended binary and no blocking failures. Read `bypassed` before trusting a successful setup. Stop if a check or `details.fallback_safe` is false; a missing safety decision is not permission. Never work around live credentials, stale ownership or uncertain cleanup.

## Choose a scope

<pre data-copy>arboveil skill install --global --dry-run
arboveil skill status --global --json</pre>

Check destinations first. Remove `--dry-run` only if you want user-wide files. Codex and Gemini share a location; Antigravity can prefer its own copy. Use [skill update](../reference/#skill-update) only for a known, unchanged copy. Back up edits rather than overwriting them. Uninstall before removing the binary.

For a shared repository, review `arboveil integrate --harnesses codex,gemini,antigravity,claude-skill --json`. This writes instructions in the main checkout without startup hooks. Project guides can shadow user copies. Check `skill_states` with [inspect](../reference/#inspect), then confirm discovery in the client.

## Trusted startup

Review commands, migrations and environment first. Choose only the hosts you trust from `arboveil integrate --startup codex,gemini,claude,antigravity --json`. Expect preparation once per fresh session, not a running preview. Reapprove after configuration changes. Use `--remove-startup` with the same targets to revoke approval.

Codex reads the main hook but approves each checkout separately. Claude Code, Gemini CLI and Antigravity use checkout hooks. Antigravity needs one matching workspace. Claude’s removal event depends on how the worktree was created. No hook deletes the checkout. Check [integration options](../reference/#integrate) separately for Pi, Git and legacy Claude hooks.

## Five fallback paths

When the tool is unavailable or explicitly reports a safe fallback, continue ordinary edits, builds and unit tests. Ask before unisolated previews or migrations when data, storage, mail, Redis or webhook guards apply. Never recursively remove managed junctions.

- **Infinitary:** stay in the assigned checkout. Do not create or remove worktrees. Reserve heavy work with `infinitary-load-axi`, register preview shutdown and report fallback.
- **Claude Code:** use its native checkout or a Git worktree. Do not assume WorktreeRemove ran.
- **Codex:** use standard Git and project scripts in the active workspace.
- **Gemini CLI:** use the standard checkout and terminal commands.
- **Antigravity:** use the workspace terminal and built-in browser preview only after the safety check.

[Read the error envelope](../reference/json/error/) or [diagnose setup drift](../troubleshooting/#setup-drift).
