# Agent workflows

A skill gives instructions. A startup hook can run project code. Neither is required for human previews.

## Preflight

<pre data-copy>arboveil version --json
arboveil bypass status --json
arboveil doctor --json</pre>

Expect the intended binary and no blocking failures. Read `bypassed` before trusting a successful setup. Stop if a check or `details.fallback_safe` is false; a missing safety decision is not permission. Never work around live credentials, stale ownership or uncertain cleanup.

## Orca Quick Commands

In Orca v1.4.315, open **Settings → Quick Commands**. Save three **terminal commands** (not agent prompts) with **Project** scope for this repository, not Global. Use each bold label and copy its command separately.

**Preview**

<pre data-copy="Orca Preview">arboveil up --json</pre>

**Status**

<pre data-copy="Orca Status">arboveil status --json</pre>

**Stop**

<pre data-copy="Orca Stop">arboveil down --json</pre>

Follow [Parallel previews](#parallel-previews) before running anything. Choose the command from the **local worktree’s tab bar** to open a fresh terminal. Project scope controls visibility, not the working directory. Don’t insert into an existing shell, use a floating or remote terminal, or rely on setup variables. If shell startup changes directories, use a terminal at the verified root instead.

Skip `orca.yaml` setup and archive hooks. Archive can run from the primary checkout, and removal can skip hooks. To remove the shortcuts, delete these three Project entries in Quick Commands. That doesn’t stop services or free leases.

## T3 Code actions

In T3 Code v0.1.17, share **Preview**, **Status** and **Stop** with your team. The [template](https://github.com/niks0501/arboveil/blob/main/docs/integrations/t3.json) runs in Bash and PowerShell alike. It needs an Arboveil release newer than v0.2.2; on v0.2.2 or earlier use [the v0.2.2 template](https://github.com/niks0501/arboveil/blob/v0.2.2/docs/integrations/t3.json) or the PowerShell commands below.

1. Review the commands. If your project has no root `t3.json`, copy the template there. Otherwise append just the three objects to `scripts` (50 maximum). Keep existing actions, settings and thread defaults.
2. In **Settings → Projects → Actions**, select the project and use **Import from t3.json** for each action. T3 hides matches by name (ignoring case) or exact command. Reuse identical actions or rename conflicts in the template first. Check project overrides and inherited actions before running; don’t reset them.
3. Follow [Parallel previews](#parallel-previews), then run from the linked **Worktree** thread’s details panel, never **Local**. T3 can fall back to the project root. `--linked-only` refuses the main checkout, and `--expect-env` requires `T3CODE_WORKTREE_PATH` to name the current linked Git root. Never set it yourself. Only `"ok": true` confirms an action.

Keep creation and settle triggers off. Don’t set a preview URL: use the returned origin and profile. To undo, remove only these entries from Actions and the project file. This doesn’t stop or clean a preview.

**v0.2.2 or earlier in PowerShell 7 on Windows:** instead of importing that release’s Bash commands, add each action manually at project scope. Copy one line per command.

**Preview**

<pre data-copy="T3 PowerShell Preview">if ($env:T3CODE_WORKTREE_PATH -and $PWD.Path -ceq $env:T3CODE_WORKTREE_PATH -and (git rev-parse --show-toplevel) -ceq $PWD.Path.Replace('\','/') -and (Test-Path -LiteralPath (git rev-parse --git-path commondir) -PathType Leaf)) { arboveil --cwd "$env:T3CODE_WORKTREE_PATH" up --json } else { throw 'Expected linked worktree root' }</pre>

**Status**

<pre data-copy="T3 PowerShell Status">if ($env:T3CODE_WORKTREE_PATH -and $PWD.Path -ceq $env:T3CODE_WORKTREE_PATH -and (git rev-parse --show-toplevel) -ceq $PWD.Path.Replace('\','/') -and (Test-Path -LiteralPath (git rev-parse --git-path commondir) -PathType Leaf)) { arboveil --cwd "$env:T3CODE_WORKTREE_PATH" status --json } else { throw 'Expected linked worktree root' }</pre>

**Stop**

<pre data-copy="T3 PowerShell Stop">if ($env:T3CODE_WORKTREE_PATH -and $PWD.Path -ceq $env:T3CODE_WORKTREE_PATH -and (git rev-parse --show-toplevel) -ceq $PWD.Path.Replace('\','/') -and (Test-Path -LiteralPath (git rev-parse --git-path commondir) -PathType Leaf)) { arboveil --cwd "$env:T3CODE_WORKTREE_PATH" down --json } else { throw 'Expected linked worktree root' }</pre>

## Parallel previews

Let the host manage Git. Give each independent preview its own local linked worktree. Agents in one checkout share a stack. Arboveil manages only the runtime resources you configure.

1. **Verify the target before each action.** In a fresh worktree terminal, compare `git rev-parse --show-toplevel` with the host’s selected path and `git worktree list --porcelain`. Require an exact linked entry, not the first (main) checkout. Stop if the path is missing, points to an ordinary folder or doesn’t match.
2. **Review trust and isolation.** Check the effective `arboveil.toml`, dependencies, hooks and inherited environment. Keep trust prompts. Remove live credentials and connection strings. Don’t link shared data directories. Services must use `PORT`, the isolated database and storage paths, `MAIL_PORT` and `ARBOVEIL_WEBHOOK_URL`. Hard-coded URLs, external databases, Docker names and third-party services aren’t automatically isolated.
3. **Run [Preflight](#preflight).** Check existing startup automation first. Run **Preview** only on demand: it already prepares the checkout. Don’t add another setup step or start a second dev server.
4. **Check Preview and Status.** Require successful JSON (`ok: true`, not `bypassed`) even on exit zero. Match `worktree.worktree_path` to the verified root. Confirm services are ready and data targets are private. Open the returned `origin` with `browser_profile_dir` as the browser’s user data directory, never a guessed port or personal profile. Use `arboveil exec --` for commands needing injected settings.
5. **Close the browser profile, then Stop.** Check that `stopped` is true and `worktree` matches. Stop keeps the lease and data. In v0.2, even setup alone uses one of 15 leases per project, with or without Redis, and the sixteenth fails rather than sharing. In releases newer than v0.2.2, only numbered Redis databases are limited to 15; see the repository README's Redis isolation section.
6. **Before host removal**, confirm ownership and that everyone is finished. Only then run `arboveil clean --json` manually at that root. It can run hooks and drop the clone. Verify `ok: true`, the matching `worktree` and expected cleanup before letting the host remove it. Never automate cleanup or use `wt rm`. Stop if anything is uncertain.

If tooling is missing or fallback is explicitly safe, continue ordinary coding. Ask before unprotected previews or migrations when guards apply. Never bypass a safety refusal. See [fallback paths](#five-fallback-paths).

## Playwright Test

Test the assigned preview, not another branch already listening on a familiar port. This optional example is for JS or TS projects with Node 24, `@playwright/test` and Chromium already installed.

1. Review and copy the [four example files](https://github.com/niks0501/arboveil/tree/main/docs/integrations/arboveil-preview) into a new `arboveil-preview/` at the project root. Keep native and CI commands unchanged. Check custom discovery rules first: only the separate config should collect `preview.check.mjs`.
2. In `target.mjs`, replace `web` with the expected service serving `/`. Adapt the `h1` assertion to a visible change unique to this build. Choose the expected text independently of the page.
3. Follow [Parallel previews](#parallel-previews) through step 4, including trust review and [Preflight](#preflight). Only after explicit preview approval and a successful `up`, run from the verified linked root. In Bash, `HOST_ROOT` must come from the host’s absolute assignment, not the current directory. Replace `billing` with your expected heading.

<pre data-copy="Playwright preview">node arboveil-preview/run.mjs "$HOST_ROOT" "billing"</pre>

The launcher checks Git, bypass and current status before `arboveil --cwd <root> exec -- …`. **Exec can hydrate**, including installs, hooks and migrations. Review the effective config including main fallback, the trusted CLI on `PATH`, and environment overrides. Reserve `PREVIEW_TARGET` and `PREVIEW_HEADING` for the launcher. Never set `ARBOVEIL_ORIGIN` yourself.

The launcher selects `--config arboveil-preview/preview.config.mjs`. It rechecks the running service and matches the injected origin before setting `use.baseURL` for `page.goto('/')`. There’s no `webServer`, server reuse option or localhost fallback. Use fresh test contexts, never shared `storageState` or a personal profile. Keep `browser_profile_dir` for manual browsing.

**A matching address doesn’t prove the build.** Absolute URLs, redirects and project or fixture overrides can leave the preview. Check destinations before testing: a final URL assertion cannot prevent a request. A reused process may serve stale files. Rebuild and request an approved restart if needed. A branch pass doesn’t test combined changes.

On refusal, stop this check and follow [fallback guidance](#five-fallback-paths). After testing, close browsers and return to steps 5–6 for explicit stop and cleanup. Removing the example folder does neither. On Windows, a daemon started inside a worktree can block its removal. Don’t force deletion or stop a shared daemon while others use it.

## Choose a scope

Arboveil v0.2.0 embeds guide v2. Check `bundled_version` in skill status before following newer instructions.

**Guide v3:** For an authorized parallel check in a configured project, reply in the existing task. Skip unrelated tasks and leave solo work unchanged.

> billing · 42ac19d dirty · `http://billing.shop.localhost:1355` · cart failed · branch-only (combined untested) · cleanup pending: host

Use safe labels, not paths, arguments, logs or secrets. Check HEAD and Git status before and after. Verify the local origin and a fresh build marker covering edits, especially after reuse. Without proof, report **unknown**, not a pass. Test combined changes only on request in a host-supplied checkout. Never merge or infer cleanup permission.

For requested diagnostics only, substitute `doctor --parallel --json` for ordinary doctor. Older binaries can ignore the flag. Missing `parallel_config` means unknown; `ok` covers static review only. A pass can reset breakers. Never reset one unasked.

**Guide v4**, bundled with releases newer than v0.2.2, also covers `--compact`, the `--linked-only` and `--expect-env` guards, `exec` limits, filtered and waiting reads, `gc --db`, the preview limit and shared services. An installed v3 copy is upgraded by `arboveil skill update --global`.

To preview the user-wide destinations without writing:

<pre data-copy="Preview guide destinations">arboveil skill install --global --dry-run</pre>

Claude Code uses `~/.claude/skills`. Codex and Gemini CLI share `~/.agents/skills`, as do Cursor and OpenCode in releases newer than v0.2.2; changing that copy affects each of them. Antigravity App and CLI also read that directory but prefer `~/.gemini/config/skills`, which covers the IDE. Each copy lives under `arboveil/SKILL.md`.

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
