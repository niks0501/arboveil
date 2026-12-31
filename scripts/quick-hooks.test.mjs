import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { availableParallelism, tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');
const hasGo = spawnSync('go', ['version'], { stdio: 'ignore' }).status === 0;
const expectedWorkers = Math.max(1, Math.min(2, availableParallelism()));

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
  const runCheck = (args, input = '') => spawnSync(process.execPath, [args[0] === '--hook' ? script : path('scripts/check.mjs'), ...args], {
    cwd, encoding: 'utf8', input, env,
  });
  const hook = (host, payload = { tool_name: 'apply_patch' }) =>
    runCheck(['--hook', host], JSON.stringify({ cwd, ...payload }));
  const plan = (args = []) => {
    const result = runCheck([...args, '--plan=json'], JSON.stringify({ cwd, tool_name: 'apply_patch' }));
    assert.equal(result.status, 0, result.stderr);
    return JSON.parse(result.stdout);
  };
  return { cwd, path, git, base, env, runCheck, hook, plan };
}

test('hook mode skips unrelated broken scripts and widens on policy/config changes', t => {
  const { path, hook, plan } = checkout(t, {
    'unchanged-bad.js': 'missingUnchangedSymbol();\n',
    'notes.md': 'hello\n',
  });
  appendFileSync(path('notes.md'), 'world\n');
  const narrow = plan(['--hook', 'codex']);
  assert.equal(narrow.mode, 'hook');
  assert.equal(narrow.widened, false);
  assert.equal(narrow.fallback, false);
  assert.equal(narrow.workers, expectedWorkers);
  assert.equal(narrow.go.vet, false);
  assert.equal(narrow.go.compile, false);
  assert.equal(narrow.go.staticGuards, false);
  assert.equal(narrow.targets.some(item => item.path === 'unchanged-bad.js'), false);
  assert.equal(hook('codex').status, 0);

  // Changing policy config must widen script checks back to unchanged scripts.
  appendFileSync(path('.oxlintrc.json'), '\n');
  const wide = plan(['--hook', 'codex']);
  assert.equal(wide.widened, true);
  assert.equal(wide.targets.some(item => item.path === 'unchanged-bad.js'), true);
  const failed = hook('codex');
  assert.equal(failed.status, 2);
  assert.match(failed.stderr, /missingUnchangedSymbol/);
  assert.match(failed.stderr, /no-undef/);
});

test('hook mode checks untracked and staged scripts without polluting Antigravity stdout', t => {
  const { path, git, hook } = checkout(t);
  writeFileSync(path('new-untracked.mjs'), 'export const bad = (\n');
  const agBad = hook('antigravity', { hookEventName: 'PostToolUse', toolCall: { name: 'write_file' } });
  assert.equal(agBad.status, 0, agBad.stderr);
  const parsedBad = JSON.parse(agBad.stdout);
  assert.match(parsedBad.overwriteResult, /new-untracked\.mjs/);

  writeFileSync(path('new-untracked.mjs'), 'export const ok = 1;\n');
  const agGood = hook('antigravity', { hookEventName: 'PostToolUse', toolCall: { name: 'write_file' } });
  assert.equal(agGood.status, 0, agGood.stderr);
  assert.deepEqual(JSON.parse(agGood.stdout), {});

  // Staged violation masked by clean working file must still fail.
  writeFileSync(path('staged-bad.js'), '// @ts-ignore\nexport const x = 1;\n');
  git('add', 'staged-bad.js');
  writeFileSync(path('staged-bad.js'), 'export const x = 1;\n');
  const staged = hook('codex');
  assert.equal(staged.status, 2);
  assert.match(staged.stderr, /staged-bad\.js:1: forbidden @ts-ignore/);
});

test('plan=json is deterministic, sorted, and keeps finish/full broad', t => {
  const { path, plan } = checkout(t, { 'zeta.js': 'export const z = 1;\n', 'alpha.js': 'export const a = 1;\n' });
  appendFileSync(path('zeta.js'), '\n');
  appendFileSync(path('alpha.js'), '\n');
  const first = plan(['--hook', 'codex']);
  const second = plan(['--hook', 'codex']);
  assert.deepEqual(first, second);
  const paths = first.targets.map(item => item.path);
  assert.deepEqual(paths, [...paths].sort());

  const finish = plan([]);
  assert.equal(finish.mode, 'finish');
  assert.equal(finish.fallback, true);
  assert.equal(finish.go.vet, true);
  assert.equal(finish.go.compile, true);
  assert.deepEqual(finish.go.packages, ['./...']);

  const full = plan(['--full']);
  assert.equal(full.mode, 'full');
  assert.equal(full.fallback, true);
  assert.equal(full.go.vet, true);
  assert.equal(full.go.compile, true);
  assert.equal(full.suites.siteTests, true);
});

test('long hook failures are bounded while keeping diagnostic details', t => {
  const { path, hook } = checkout(t);
  const longIdent = 'missing_' + 'x'.repeat(500);
  const lines = Array.from({ length: 120 }, (_, i) => `export const v${i} = ${longIdent}_${i}();\n`).join('');
  writeFileSync(path('many-errors.js'), lines);
  const result = hook('codex');
  assert.equal(result.status, 2);
  assert.match(result.stderr, /no-undef/);
  assert.ok(result.stderr.length <= 4100, `expected bounded stderr, got ${result.stderr.length} chars`);
  assert.match(result.stderr, /chars truncated/);
});

test('Go hook mode runs check-only gofmt without mutating files and runs TestStaticGuards', { skip: !hasGo }, t => {
  const supervisorFiles = Object.fromEntries([
    'internal/supervisor/job_windows.go',
    'internal/supervisor/memory_windows.go',
    'internal/supervisor/tree_windows.go',
  ].map(name => [name, readFileSync(join(root, name), 'utf8')]));
  const { path, git, hook, plan } = checkout(t, supervisorFiles);
  const unformatted = 'package sample\nfunc   add(a,b int)int{return a+b}\n';
  const sampleFile = 'internal/sample/sample.go';
  mkdirSync(dirname(path(sampleFile)), { recursive: true });
  writeFileSync(path(sampleFile), unformatted);

  const goPlan = plan(['--hook', 'codex']);
  assert.deepEqual(goPlan.go.gofmt, [sampleFile]);
  assert.equal(goPlan.go.staticGuards, true);
  assert.equal(goPlan.go.vet, false);
  assert.equal(goPlan.go.compile, false);

  const workFail = hook('codex');
  assert.equal(workFail.status, 2);
  assert.match(workFail.stderr, /internal\/sample\/sample\.go: gofmt formatting mismatch/);
  assert.match(workFail.stderr, /gofmt -w internal\/sample\/sample\.go/);
  assert.equal(readFileSync(path(sampleFile), 'utf8'), unformatted, 'hook must not modify file in place');

  // Staged unformatted Go file hidden by formatted working copy must still fail.
  git('add', sampleFile);
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  const stagedFail = hook('codex');
  assert.equal(stagedFail.status, 2);
  assert.match(stagedFail.stderr, /Staged internal\/sample\/sample\.go: gofmt formatting mismatch/);

  // Formatted file with a static guard violation must fail TestStaticGuards.
  writeFileSync(path(sampleFile), 'package sample\n\nfunc fail() { panic("boom") }\n');
  git('add', sampleFile);
  const guardFail = hook('codex');
  assert.equal(guardFail.status, 2);
  assert.match(guardFail.stderr, /production panic/);

  // Valid formatted Go file passes without running vet or package suites.
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  git('add', sampleFile);
  assert.equal(hook('codex').status, 0);
});
