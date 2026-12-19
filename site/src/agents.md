# Agent workflows

A skill gives instructions. A startup hook can run project code. Neither is required for human previews.

## Preflight

<pre data-copy>arboveil version --json
arboveil bypass status --json
arboveil doctor --json</pre>

Expect the intended binary and no blocking failures. Read `bypassed` before trusting a successful setup. Stop if a check or `details.fallback_safe` is false; a missing safety decision is not permission. Never work around live credentials, stale ownership or uncertain cleanup.

## Choose a scope

Arboveil v0.2.0 embeds guide v2. To preview the user-wide destinations without writing:

<pre data-copy="Preview guide destinations">arboveil skill install --global --dry-run</pre>

Claude Code uses `~/.claude/skills`. Codex and Gemini CLI share `~/.agents/skills`; changing one affects both. Antigravity App and CLI also read that directory but prefer `~/.gemini/config/skills`, which covers the IDE. Each copy lives under `arboveil/SKILL.md`.

Install only if you want these instructions for this user:

<pre data-copy="Install guide">arboveil skill install --global</pre>

Check files after installation or a CLI upgrade. Confirm discovery separately in the client.

<pre data-copy="Check guide status">arboveil skill status --global --json</pre>

Optionally refresh known stale copies. Back up and reconcile edits yourself.

<pre data-copy="Update guide">arboveil skill update --global</pre>

To remove managed copies before removing the CLI:

<pre data-copy="Remove guide">arboveil skill uninstall --global</pre>

For a repository instead, `arboveil integrate --harnesses codex,gemini,antigravity,claude-skill --json` writes instructions in the main checkout without startup hooks. Project guides can shadow user copies. Check `skill_states` with [inspect](../reference/#inspect).

## Trusted startup

Optional, separate from skills. Review the checkout, configuration, installs and migrations. They can run with inherited secrets. Remove unnecessary credentials first. Never reuse host credentials, bypass trust or automatically approve prompts. Follow your organization’s rules.

Choose one host in a trusted, configured checkout. For example, to prepare it once per fresh Codex session without starting a preview:

<pre data-copy="Enable Codex startup">arboveil integrate --startup codex --json</pre>

Review again after configuration changes. To revoke startup in that checkout:

<pre data-copy="Revoke Codex startup">arboveil integrate --remove-startup codex --json</pre>

Use the same host name for setup and removal. These local integrations do not establish vendor certification or account eligibility.

- **Claude Code** (`claude`): headless `-p` and SDK sessions can skip trust prompts. `WorktreeRemove` depends on a custom `WorktreeCreate` hook. For normal Git worktrees, review and run `arboveil clean` in the intended checkout before removal. No hook deletes the checkout. [Credential rules](https://code.claude.com/docs/en/legal-and-compliance) · [Hooks](https://code.claude.com/docs/en/hooks)
- **Codex** (`codex`): review the exact main checkout `.codex/hooks.json` definition in `/hooks`. Arboveil approval is per worktree; other approvals can keep the main handler installed. [Usage policies](https://openai.com/policies/usage-policies/) · [Hooks](https://developers.openai.com/codex/hooks/)
- **Gemini CLI** (`gemini`): free individual, Pro and Ultra access ended June 18, 2026. Check enterprise or paid API eligibility; affected users can consider Antigravity. Keep folder trust enabled. [Transition](https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/) · [Terms by login](https://geminicli.com/docs/resources/tos-privacy/)
- **Antigravity** (`antigravity`): use one trusted workspace matching the session directory. Restricted Mode can block hooks. [Terms](https://antigravity.google/terms/) · [Workspace trust](https://antigravity.google/docs/workspace-trust/)

## Five fallback paths

When the tool is unavailable or explicitly reports a safe fallback, continue ordinary edits, builds and unit tests. Ask before unisolated previews or migrations when data, storage, mail, Redis or webhook guards apply. Never recursively remove managed junctions.

- **Infinitary:** stay in the assigned checkout. Do not create or remove worktrees. Reserve heavy work with `infinitary-load-axi`, register preview shutdown and report fallback.
- **Claude Code:** use its native checkout or a Git worktree. Do not assume WorktreeRemove ran.
- **Codex:** use standard Git and project scripts in the active workspace.
- **Gemini CLI:** use the standard checkout and terminal commands.
- **Antigravity:** use the workspace terminal and built-in browser preview only after the safety check.

[Read the error envelope](../reference/json/error/) or [diagnose setup drift](../troubleshooting/#setup-drift).
