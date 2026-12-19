import { shared, historical, baseline } from './register.mjs'

export const pins = {
  'v0.1.0': 'fe7139c09b4cc934e2a5a60075cc4461fa700662',
  'v0.2.0': '9c894b46eb8d187d9d26d568944e844ed80d5bf1',
}

export const commitment = 'We’ll revisit open problems in future releases and list each fix here when it ships. Until then, use the workaround shown.'

// Codex startup was introduced and corrected between releases. No v0.1.0 user had this adapter.
export const fixes = [
  ['publish-context', '1307e67f72f79096f30cdb5471dc877bd3e4f8fc', '.github/workflows/release.yml'],
  ['trace-privacy', 'bd2e95a1ed23c2d8ebdef7e78ae30361f0b567d1', 'internal/proxy/proxy.go', 'internal/cli/trace_privacy_test.go'],
  ['git-refusal', '9b9568686f592a1ff79168ec99811194065c0b6a', 'internal/cli/wt.go', 'internal/cli/part3_e2e_test.go'],
  ['codex-scope', '4c83d55e69ba35cda55c6f5fbc0cbf547430495f', 'internal/onboarding/startup.go', 'internal/onboarding/startup_test.go'],
  ['hmr-order', 'd1f2c1a7a3061b86350c426ee1c6ab4b9574d220', 'internal/proxy/proxy.go', 'internal/proxy/select_test.go'],
  ['webhook-privacy', 'ccd9fcd40b779cfe5009844c5bd9d1baf13a03af', 'internal/sink/sink.go', 'internal/sink/sink_test.go'],
  ['sleep-state', '8cd9040c6e2227f507cc753b60f84ce086b56bf7', 'internal/daemon/preview.go', 'internal/daemon/preview_sleep_test.go'],
  ['slug-lease', '1aa6a62e085fd004293802e9d656177fb72c2423', 'internal/daemon/hydrate.go', 'internal/daemon/fleet_stale_cleanup_test.go'],
].map(([key, commit, ...evidence]) => ({
  key, commit, evidence, version: 'v0.2.0', developmentOnly: key === 'codex-scope',
}))

// These observations describe client behavior on a development build, not tag certification.
export const hostChecks = [
  ['Windows 11', 'Claude Code', '2.1.346', 'User and project skill discovery, linked startup, preview and 500 diagnosis.'],
  ['Windows 11', 'Codex', '0.177.3', 'Project skill discovery, preview and 500 diagnosis. User location checked only. Linked hook file ignored.'],
  ['Windows 11', 'Gemini CLI', '0.74.1', 'User and project skill discovery and trusted startup, not model fallback.'],
  ['Windows 11', 'Antigravity CLI', '1.5.31', 'Project skill, linked startup, preview and 500 diagnosis. User configuration checked only.'],
  ['Ubuntu', 'Claude Code', '2.1.346', 'User and project skill discovery and linked startup.'],
  ['Ubuntu', 'Codex', '0.177.3', 'User and project skill discovery. Linked hook file ignored; main hook ran with the linked working directory.'],
  ['Ubuntu', 'Gemini CLI', '0.74.1', 'User and project skill discovery and trusted startup.'],
  ['Ubuntu', 'Antigravity CLI', '1.5.29', 'User and project skill discovery and single-workspace startup.'],
].map(([os, host, version, scenario]) => ({
  os, arch: 'amd64', host, version, scenario, developmentOnly: true,
  build: '3ad9fdc30b5ab14e3e417f61b287559887b19bde',
}))

function snapshot(version, checked, entries) {
  return entries.map(row => {
    const fix = fixes.find(f => f.key === row.key && !f.developmentOnly)
    return {
      ...row, id: `${row.key}-${version.replaceAll('.', '-')}`, version, checked,
      reviewed: pins[version], fixed: fix?.version ?? null, fixEvidence: fix?.evidence ?? [],
    }
  })
}

export const limits = [
  ...snapshot('v0.2.0', '2026-12-19', [...shared, ...baseline]),
  ...snapshot('v0.1.0', '2026-12-19', [...shared, ...historical]),
]

const commonFeatures = {
  'archive selection': 'archives build-coverage',
  'global flags and JSON': 'usage config-source child-command',
  'project setup': 'setup-writes creation config-source',
  'routing and DNS': 'local-http proxy-port wildcard-dns browser-state',
  'environment and side effects': 'trusted-code env-policy external-traffic storage',
  'database provisioning': 'database-mode database-engines sqlite-locks postgres-template mysql-objects warm-spare replace-data',
  'capacity and retention': 'redis-slots trace-window inbox-window log-window',
  'dependency reuse': 'native-clone pooled-links warm-stamps pool-eviction',
  'service lifecycle': 'readiness idle-sleep wake daemon-scope',
  'worktree safety': 'git-snapshot cleanup',
  'project integrations': 'legacy-hooks',
}

const releaseFeatures = {
  'v0.1.0': {
    'distribution history': 'old-feeds publish-context',
    'legacy automation': 'old-agents git-refusal',
    'diagnostic privacy': 'trace-privacy webhook-privacy',
    'routing and lease history': 'hmr-order sleep-state slug-lease',
  },
  'v0.2.0': {
    'public channels': 'older-feeds npm',
    'routing and diagnostics': 'hmr-choice host-collision redaction',
    'skill and host coverage': 'skill-ownership host-evidence',
    'tool compatibility': 'tool-drift',
    'trusted startup': 'startup codex-scope antigravity-workspace removal-event',
    'bypass and fallback': 'bypass-result bypass-scope hook-fallback safety-stops',
  },
}

// A group is a review of every listed TOML key, not just the containing table.
const settings = {
  'config-source': 'version project',
  'idle-sleep': 'idle_sleep',
  'proxy-port': 'proxy proxy.port env.ports',
  'env-policy': 'env env.files env.default_policy env.share env.rewrite env.suffix guard guard.block_live_keys',
  'trusted-code': 'services.<name>.cmd services.<name>.cwd services.<name>.env hooks hooks.post_hydrate hooks.pre_clean',
  'readiness': 'services.<name>.ready services.<name>.depends_on',
  'local-http': 'services services.<name>.route services.<name>.hmr',
  'native-clone': 'deps deps.strategy',
  'pooled-links': 'deps.paths deps.mutable_caches',
  'warm-stamps': 'deps.lockfiles deps.install_cmd',
  'database-mode': 'database database.mode database.env_key database.dsn',
  'sqlite-locks': 'database.golden_path',
  'warm-spare': 'database.migrate_cmd',
  'external-traffic': 'guard.mail_sink guard.webhook_sink',
  'redis-slots': 'guard.redis_isolate',
  storage: 'guard.storage_isolate',
}

const commands = [
  'help', 'version', 'inspect', 'init', 'integrate', 'doctor', 'wt new', 'wt rm', 'hydrate', 'up',
  'down', 'exec', 'status', 'ls', 'logs', 'trace', 'inbox', 'db reset', 'clean', 'gc',
  'daemon start', 'daemon status', 'daemon stop', 'hook session-start', 'hook post-checkout', 'hook worktree-remove',
]

const added = ['skill help', 'skill install', 'skill status', 'skill update', 'skill uninstall', 'bypass on', 'bypass off', 'bypass status']

const commonFlags = [
  ['global', '--help --version --json', 'usage'],
  ['global', '--cwd --config --home', 'config-source'],
  ['init', '--from-json --defaults', 'setup-writes'],
  ['integrate', '--harnesses', 'legacy-hooks'],
  ['wt new', '--base --path --up --no-hydrate', 'creation'],
  ['wt rm', '--force', 'cleanup'],
  ['hydrate', '--fresh-deps', 'warm-stamps'],
  ['up', '--fresh-deps', 'warm-stamps'],
  ['up', '--restart', 'wake'],
  ['up', '--timeout', 'readiness'],
  ['exec', '--', 'child-command'],
  ['logs', '--tail --stderr', 'log-window'],
  ['trace', '--errors --limit', 'trace-window'],
  ['inbox', '--clear', 'inbox-window'],
  ['ls', '--all --refresh', 'git-snapshot'],
  ['gc', '--deps --keep', 'pool-eviction'],
  ['daemon', '--foreground --idle-timeout', 'daemon-scope'],
  ['daemon', '--proxy-port', 'proxy-port'],
]
const addedFlags = [
  ['integrate', '--startup --remove-startup --help', 'startup'],
  ['skill', '--global --user-home --dry-run --targets --help', 'skill-ownership'],
  ['bypass', '--project --global --reason', 'bypass-scope'],
  ['hook', '--fail-open --strict', 'hook-fallback'],
]

export const reviews = Object.entries(pins).flatMap(([version, reviewed]) => {
  const rows = limits.filter(row => row.version === version)
  const review = (kind, name, keys) => ({ version, reviewed, kind, name, keys })
  const names = version === 'v0.1.0' ? commands : [...commands, ...added]
  const flags = version === 'v0.1.0' ? commonFlags : [...commonFlags, ...addedFlags]
  return [
    ...flags.flatMap(([scope, options, key]) => options.split(' ').map(flag => review('flag', `${scope} ${flag}`, [key]))),
    ...names.map(name => review('command', name, rows.filter(row => row.commands.includes(name)).map(row => row.key))),
    ...Object.entries({ ...commonFeatures, ...releaseFeatures[version] }).map(([name, keys]) => review('feature', name, keys.split(' '))),
    ...Object.entries(settings).flatMap(([key, names]) => names.split(' ').map(name => review('setting', name, [key]))),
  ]
})
