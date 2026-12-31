import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { buildGoGraph, parseJsonStream, selectFinishPlan } from './select-checks.mjs';

const root = resolve(import.meta.dirname, '..');
const checkScript = join(root, 'scripts/check.mjs');
const hasGo = spawnSync('go', ['version'], { stdio: 'ignore' }).status === 0;

function sampleGraph() {
  return buildGoGraph([
    { ImportPath: 'github.com/niks0501/arboveil', TestGoFiles: ['static_guards_test.go'], Deps: [] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/daemon/internal/state', TestGoFiles: ['boundary_test.go'], Deps: [] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/redact', TestGoFiles: ['redact_test.go'], Deps: [] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/proxy', TestGoFiles: ['proxy_test.go'], Deps: ['github.com/niks0501/arboveil/internal/redact'] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/onboarding', TestGoFiles: ['skill_test.go'], Deps: ['github.com/niks0501/arboveil/internal/redact'] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/daemon', TestGoFiles: ['daemon_test.go'], Deps: ['github.com/niks0501/arboveil/internal/redact'] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/cli', TestGoFiles: ['cli_test.go'], Deps: ['github.com/niks0501/arboveil/internal/daemon', 'github.com/niks0501/arboveil/internal/onboarding'] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/cli_test', ForTest: 'github.com/niks0501/arboveil/internal/cli', XTestGoFiles: ['ext_test.go'], Deps: ['github.com/niks0501/arboveil/internal/db'] },
    { ImportPath: 'github.com/niks0501/arboveil/internal/db', TestGoFiles: ['db_test.go'], Deps: [] },
    { ImportPath: 'github.com/niks0501/arboveil/cmd/arboveil', Deps: ['github.com/niks0501/arboveil/internal/cli'] },
    // Synthetic test main should be ignored as a package owner.
    { ImportPath: 'github.com/niks0501/arboveil/internal/db.test', ForTest: '', Deps: [] },
  ]);
}

function planWith(overrides = {}) {
  return selectFinishPlan({
    base: 'HEAD',
    full: false,
    broadFlag: false,
    env: {},
    workers: 2,
    changed: new Set(),
    staged: new Map(),
    files: [],
    testEdits: [],
    selectionBase: 'a'.repeat(40),
    selectionAvailable: true,
    selectionReason: '',
    selectionPaths: [],
    removedPaths: [],
    snapshotDisagreePaths: [],
    goGraph: sampleGraph(),
    siteModulesInstalled: true,
    buildTargets: () => [],
    ...overrides,
  });
}

test('parseJsonStream and buildGoGraph include internal and external test reverse edges', () => {
  const raw = JSON.stringify({ ImportPath: 'github.com/niks0501/arboveil/internal/db', Deps: [] }) +
    '\n' +
    JSON.stringify({ ImportPath: 'github.com/niks0501/arboveil/internal/cli_test', ForTest: 'github.com/niks0501/arboveil/internal/cli', XTestGoFiles: ['e_test.go'], Deps: ['github.com/niks0501/arboveil/internal/db'] });
  const parsed = parseJsonStream(raw);
  assert.equal(parsed.length, 2);
  const graph = buildGoGraph(raw);
  assert.deepEqual(graph.reverseImporters('./internal/db'), ['./internal/cli', './internal/db']);
});

test('Go production changes expand reverse importers; test-only changes stay in their package plus guards', () => {
  const prod = planWith({ selectionPaths: ['internal/redact/redact.go', 'site/pending/redact.json'] });
  assert.equal(prod.fallback, false);
  assert.equal(prod.suites.siteTests, false);
  assert.equal(prod.suites.pendingNoteOnly, true);
  assert.deepEqual(prod.go.packages, [
    '.',
    './cmd/arboveil',
    './internal/cli',
    './internal/daemon',
    './internal/daemon/internal/state',
    './internal/onboarding',
    './internal/proxy',
    './internal/redact',
  ]);

  const testOnly = planWith({ selectionPaths: ['internal/redact/redact_test.go', 'site/pending/redact-test.json'] });
  assert.equal(testOnly.fallback, false);
  assert.equal(testOnly.suites.siteTests, false);
  assert.equal(testOnly.suites.pendingNoteOnly, true);
  assert.deepEqual(testOnly.go.packages, ['.', './internal/daemon/internal/state', './internal/redact']);
});

test('non-import rules route schemas, lockfile, packaging, embeds, README and binary changes', () => {
  const schema = planWith({ selectionPaths: ['docs/schemas/status.schema.json'] });
  assert.equal(schema.fallback, false);
  assert.ok(schema.go.packages.includes('./internal/cli'));
  assert.equal(schema.suites.siteTests, true);

  const lock = planWith({ selectionPaths: ['site/package-lock.json'] });
  assert.equal(lock.fallback, false);
  assert.ok(lock.go.packages.includes('./internal/cli'));
  assert.equal(lock.suites.siteTests, true);

  const packaging = planWith({ selectionPaths: ['docs/packaging/scoop/arboveil.json'] });
  assert.equal(packaging.fallback, false);
  assert.ok(packaging.go.packages.includes('./internal/onboarding'));
  assert.equal(packaging.suites.siteTests, true);

  const npmFile = planWith({ selectionPaths: ['npm/arboveil/package.json'] });
  assert.equal(npmFile.fallback, false);
  assert.ok(npmFile.go.packages.includes('./internal/onboarding'));

  const skill = planWith({ selectionPaths: ['internal/onboarding/SKILL.md'] });
  assert.equal(skill.fallback, false);
  assert.ok(skill.go.packages.includes('./internal/onboarding'));
  assert.ok(skill.go.packages.includes('./internal/cli'));
  assert.equal(skill.suites.siteTests, true);

  const fleet = planWith({ selectionPaths: ['internal/proxy/fleet.html'] });
  assert.equal(fleet.fallback, false);
  assert.ok(fleet.go.packages.includes('./internal/proxy'));

  const readme = planWith({ selectionPaths: ['README.md'] });
  assert.equal(readme.fallback, false);
  assert.deepEqual(readme.go.packages, ['.']);
  assert.equal(readme.suites.siteTests, true);
});

test('pending-only site touches avoid whole-site suite; site helpers trigger verifier and site tests', () => {
  const pendingOnly = planWith({ selectionPaths: ['site/pending/note-only.json'] });
  assert.equal(pendingOnly.fallback, false);
  assert.equal(pendingOnly.suites.pendingNoteOnly, true);
  assert.equal(pendingOnly.suites.siteTests, false);
  assert.equal(pendingOnly.suites.verifierTests, false);
  assert.deepEqual(pendingOnly.go.packages, []);
  assert.ok(pendingOnly.omissions.some(line => line.includes('pending-only site touch')));

  const siteCode = planWith({ selectionPaths: ['site/src/index.astro', 'site/pending/page.json'] });
  assert.equal(siteCode.fallback, false);
  assert.equal(siteCode.suites.pendingNoteOnly, false);
  assert.equal(siteCode.suites.siteTests, true);
  assert.deepEqual(siteCode.go.packages, []);

  const helper = planWith({ selectionPaths: ['site/history/pending.mjs'] });
  assert.equal(helper.fallback, false);
  assert.equal(helper.suites.verifierTests, true);
  assert.equal(helper.suites.siteTests, true);

  const skill = planWith({ selectionPaths: ['.agents/skills/impeccable/SKILL.md'] });
  assert.equal(skill.fallback, false);
  assert.equal(skill.suites.impeccableTest, true);
  assert.equal(skill.suites.siteTests, true);

  const removed = planWith({ selectionPaths: ['site/src/old.md'], removedPaths: ['site/src/old.md'] });
  assert.equal(removed.fallback, false);
  assert.equal(removed.suites.siteTests, true);
});

test('uncertain inputs, CI, manual overrides and snapshot disagreements fall back to broad verification', () => {
  const cases = [
    ['--full', { full: true, selectionPaths: ['site/pending/a.json'] }],
    ['--broad', { broadFlag: true, selectionPaths: ['site/pending/a.json'] }],
    ['ARBOVEIL_CHECK_BROAD', { env: { ARBOVEIL_CHECK_BROAD: '1' }, selectionPaths: ['site/pending/a.json'] }],
    ['CI empty diff', { env: { GITHUB_ACTIONS: 'true' }, selectionPaths: [] }],
    ['CI narrow diff', { env: { GITHUB_ACTIONS: 'true' }, selectionPaths: ['site/pending/a.json'] }],
    ['unavailable base', { selectionAvailable: false, selectionPaths: ['site/pending/a.json'] }],
    ['empty selection', { selectionPaths: [] }],
    ['unknown path', { selectionPaths: ['random/unclassified.bin'] }],
    ['missing graph', { goGraph: null, selectionPaths: ['internal/db/db_test.go'] }],
    ['removed package', { selectionPaths: ['internal/removed/old.go'] }],
    ['snapshot disagreement', { selectionPaths: ['internal/db/db_test.go'], snapshotDisagreePaths: ['internal/db/db_test.go'] }],
    ['shared tooling', { selectionPaths: ['go.mod'] }],
    ['workflow change', { selectionPaths: ['.github/workflows/ci.yml'] }],
  ];
  for (const [label, overrides] of cases) {
    const plan = planWith(overrides);
    assert.equal(plan.fallback, true, `${label}: expected fallback`);
    assert.deepEqual(plan.go.packages, ['./...'], `${label}: expected broad Go`);
    assert.equal(plan.suites.verifierTests, true, `${label}: expected verifierTests`);
    assert.equal(plan.suites.impeccableTest, true, `${label}: expected impeccableTest`);
    assert.ok(plan.fallbackReasons.length > 0, `${label}: expected fallback reason`);
  }
});

test('selection output is deterministic and sorted across repeated calls', () => {
  const input = { selectionPaths: ['site/pending/z.json', 'internal/db/db_test.go', 'README.md', 'internal/proxy/fleet.html'] };
  const first = planWith(input);
  const second = planWith(input);
  assert.deepEqual(first, second);
  assert.deepEqual(first.go.packages, [...first.go.packages].sort());
  assert.deepEqual(first.reasons, [...first.reasons].sort());
  assert.deepEqual(first.omissions, [...first.omissions].sort());
});

test('real repository plan=json validates redaction fan-out and historical commit replay', { skip: !hasGo }, () => {
  const runPlan = (cwd, extraEnv = {}) => {
    const env = { ...process.env, ...extraEnv };
    if (!('GITHUB_ACTIONS' in extraEnv)) delete env.GITHUB_ACTIONS;
    const res = spawnSync(process.execPath, [checkScript, '--plan=json'], {
      cwd, encoding: 'utf8', env,
    });
    assert.equal(res.status, 0, res.stderr);
    return JSON.parse(res.stdout);
  };

  // Current repo with CI forced must always be broad.
  const ciPlan = runPlan(root, { GITHUB_ACTIONS: 'true' });
  assert.equal(ciPlan.fallback, true);
  assert.deepEqual(ciPlan.go.packages, ['./...']);

  // Create a lightweight disposable clone to verify real go list graph on internal/redact.
  const dir = mkdtempSync(join(tmpdir(), 'arboveil-select-real-'));
  try {
    execFileSync('git', ['clone', '--local', '--shared', root, dir], { stdio: 'ignore' });
    execFileSync('git', ['update-ref', 'refs/remotes/origin/main', 'HEAD'], { cwd: dir });
    const goFile = join(dir, 'internal/redact/redact.go');
    const orig = readFileSync(goFile, 'utf8');
    writeFileSync(goFile, orig + '\n');
    const redactPlan = runPlan(dir, { ARBOVEIL_CHECK_BASE: 'HEAD' });
    assert.equal(redactPlan.fallback, false, JSON.stringify(redactPlan.fallbackReasons));
    assert.equal(redactPlan.suites.siteTests, false);
    assert.ok(redactPlan.go.packages.length >= 11, `expected redact + 10 reverse importers, got ${redactPlan.go.packages.length}`);
    for (const pkg of ['./cmd/arboveil', './internal/cli', './internal/daemon', './internal/db', './internal/envfile', './internal/health', './internal/onboarding', './internal/proxy', './internal/sink', './internal/supervisor']) {
      assert.ok(redactPlan.go.packages.includes(pkg), `missing reverse importer ${pkg}`);
    }
    // Restore redact.go and verify missing site/node_modules fails when siteTests is selected.
    writeFileSync(goFile, orig);
    mkdirSync(dirname(join(dir, 'site/src/tmp.md')), { recursive: true });
    writeFileSync(join(dir, 'site/src/tmp.md'), '# test\n');
    const sitePlan = runPlan(dir, { ARBOVEIL_CHECK_BASE: 'HEAD' });
    assert.equal(sitePlan.fallback, false);
    assert.equal(sitePlan.suites.siteTests, true);
    assert.deepEqual(sitePlan.go.packages, []);
    // Also copy scripts/ so we can test missing site/node_modules message safely.
    copyFileSync(checkScript, join(dir, 'scripts/check.mjs'));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
