export { commands, globalFlags } from './commands.mjs';
export { settings } from './settings.mjs';

export const pins = {
  'v0.1.0': 'fe7139c09b4cc934e2a5a60075cc4461fa700662',
  'v0.2.0': '9c894b46eb8d187d9d26d568944e844ed80d5bf1',
};
export const errorSchema = 'error';

// The earlier release is a comparison baseline, not a backfilled guide.
export const delta = {
  from: 'v0.1.0', to: 'v0.2.0',
  addedCommands: [
    'skill help', 'skill install', 'skill status', 'skill update', 'skill uninstall',
    'bypass on', 'bypass off', 'bypass status',
  ],
  removedCommands: [],
  addedFlags: {
    integrate: ['--startup', '--remove-startup', '--help', '-h'],
    hook: ['--fail-open', '--fail-open=true', '--fail-open=false', '--strict'],
  },
  removedFlags: {},
  addedSettings: [], removedSettings: [],
  behavior: {
    global: 'Empty --home values now fail. For skill operations, --home selects a user directory instead of the runtime state directory.',
    error: 'JSON errors now include fallback guidance. Stop when details.fallback_safe is false; do not infer safety from a suggested command.',
    inspect: 'Inspect now distinguishes main checkout skills from startup approval in the selected worktree.',
    doctor: 'Doctor now checks agent setup and drift. A passing check can reset open project breakers.',
    init: 'Bypass can skip writing configuration and still exit 0. Check bypassed before reading config_path.',
    integrate: 'Repository integrations now recognize more skill targets and repeated lists. Separate startup options manage per-checkout approval. A bypass can skip edits.',
    hydrate: 'Check bypassed before using the result. Branch changes can replace an old database lease even when names normalize alike; a duplicate host can block setup.',
    up: 'A successful result used to include origin. Check bypassed first: success may now mean no preview started.',
    exec: 'Bypass refuses execution instead of running a child without isolation.',
    'wt new': 'Bypass refuses creation, including the wt add alias.',
    'wt rm': 'Normal removal now stops when Git cannot verify status or unpushed commits. Resolve the check rather than forcing removal.',
    ls: 'A failed Git status check no longer produces a fresh clean snapshot.',
    trace: 'The proxy now scrubs sensitive request URLs before storage. Treat captured content as private.',
    inbox: 'The inbox now scrubs webhook URLs before storage. Do not send real secrets to the sink.',
    'hook session-start': 'Native hosts now support approved startup hydration. Eligible failures can fall back and setup may continue after timeout.',
    'hook post-checkout': 'Setup can continue after timeout. Bypass, open breakers and eligible errors can return without completing hydration.',
    'hook worktree-remove': 'Cleanup now requires a verified linked checkout. Ambiguous targets are skipped. Manual bypass can skip cleanup; an open breaker alone cannot.',
    'services.<name>.hmr': 'Unqualified hot reload requests and public/hot now use the alphabetically first enabled service.',
    idle_sleep: 'A failed idle shutdown now leaves the preview running rather than reporting it asleep.',
    'deps.strategy': 'Dependency results can now report failed store probes and tool flag drift even when another tier succeeds.',
  },
};
