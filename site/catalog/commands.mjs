function flag(name, value, fallback, effect, aliases = [], inline = Boolean(value)) {
  return { name, value, default: fallback, effect, aliases, inline };
}

export const globalFlags = [
  flag('--json', '', 'false', 'Request JSON on stdout; diagnostics go to stderr. Help, native agent hooks and foreground daemon startup are exceptions.'),
  flag('--cwd', 'path', 'current directory', 'Select the working directory for checkout detection. An explicit path also takes precedence over generic hook input.'),
  flag('--home', 'path', 'ARBOVEIL_HOME or ~/.arboveil', 'Use a nonempty state directory. For skill operations this selects the user home instead, unless --user-home overrides it.'),
  flag('--config', 'path', 'worktree, then main arboveil.toml', 'Load this file instead of searching when a command reads project configuration. Does not redirect init.'),
];

const normal = '0 on success; 1 on error.';
const setup = '0 on success or bypass; 1 on error. Check bypassed first: true means setup did not run.';
const hookExit = '0 on success, skip, bypass or permitted fallback; 1 on a safety stop or an error that cannot fall back.';
const fresh = 'Skip warm dependency reuse and request a fresh install. Review the install command first.';
const help = flag('--help', '', 'false', 'Print usage as text, even with --json.', ['-h']);
const skillFlags = [
  flag('--global', '', 'required', 'Manage user files, not a repository skill. Must be true. Use integrate for a project.', ['-global']),
  flag('--dry-run', '', 'false', 'Report planned actions without writing files. Use --dry-run or --dry-run=true.', ['-dry-run']),
  flag('--targets', 'list', 'all', 'Repeat or separate names with commas: codex and gemini (gemini-cli) share one copy; claude (claude-code) and antigravity have separate copies.', ['-targets']),
  flag('--user-home', 'path', '--home or OS user home', 'Use an existing absolute user directory.', ['-user-home']),
  flag('--help', '', 'false', 'Print skill usage instead of applying the operation.', ['-h', '--h', '-help']),
];
const bypassFlags = [
  flag('--project', '', 'inside Git', 'Change the main repository’s local record. Requires Git; cannot combine with --global. Status reports both scopes.'),
  flag('--global', '', 'outside Git', 'Change the record in the runtime home. Cannot combine with --project. Status reports both scopes.'),
  flag('--reason', 'text', 'manual bypass', 'Store a scrubbed reason on enable only. Do not include secrets.'),
];
const hookFlags = [
  flag('--fail-open', '', 'true', 'Allow fallback only for eligible failures. The last policy flag wins. The default hook wait is 8s; ARBOVEIL_HOOK_TIMEOUT overrides it.', ['--fail-open=true']),
  flag('--strict', '', 'false', 'Return an error instead of falling back on failure. Does not cancel manual bypass.', ['--fail-open=false']),
];

function command(name, usage, schema, guide, effect, example, flags = [], exit = normal, aliases = []) {
  return { name, usage: `arboveil ${usage}`, aliases, flags, schema, guide, effect, exit, example: `arboveil ${example}` };
}

export const commands = [
  command('help', 'help', null, 'install',
    'Print general usage. Running without a command also shows help. Command-specific options are not all listed.', 'help', [], '0 after printing usage; 1 for a global parsing error.', ['-h', '--help']),
  command('version', 'version', 'version', 'install',
    'Show the release, OS and architecture without loading a project. An unstamped checkout build can report dev.', '--version --json', [], normal, ['-v', '--version']),
  command('inspect', 'inspect', 'inspect', 'quickstart',
    'Scan the main checkout for stacks, environment keys, warnings and suggested settings. Check skill files there and startup approval for the current checkout. Neither proves host loading.', 'inspect --json'),
  command('init', 'init [--defaults | --from-json <file|->]', 'init', 'quickstart',
    'Write or replace arboveil.toml in the main checkout and update ignore rules. Back up existing settings. Interactive prompts require a terminal without --json.', 'init --defaults --json', [
      flag('--defaults', '', 'false', 'Accept detected recommendations, including database mode, and enable the five guards. Review the result before setup.'),
      flag('--from-json', 'file|-', 'none', 'Read initialization answers from a file or stdin (-). A nonempty source takes precedence over --defaults.'),
    ], setup),
  command('doctor', 'doctor', 'doctor', 'troubleshooting',
    'Check configuration, tools, proxy access, live credentials and agent setup. A pass can reset open project breakers. Stop on live-key warnings (LIVE_KEY_BLOCKED) or checks[].fallback_safe = false.', 'doctor --json', [],
    '0 with no failed checks, including warnings; 1 on failure. A failing report uses the doctor schema, not a second error document.'),
  command('wt new', 'wt new <branch> [flags]', 'wt-new', 'quickstart',
    'Add a linked checkout and hydrate it if configured. Review project commands first. Read worktree_path and hydrated before continuing. A setup failure can leave the checkout in place.', 'wt new auth --json', [
      flag('--base', 'ref', 'main checkout HEAD for a new branch', 'Create the branch from this ref. Omit for an existing local branch.'),
      flag('--path', 'dir', 'sibling named <repo>-<branch slug>', 'Choose an absolute directory or one relative to the selected working directory.'),
      flag('--up', '', 'false', 'Start services during hydration with a 30-second readiness timeout.'),
      flag('--no-hydrate', '', 'false', 'Create only the checkout; also suppresses --up.'),
    ], '0 when created, even if not hydrated; 1 on error or bypass.', ['wt add']),
  command('hydrate', 'hydrate [--fresh-deps]', 'hydrate', 'isolation',
    'Prepare a lease, local endpoints, dependencies, configured data and hooks without starting preview services. Main checkout hydration preserves its environment files and original database.', 'hydrate --json', [
      flag('--fresh-deps', '', 'false', fresh),
    ], setup),
  command('up', 'up [flags]', 'up', 'lifecycle',
    'Hydrate and start or reuse services. Check bypassed before opening origin. Verify the app separately: HTTP 4xx can pass a readiness probe.', 'up --json', [
      flag('--restart', '', 'false', 'Restart instead of reusing the stack after configuration changes.'),
      flag('--fresh-deps', '', 'false', `${fresh} Also requests a restart.`),
      flag('--timeout', 'seconds', '30', 'Set a positive integer readiness timeout per service, optionally ending in s.'),
    ], setup),
  command('status', 'status', 'status', 'lifecycle',
    'Look up the current lease, origin, preview_state, services, database target, inbox and up to five recent 5xx responses. No lease returns NOT_HYDRATED.', 'status --json'),
  command('ls', 'ls [--all] [--refresh]', 'ls', 'lifecycle',
    'Reconcile orphaned leases before listing tracked worktrees. Check reaped for cleanup results. The list defaults to the current project when its configuration loads; otherwise all projects appear.', 'ls --refresh --json', [
      flag('--all', '', 'false', 'Include all projects in this runtime home.'),
      flag('--refresh', '', 'false', 'Refresh Git information instead of relying on cached snapshots. Unknown status does not mean clean.'),
    ]),
  command('exec', 'exec [--json] -- <command> [args...]', 'exec', 'isolation',
    'Hydrate, then run a trusted program in the worktree root. Worktree variables overlay the inherited environment. Put child options after --. JSON mode captures both streams instead of forwarding stdin.', 'exec --json -- node --version', [],
    '0 for a successful child. JSON mode returns the child’s nonzero exit code with the exec report. Text mode reports failure as 1. Setup errors and bypass return 1.'),
  command('logs', 'logs [service] [flags]', 'logs', 'troubleshooting',
    'Read service output for this worktree, across all services unless named. Each service retains up to 1,000 lines.', 'logs --stderr --tail 20 --json', [
      flag('--stderr', '', 'false', 'Exclude stdout.'),
      flag('--tail', 'count', '100', 'Request the last N lines with a positive integer.'),
    ]),
  command('trace', 'trace [--errors] [--limit <count>]', 'trace', 'troubleshooting',
    'Read recent proxy requests and correlated stderr when available. Only the latest 200 requests per worktree are retained; direct backend traffic is absent.', 'trace --errors --limit 5 --json', [
      flag('--errors', '', 'false', 'Only include responses with status 400 or higher.'),
      flag('--limit', 'count', '50', 'Request up to this many matching entries. Use a positive integer.'),
    ]),
  command('inbox', 'inbox [--clear]', 'inbox', 'isolation',
    'Read captured SMTP messages and webhooks for this worktree. Only apps using the local endpoints send here. Retention is 200 messages per worktree.', 'inbox --json', [
      flag('--clear', '', 'false', 'Delete captured messages instead of listing them. Save needed evidence first.'),
    ]),
  command('down', 'down', 'down', 'lifecycle',
    'Stop this preview and disable automatic wake. Keep the checkout, lease and isolated data. Run up to restart.', 'down --json', [], '0 even if the daemon is unavailable; 1 on a reported error.'),
  command('db reset', 'db reset', 'db-reset', 'isolation',
    'Replace the configured database copy, discarding local changes. Stop services, confirm a disposable linked checkout and verify its database target before resetting. Mode none rejects reset.', 'db reset --json'),
  command('clean', 'clean', 'clean', 'lifecycle',
    'Run configured pre-clean hooks, stop services, drop the leased database copy, unlink managed dependencies and release the lease. The Git checkout stays. Stop if ownership is unclear.', 'clean --json'),
  command('wt rm', 'wt rm <branch|path> [--force]', 'wt-rm', 'lifecycle',
    'Clean runtime state and remove a linked checkout, including ignored files, not its branch. The main checkout is protected. Back up data and verify Git status first.', 'wt rm auth --json', [
      flag('--force', '', 'false', 'Skip dirty and unpushed checks. Can lose work. Never use to resolve a failed Git check or uncertain cleanup target.', ['-f']),
    ], '0 after removal; 1 on refusal or failure, including unverifiable Git status without force.', ['wt remove', 'wt delete']),
  command('gc', 'gc --deps [--keep <count>]', 'gc', 'dependencies',
    'Delete unused dependency pools in this runtime home, not worktrees. Never manually recurse through pooled links.', 'gc --deps --keep 3 --json', [
      flag('--deps', '', 'required', 'Select dependency pools. Must come before --keep.'),
      flag('--keep', 'count', '0', 'Retain the N most recent unused pools. Pass a nonnegative integer as a separate argument.', [], false),
    ]),
  command('daemon start', 'daemon [start] [flags]', 'daemon-start', 'lifecycle',
    'Start or connect to the local daemon. Omitting the action selects start. The JSON schema describes background startup only.', 'daemon start --json', [
      flag('--foreground', '', 'false', 'Run in this process until shutdown. Logs go to stderr; no success JSON is emitted.'),
      flag('--proxy-port', 'port', 'machine setting or 1355', 'Request this proxy port when starting a daemon, not when reusing one.'),
      flag('--idle-timeout', 'duration', '10m', 'Foreground only. Set a Go duration for idle daemon shutdown, not preview sleep. Pass a separate argument; 0 disables the timer.', [], false),
    ], normal, ['daemon']),
  command('daemon status', 'daemon status', 'daemon-status', 'lifecycle',
    'Check daemon availability without starting it. Startup flags have no effect on this action.', 'daemon status --json', [], '0 even when running is false; 1 on a reported error.'),
  command('daemon stop', 'daemon stop', 'daemon-stop', 'lifecycle',
    'Shut down the shared daemon for this runtime home, affecting other previews. Use down to stop only one. Startup flags have no effect here.', 'daemon stop --json', [], '0 even when the daemon is unreachable; 1 if shutdown reports an error.'),
  command('integrate', 'integrate [--harnesses <list> | --startup <list> | --remove-startup <list>]', 'integrate', 'agents',
    'Install optional repository guidance or handlers in the main checkout. Startup is separate: review the current checkout’s commands and approve only a trusted project. Host trust is still required.', 'integrate --harnesses universal --json', [
      flag('--harnesses', 'list', 'universal', 'Repeat or use commas. universal (agents, infinitary, codex, gemini, gemini-cli, antigravity) writes shared guidance. claude-skill (claude-code) writes guidance only. claude, pi and git add executable integrations. all selects universal plus those three.'),
      flag('--startup', 'list', 'off', 'Use alone with comma-separated codex, gemini, antigravity or claude. Approve hydration per checkout; review again after changes. Codex reads the main checkout’s hook.'),
      flag('--remove-startup', 'list', 'none', 'Use alone with the same explicit host names to remove local approval and managed handlers. Other approved checkouts can keep the shared Codex hook.'),
      help,
    ], setup),
  command('skill help', 'skill help', null, 'agents',
    'Show skill operations without changing any files. Bare skill shows the same usage.', 'skill --help', [], normal, ['skill', 'skill -h', 'skill --help']),
  command('skill status', 'skill status --global [flags]', 'skill', 'agents',
    'Inspect user copies and whether Antigravity’s native copy shadows the shared one. File presence does not prove the agent loaded it.', 'skill status --global --json', skillFlags),
  command('skill install', 'skill install --global [flags]', 'skill', 'agents',
    'Install missing user copies. Use update for recognized older copies. Review conflicts rather than overwriting edits.', 'skill install --global --dry-run --json', skillFlags),
  command('skill update', 'skill update --global [flags]', 'skill', 'agents',
    'Replace recognized stale user copies with the bundled guide. Missing files need install; edited or foreign files are not replaced.', 'skill update --global --dry-run --json', skillFlags),
  command('skill uninstall', 'skill uninstall --global [flags]', 'skill', 'agents',
    'Remove recognized user copies, not project guidance or startup handlers. Edited or foreign files block removal.', 'skill uninstall --global --dry-run --json', skillFlags),
  command('bypass status', 'bypass status', 'bypass', 'agents',
    'Report environment disablement, both manual scopes and open hook breakers. A breaker can affect a hook without disabling direct commands. Scope and reason flags do not filter status.', 'bypass status --json', bypassFlags),
  command('bypass on', 'bypass on [--project | --global] [--reason <text>]', 'bypass', 'agents',
    'Skip init, integrate, hydrate and up. Block exec and wt new. Hooks can return fallback. This does not stop running services or make unisolated work safe.', 'bypass on --project --reason maintenance --json', bypassFlags),
  command('bypass off', 'bypass off [--project | --global]', 'bypass', 'agents',
    'Clear the selected record and reset project breakers, or all breakers with --global. Check status again for other scopes or ARBOVEIL_DISABLE. The reason option is ignored.', 'bypass off --project --json', bypassFlags),
  command('hook session-start', 'hook session-start [codex|gemini|antigravity|claude] [flags]', 'hook', 'agents',
    'The generic hook can hydrate a configured checkout. Native startup uses trusted, approved input once per fresh session and does not start a preview. Native hosts receive their own output or silence, not the generic JSON contract.', 'hook session-start --strict --json', hookFlags, hookExit),
  command('hook post-checkout', 'hook post-checkout [<old> <new> <flag>] [flags]', 'hook', 'agents',
    'Prepare the checkout after a branch change; Git flag 0 skips file checkouts. Setup may continue in the background after a timeout.', 'hook post-checkout HEAD HEAD 0 --json', hookFlags, hookExit),
  command('hook worktree-remove', 'hook worktree-remove [absolute-path] [flags]', 'hook', 'agents',
    'Clean runtime state only for an explicit registered linked checkout from host input or an absolute path. An ambiguous target is skipped. Never deletes the checkout. Use clean for manual cleanup.', 'hook worktree-remove --strict --json', hookFlags, hookExit),
];
