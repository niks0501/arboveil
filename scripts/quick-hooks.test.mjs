import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import test from 'node:test';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');

function findBinary(name) {
  const exe = process.platform === 'win32' ? `${name}.exe` : name;
  for (const dir of (process.env.PATH || '').split(delimiter)) {
    const candidate = join(dir, exe);
    if (dir && existsSync(candidate)) return candidate;
  }
  return null;
}

const realGo = findBinary('go');

function writeShim(dir, name, jsFile) {
  if (process.platform === 'win32') {
    writeFileSync(join(dir, `${name}.cmd`), `@echo off\r\n"${process.execPath}" "${jsFile}" %*\r\n`);
  } else {
    const file = join(dir, name);
    writeFileSync(file, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(jsFile)} "$@"\n`);
    chmodSync(file, 0o755);
  }
}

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
  delete env.NODE_OPTIONS;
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

test('hook mode skips unrelated broken scripts, observes oxlint worker cap and widens on root and nested config changes', t => {
  const { path, hook, plan } = checkout(t, {
    'unchanged-bad.js': 'missingUnchangedSymbol();\n',
    'site/src/ok.js': 'export const ok = 1;\n',
    'notes.md': 'hello\n',
  });
  const obsDir = mkdtempSync(join(tmpdir(), 'arboveil-node-obs-'));
  t.after(() => rmSync(obsDir, { recursive: true, force: true }));
  const nodeLog = join(obsDir, 'node.log');
  const preload = join(obsDir, 'preload.mjs');
  writeFileSync(preload, `import { appendFileSync } from 'node:fs';\nappendFileSync(${JSON.stringify(nodeLog)}, JSON.stringify(process.argv.slice(1)) + '\\n');\n`);
  const obsEnv = { NODE_OPTIONS: `--import=${pathToFileURL(preload).href}`, GOMAXPROCS: '1' };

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

  appendFileSync(path('site/src/ok.js'), '\n');
  writeFileSync(nodeLog, '');
  assert.equal(hook('codex', undefined, obsEnv).status, 0);
  const recorded = readFileSync(nodeLog, 'utf8');
  assert.match(recorded, /oxlint.*--deny-warnings.*--threads=1.*site\/src\/ok\.js/);
  assert.doesNotMatch(recorded, /unchanged-bad\.js/);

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

test('long failures prioritize explicit test failure records over generic file:line noise', t => {
  const { path, runCheck } = checkout(t);
  const shimDir = mkdtempSync(join(tmpdir(), 'arboveil-verbose-shim-'));
  t.after(() => rmSync(shimDir, { recursive: true, force: true }));
  const goShim = join(shimDir, 'go-shim.mjs');
  writeFileSync(goShim, `
for (let i = 0; i < 60; i++) console.log('helper.go:' + (i + 1) + ': verbose trace ok');
for (let i = 0; i < 120; i++) console.log('--- PASS: TestOk' + i + ' (0.01s)');
console.log('--- FAIL: TestNeedleFailure (0.02s)');
console.log('    needle_test.go:42: expected ok, got boom');
for (let i = 0; i < 120; i++) console.log('--- PASS: TestAfter' + i + ' (0.01s)');
process.exit(1);
`);
  writeShim(shimDir, 'go', goShim);
  writeFileSync(path('notes.md'), 'changed\n');
  const result = runCheck([], { extraEnv: { GITHUB_ACTIONS: 'true', PATH: `${shimDir}${delimiter}${process.env.PATH}` } });
  assert.equal(result.status, 2);
  assert.match(result.stderr, /--- FAIL: TestNeedleFailure/);
  assert.match(result.stderr, /needle_test\.go:42: expected ok, got boom/);
  assert.match(result.stderr, /Next: run go vet/);
  assert.ok(result.stderr.length <= 4100, `expected bounded stderr, got ${result.stderr.length} chars`);
  assert.match(result.stderr, /chars truncated/);
});

test('finish and full modes execute real broad Go stages and honor serial full budget', t => {
  const { path, runCheck } = checkout(t);
  const shimDir = mkdtempSync(join(tmpdir(), 'arboveil-broad-shim-'));
  t.after(() => rmSync(shimDir, { recursive: true, force: true }));
  const logFile = join(shimDir, 'go.log');
  const goShim = join(shimDir, 'go-shim.mjs');
  writeFileSync(goShim, `import { appendFileSync } from 'node:fs';\nappendFileSync(${JSON.stringify(logFile)}, 'GOMAXPROCS=' + process.env.GOMAXPROCS + ' args=' + process.argv.slice(2).join(' ') + '\\n');\n`);
  writeShim(shimDir, 'go', goShim);
  mkdirSync(path('.agents/checks'), { recursive: true });
  writeFileSync(path('.agents/checks/impeccable.test.mjs'), "import test from 'node:test'; test('ok', () => {});\n");
  const env = { GITHUB_ACTIONS: 'true', PATH: `${shimDir}${delimiter}${process.env.PATH}` };

  const finish = runCheck([], { extraEnv: env });
  assert.equal(finish.status, 0, finish.stderr);
  const finishCalls = readFileSync(logFile, 'utf8');
  assert.match(finishCalls, /args=vet \.\/\.\.\./);
  assert.match(finishCalls, /args=test -p=\d+ -run=\^\$ \.\/\.\.\./);
  assert.match(finishCalls, /args=test -p=\d+ -count=1 -skip E2E\|WarmCommands\|LoopbackOverhead \.\/\.\.\./);

  writeFileSync(logFile, '');
  const full = runCheck(['--full'], { extraEnv: { ...env, GOMAXPROCS: '2' } });
  assert.match(full.stderr, /npm ci --prefix site/);
  const fullCalls = readFileSync(logFile, 'utf8');
  assert.match(fullCalls, /GOMAXPROCS=1 args=test -p=1 -count=1 \.\/\.\.\./);
});

test('Go hook checks both snapshots as data with strict GOROOT gofmt, worker cap and required guard pass', { skip: !realGo }, t => {
  const supervisorFiles = Object.fromEntries([
    'internal/supervisor/job_windows.go',
    'internal/supervisor/memory_windows.go',
    'internal/supervisor/tree_windows.go',
  ].map(name => [name, readFileSync(join(root, name), 'utf8')]));
  const { path, git, hook } = checkout(t, supervisorFiles);

  const shimDir = mkdtempSync(join(tmpdir(), 'arboveil-go-shim-'));
  const emptyGoroot = mkdtempSync(join(tmpdir(), 'arboveil-empty-goroot-'));
  t.after(() => {
    rmSync(shimDir, { recursive: true, force: true });
    rmSync(emptyGoroot, { recursive: true, force: true });
  });
  const logFile = join(shimDir, 'calls.log');
  const goShim = join(shimDir, 'go-shim.mjs');
  const badFmtShim = join(shimDir, 'bad-fmt.mjs');
  writeFileSync(goShim, `
import { appendFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
const args = process.argv.slice(2);
appendFileSync(${JSON.stringify(logFile)}, 'go GOMAXPROCS=' + process.env.GOMAXPROCS + ' GOFLAGS=' + (process.env.GOFLAGS || '') + ' args=' + args.join(' ') + '\\n');
if (process.env.FAKE_EMPTY_GOROOT && args[0] === 'env' && args[1] === 'GOROOT') {
  console.log(${JSON.stringify(emptyGoroot)});
  process.exit(0);
}
const res = spawnSync(${JSON.stringify(realGo)}, args, { stdio: 'inherit', env: process.env });
process.exit(res.status ?? 1);
`);
  writeFileSync(badFmtShim, `console.error('wrong path gofmt used'); process.exit(99);\n`);
  writeShim(shimDir, 'go', goShim);
  writeShim(shimDir, 'gofmt', badFmtShim);
  const shimmedEnv = { PATH: `${shimDir}${delimiter}${process.env.PATH}` };

  const sampleFile = 'internal/sample/sample.go';
  mkdirSync(dirname(path(sampleFile)), { recursive: true });
  const unformatted = 'package sample\nfunc   add(a,b int)int{return a+b}\n';
  writeFileSync(path(sampleFile), unformatted);

  const missingGofmt = hook('codex', undefined, { ...shimmedEnv, FAKE_EMPTY_GOROOT: '1' });
  assert.equal(missingGofmt.status, 2);
  assert.match(missingGofmt.stderr, /is missing .*gofmt/);
  assert.doesNotMatch(missingGofmt.stderr, /wrong path gofmt used/);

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

  // Stage a formatted root file with an init side effect and a panic while keeping the working copy clean.
  const initMarker = join(shimDir, 'init-ran');
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  git('add', sampleFile);
  writeFileSync(path('staged_root.go'), `package arboveil\n\nimport "os"\n\nfunc init() { _ = os.WriteFile(${JSON.stringify(initMarker)}, []byte("ran"), 0o644) }\n\nfunc bad() { panic("boom") }\n`);
  git('add', 'staged_root.go');
  rmSync(path('staged_root.go'));
  const stagedGuardFail = hook('codex', undefined, shimmedEnv);
  assert.equal(stagedGuardFail.status, 2);
  assert.match(stagedGuardFail.stderr, /Staged snapshot: TestStaticGuards failed/);
  assert.match(stagedGuardFail.stderr, /production panic/);
  assert.equal(existsSync(initMarker), false);
  git('rm', '-q', '--cached', 'staged_root.go');

  // Stage deletion of an unsafe allowance file while keeping it on disk.
  git('rm', '-q', '--cached', 'internal/supervisor/job_windows.go');
  const stagedDeleteFail = hook('codex', undefined, shimmedEnv);
  assert.equal(stagedDeleteFail.status, 2);
  assert.match(stagedDeleteFail.stderr, /stale unsafe allowance: internal\/supervisor\/job_windows\.go/);
  git('add', 'internal/supervisor/job_windows.go');

  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  git('add', sampleFile);
  const skippedGuard = hook('codex', undefined, { ...shimmedEnv, GOFLAGS: '-skip=TestStaticGuards' });
  assert.equal(skippedGuard.status, 2);
  assert.match(skippedGuard.stderr, /TestStaticGuards (?:was skipped|did not report a pass)/);

  writeFileSync(logFile, '');
  const ok = hook('codex', undefined, { ...shimmedEnv, GOMAXPROCS: '1', GOFLAGS: '-p=8' });
  assert.equal(ok.status, 0, ok.stderr);
  const lines = readFileSync(logFile, 'utf8').trim().split('\n');
  assert.equal(lines.length, 3, lines.join('\n'));
  assert.match(lines[0], /args=env GOROOT/);
  assert.match(lines[1], /GOMAXPROCS=1 GOFLAGS= args=test -json -p=1 -count=1 -run \^TestStaticGuards\$ \./);
  assert.match(lines[2], /GOMAXPROCS=1 GOFLAGS= args=test -json -p=1 -count=1 -run \^TestStaticGuards\$ \./);
});
