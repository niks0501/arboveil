import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, dirname, join, resolve } from 'node:path';
import test from 'node:test';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');
const hasGo = spawnSync('go', ['version'], { stdio: 'ignore' }).status === 0;

function checkout(t, files = {}) {
  const cwd = mkdtempSync(join(tmpdir(), 'arboveil-quick-hooks-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const path = name => join(cwd, name);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q', '--object-format=sha1');
  git('config', 'core.autocrlf', 'false');
  const copy = (name, dest = name) => {
    mkdirSync(dirname(path(dest)), { recursive: true });
    copyFileSync(join(root, name), path(dest));
  };
  for (const name of [
    '.gitignore', '.oxlintrc.json', 'package.json', 'go.mod',
    'internal/db/db.go', 'internal/deps/deps.go', 'site/src/home.css', 'site/src/style.css',
  ]) copy(name);
  for (const file of readdirSync(join(root, 'scripts'))) {
    if (file.endsWith('.mjs') && !file.endsWith('.test.mjs')) copy(`scripts/${file}`);
  }
  copy('static_guards_test.go');
  for (const [name, content] of Object.entries(files)) {
    mkdirSync(dirname(path(name)), { recursive: true });
    writeFileSync(path(name), content);
  }
  symlinkSync(join(root, 'node_modules'), path('node_modules'), 'junction');
  git('add', '.');
  const base = git('write-tree');
  const env = { ...process.env, ARBOVEIL_CHECK_BASE: base, ALLOW_TEST_EDITS: '' };
  delete env.NODE_TEST_CONTEXT;
  delete env.GOFLAGS;
  delete env.GOMAXPROCS;
  const runCheck = (args, { input = '', extraEnv = {} } = {}) => spawnSync(process.execPath, [args[0] === '--hook' ? script : path('scripts/check.mjs'), ...args], {
    cwd, encoding: 'utf8', input, env: { ...env, ...extraEnv },
  });
  const hook = (host, payload = { tool_name: 'apply_patch' }, extraEnv = {}) =>
    runCheck(['--hook', host], { input: JSON.stringify({ cwd, ...payload }), extraEnv });
  const plan = (args = [], extraEnv = {}) => {
    const result = spawnSync(process.execPath, [path('scripts/check.mjs'), ...args, '--plan=json'], {
      cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], env: { ...env, ...extraEnv },
    });
    assert.equal(result.status, 0, result.stderr);
    return JSON.parse(result.stdout);
  };
  return { cwd, path, git, base, env, runCheck, hook, plan };
}

test('hook mode skips unrelated broken scripts and widens on root and nested config changes', t => {
  const { path, hook, plan } = checkout(t, {
    'unchanged-bad.js': 'missingUnchangedSymbol();\n',
    'site/src/ok.js': 'export const ok = 1;\n',
    'notes.md': 'hello\n',
  });
  appendFileSync(path('notes.md'), 'world\n');
  const narrow = plan(['--hook', 'codex']);
  assert.equal(narrow.mode, 'hook');
  assert.equal(narrow.widened, false);
  assert.equal(narrow.fallback, false);
  assert.equal(narrow.go.vet, false);
  assert.equal(narrow.go.compile, false);
  assert.equal(narrow.go.staticGuards, false);
  assert.equal(narrow.targets.some(item => item.path === 'unchanged-bad.js'), false);
  assert.equal(hook('codex').status, 0);

  appendFileSync(path('.oxlintrc.json'), '\n');
  const wideRoot = plan(['--hook', 'codex']);
  assert.equal(wideRoot.widened, true);
  assert.equal(wideRoot.targets.some(item => item.path === 'unchanged-bad.js'), true);
  const failedRoot = hook('codex');
  assert.equal(failedRoot.status, 2);
  assert.match(failedRoot.stderr, /missingUnchangedSymbol/);
  assert.match(failedRoot.stderr, /no-undef/);

  writeFileSync(path('.oxlintrc.json'), readFileSync(join(root, '.oxlintrc.json')));
  writeFileSync(path('site/package.json'), '{"type":"commonjs"}\n');
  const wideNested = plan(['--hook', 'codex']);
  assert.equal(wideNested.widened, true);
  assert.equal(wideNested.targets.some(item => item.path === 'site/src/ok.js'), true);
});

test('hook mode checks untracked and staged scripts without polluting Antigravity stdout', t => {
  const { path, git, hook } = checkout(t);
  writeFileSync(path('new-untracked.mjs'), 'export const bad = (\n');
  const agBad = hook('antigravity', { hookEventName: 'PostToolUse', toolCall: { name: 'write_file' } });
  assert.equal(agBad.status, 0, agBad.stderr);
  assert.match(JSON.parse(agBad.stdout).overwriteResult, /new-untracked\.mjs/);

  writeFileSync(path('new-untracked.mjs'), 'export const ok = 1;\n');
  const agGood = hook('antigravity', { hookEventName: 'PostToolUse', toolCall: { name: 'write_file' } });
  assert.equal(agGood.status, 0, agGood.stderr);
  assert.deepEqual(JSON.parse(agGood.stdout), {});

  // Keep the bad file only in the index so the working copy cannot mask it.
  writeFileSync(path('staged-bad.js'), '// @ts-ignore\nexport const x = 1;\n');
  git('add', 'staged-bad.js');
  writeFileSync(path('staged-bad.js'), 'export const x = 1;\n');
  const staged = hook('codex');
  assert.equal(staged.status, 2);
  assert.match(staged.stderr, /staged-bad\.js:1: forbidden @ts-ignore/);
});

test('standalone plan=json handles clean hooks, deleted files, site testdata and broad finish/full', t => {
  const { path, plan } = checkout(t, {
    'zeta.js': 'export const z = 1;\n',
    'alpha.js': 'export const a = 1;\n',
  });
  const clean = plan(['--hook', 'codex']);
  assert.deepEqual(clean.targets, []);
  assert.deepEqual(clean.reasons, ['clean tree']);

  appendFileSync(path('zeta.js'), '\n');
  rmSync(path('alpha.js'));
  const first = plan(['--hook', 'codex']);
  const second = plan(['--hook', 'codex']);
  assert.deepEqual(first, second);
  const paths = first.targets.map(item => item.path);
  assert.deepEqual(paths, [...paths].sort());
  assert.equal(first.targets.some(item => item.path === 'alpha.js'), false);

  mkdirSync(path('site/node_modules'), { recursive: true });
  mkdirSync(path('site/testdata'), { recursive: true });
  writeFileSync(path('site/testdata/fixture.txt'), 'data\n');
  const finish = plan([]);
  assert.equal(finish.mode, 'finish');
  assert.equal(finish.fallback, true);
  assert.equal(finish.go.vet, true);
  assert.equal(finish.go.compile, true);
  assert.deepEqual(finish.go.packages, ['./...']);
  assert.equal(finish.suites.siteTests, true);

  const full = plan(['--full']);
  assert.equal(full.mode, 'full');
  assert.equal(full.fallback, true);
  assert.equal(full.suites.siteTests, true);
});

test('long failures are bounded while preserving the failing test diagnostic', t => {
  const { path, runCheck } = checkout(t);
  const shimDir = mkdtempSync(join(tmpdir(), 'arboveil-verbose-shim-'));
  t.after(() => rmSync(shimDir, { recursive: true, force: true }));
  const passLines = Array.from({ length: 120 }, (_, i) => `echo "--- PASS: TestOk${i} (0.01s)"`).join('\n');
  writeFileSync(join(shimDir, 'go'), `#!/bin/sh\n${passLines}\necho "--- FAIL: TestNeedleFailure (0.02s)"\necho "    needle_test.go:42: expected ok, got boom"\n${passLines}\nexit 1\n`);
  chmodSync(join(shimDir, 'go'), 0o755);
  writeFileSync(path('notes.md'), 'changed\n');
  const result = runCheck([], { extraEnv: { GITHUB_ACTIONS: 'true', PATH: `${shimDir}${delimiter}${process.env.PATH}` } });
  assert.equal(result.status, 2);
  assert.match(result.stderr, /--- FAIL: TestNeedleFailure/);
  assert.match(result.stderr, /needle_test\.go:42: expected ok, got boom/);
  assert.ok(result.stderr.length <= 4100, `expected bounded stderr, got ${result.stderr.length} chars`);
  assert.match(result.stderr, /chars truncated/);
});

test('Go hook checks both snapshots with selected gofmt, effective worker cap and required guard pass', { skip: !hasGo }, t => {
  const supervisorFiles = Object.fromEntries([
    'internal/supervisor/job_windows.go',
    'internal/supervisor/memory_windows.go',
    'internal/supervisor/tree_windows.go',
  ].map(name => [name, readFileSync(join(root, name), 'utf8')]));
  const { path, git, hook } = checkout(t, supervisorFiles);

  const shimDir = mkdtempSync(join(tmpdir(), 'arboveil-go-shim-'));
  t.after(() => rmSync(shimDir, { recursive: true, force: true }));
  const logFile = join(shimDir, 'calls.log');
  const realGo = execFileSync('which', ['go'], { encoding: 'utf8' }).trim();
  writeFileSync(join(shimDir, 'go'), `#!/bin/sh\nprintf 'go GOMAXPROCS=%s GOFLAGS=%s args=%s\\n' "$GOMAXPROCS" "$GOFLAGS" "$*" >> ${JSON.stringify(logFile)}\nexec ${JSON.stringify(realGo)} "$@"\n`);
  writeFileSync(join(shimDir, 'gofmt'), '#!/bin/sh\necho "wrong path gofmt used" >&2\nexit 99\n');
  chmodSync(join(shimDir, 'go'), 0o755);
  chmodSync(join(shimDir, 'gofmt'), 0o755);
  const shimmedEnv = { PATH: `${shimDir}${delimiter}${process.env.PATH}` };

  const sampleFile = 'internal/sample/sample.go';
  mkdirSync(dirname(path(sampleFile)), { recursive: true });
  const unformatted = 'package sample\nfunc   add(a,b int)int{return a+b}\n';
  writeFileSync(path(sampleFile), unformatted);

  const workFail = hook('codex', undefined, shimmedEnv);
  assert.equal(workFail.status, 2);
  assert.match(workFail.stderr, /internal\/sample\/sample\.go: gofmt formatting mismatch/);
  assert.match(workFail.stderr, /gofmt.*-w -- 'internal\/sample\/sample\.go'/);
  assert.equal(readFileSync(path(sampleFile), 'utf8'), unformatted);

  // Stage an unformatted version while leaving the working copy formatted.
  git('add', sampleFile);
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  const stagedFmtFail = hook('codex', undefined, shimmedEnv);
  assert.equal(stagedFmtFail.status, 2);
  assert.match(stagedFmtFail.stderr, /Staged internal\/sample\/sample\.go: gofmt formatting mismatch/);

  // Stage a formatted panic while leaving the working copy safe.
  writeFileSync(path(sampleFile), 'package sample\n\nfunc fail() { panic("boom") }\n');
  git('add', sampleFile);
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  const stagedGuardFail = hook('codex', undefined, shimmedEnv);
  assert.equal(stagedGuardFail.status, 2);
  assert.match(stagedGuardFail.stderr, /Staged snapshot: TestStaticGuards failed/);
  assert.match(stagedGuardFail.stderr, /production panic/);

  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  git('add', sampleFile);
  const skippedGuard = hook('codex', undefined, { ...shimmedEnv, GOFLAGS: '-skip=TestStaticGuards' });
  assert.equal(skippedGuard.status, 2);
  assert.match(skippedGuard.stderr, /TestStaticGuards (?:was skipped|did not report a pass)/);

  writeFileSync(logFile, '');
  const ok = hook('codex', undefined, { ...shimmedEnv, GOMAXPROCS: '1', GOFLAGS: '-p=8' });
  assert.equal(ok.status, 0, ok.stderr);
  const calls = readFileSync(logFile, 'utf8');
  assert.match(calls, /GOMAXPROCS=1 GOFLAGS= args=test -json -p=1 -count=1 -run \^TestStaticGuards\$ \./);
  assert.doesNotMatch(calls, /args=vet\b/);
  assert.doesNotMatch(calls, /-run=\^\$/);
});
