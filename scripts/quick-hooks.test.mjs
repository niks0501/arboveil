import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import test from 'node:test';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');
const hasGo = spawnSync('go', ['version'], { stdio: 'ignore' }).status === 0;

function createObserver(t) {
  const dir = mkdtempSync(join(tmpdir(), 'arboveil-obs-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const logFile = join(dir, 'calls.log');
  const preload = join(dir, 'preload.mjs');
  writeFileSync(preload, `
import cp from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { syncBuiltinESMExports } from 'node:module';

const mode = process.env.TEST_OBS_MODE || '';
const logFile = process.env.TEST_OBS_LOG;
const realExec = cp.execFileSync;

cp.execFileSync = function patchedExecFileSync(command, args = [], options = {}) {
  if (logFile && (command === 'go' || command.endsWith('gofmt') || command.endsWith('gofmt.exe') || args.some(a => String(a).includes('oxlint') || String(a).startsWith('--test-concurrency=')))) {
    const env = options.env || process.env;
    appendFileSync(logFile, JSON.stringify({ command, args, gomaxprocs: env.GOMAXPROCS, goflags: env.GOFLAGS || '' }) + '\\n');
  }
  if (mode === 'empty-goroot' && command === 'go' && args[0] === 'env' && args[1] === 'GOROOT') {
    return process.env.TEST_EMPTY_GOROOT + '\\n';
  }
  if (mode === 'verbose-pkg-fail' && command === 'go') {
    if (args[0] === 'vet' || args.includes('-run=^$')) return '';
    if (args[0] === 'test') {
      const lines = [];
      for (let i = 0; i < 60; i++) lines.push('helper.go:' + (i + 1) + ': verbose trace ok');
      for (let i = 0; i < 120; i++) lines.push('--- PASS: TestOk' + i + ' (0.01s)');
      lines.push('--- FAIL: TestNeedleFailure (0.02s)');
      lines.push('    needle_test.go:42: expected ok, got boom');
      for (let i = 0; i < 120; i++) lines.push('--- PASS: TestAfter' + i + ' (0.01s)');
      const err = new Error('exit 1');
      err.stdout = lines.join('\\n') + '\\n';
      err.stderr = '';
      throw err;
    }
  }
  if (mode === 'broad-mock' && command === 'go') {
    return '';
  }
  if (mode === 'fake-path-gofmt' && (command === 'gofmt' || command === 'gofmt.exe')) {
    const err = new Error('wrong path gofmt used');
    err.stderr = 'wrong path gofmt used';
    throw err;
  }
  return realExec.call(this, command, args, options);
};
syncBuiltinESMExports();
`);
  const readLog = () => existsSync(logFile)
    ? readFileSync(logFile, 'utf8').trim().split('\n').filter(Boolean).map(line => JSON.parse(line))
    : [];
  const clearLog = () => writeFileSync(logFile, '');
  const obsEnv = (mode = '', extra = {}) => ({
    NODE_OPTIONS: `--import=${pathToFileURL(preload).href}`,
    TEST_OBS_LOG: logFile,
    TEST_OBS_MODE: mode,
    ...extra,
  });
  return { dir, readLog, clearLog, obsEnv };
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
  const obs = createObserver(t);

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
  obs.clearLog();
  assert.equal(hook('codex', undefined, obs.obsEnv('', { GOMAXPROCS: '1' })).status, 0);
  const oxlintCalls = obs.readLog().filter(call => call.args.some(arg => String(arg).includes('oxlint')));
  assert.equal(oxlintCalls.length, 1);
  assert.ok(oxlintCalls[0].args.includes('--deny-warnings'));
  assert.ok(oxlintCalls[0].args.includes('--threads=1'));
  assert.ok(oxlintCalls[0].args.includes('site/src/ok.js'));
  assert.equal(oxlintCalls[0].args.includes('unchanged-bad.js'), false);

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

test('long package test failures keep explicit failure records and package rerun scope', t => {
  const { path, runCheck } = checkout(t);
  const obs = createObserver(t);
  writeFileSync(path('notes.md'), 'changed\n');

  const finishFail = runCheck([], { extraEnv: obs.obsEnv('verbose-pkg-fail', { GITHUB_ACTIONS: 'true' }) });
  assert.equal(finishFail.status, 2);
  assert.match(finishFail.stderr, /--- FAIL: TestNeedleFailure/);
  assert.match(finishFail.stderr, /needle_test\.go:42: expected ok, got boom/);
  assert.match(finishFail.stderr, /Next: run go test -p=\d+ -count=1 -skip 'E2E\|WarmCommands\|LoopbackOverhead' \.\/\.\.\./);
  assert.ok(finishFail.stderr.length <= 4100, `expected bounded stderr, got ${finishFail.stderr.length} chars`);
  assert.match(finishFail.stderr, /chars truncated/);

  const fullFail = runCheck(['--full'], { extraEnv: obs.obsEnv('verbose-pkg-fail', { GITHUB_ACTIONS: 'true' }) });
  assert.equal(fullFail.status, 2);
  assert.match(fullFail.stderr, /Next: run go test -p=1 -count=1 \.\/\.\.\./);
});

test('finish and full modes execute real broad Go and Node stages with enforced worker limits', t => {
  const { path, runCheck } = checkout(t);
  const obs = createObserver(t);
  mkdirSync(path('.agents/checks'), { recursive: true });
  writeFileSync(path('.agents/checks/impeccable.test.mjs'), "import assert from 'node:assert/strict';\nimport test from 'node:test';\ntest('value check', () => assert.equal(2 + 2, 4));\n");
  writeFileSync(path('scripts/extra.test.mjs'), "import assert from 'node:assert/strict';\nimport test from 'node:test';\ntest('extra verifier check', () => assert.equal(3 * 3, 9));\n");

  const finish = runCheck([], { extraEnv: obs.obsEnv('broad-mock', { GITHUB_ACTIONS: 'true', GOMAXPROCS: '1' }) });
  assert.equal(finish.status, 0, finish.stderr);
  const finishCalls = obs.readLog();
  assert.ok(finishCalls.some(c => c.command === 'go' && c.args.join(' ') === 'vet ./...'));
  assert.ok(finishCalls.some(c => c.command === 'go' && c.args.join(' ') === 'test -p=1 -run=^$ ./...'));
  assert.ok(finishCalls.some(c => c.command === 'go' && c.args.join(' ') === 'test -p=1 -count=1 -skip E2E|WarmCommands|LoopbackOverhead ./...'));
  assert.ok(finishCalls.some(c => c.args.includes('--test-concurrency=1') && c.args.some(a => a.includes('extra.test.mjs'))));
  assert.ok(finishCalls.some(c => c.args.includes('--test-concurrency=1') && c.args.includes('.agents/checks/impeccable.test.mjs')));

  obs.clearLog();
  const cappedFinish = runCheck([], { extraEnv: obs.obsEnv('broad-mock', { GITHUB_ACTIONS: 'true', GOMAXPROCS: '8', GOFLAGS: '-p=8' }) });
  assert.equal(cappedFinish.status, 0, cappedFinish.stderr);
  const cappedCalls = obs.readLog();
  assert.ok(cappedCalls.some(c => c.command === 'go' && c.gomaxprocs === '2' && c.goflags === '' && c.args.join(' ') === 'test -p=2 -count=1 -skip E2E|WarmCommands|LoopbackOverhead ./...'));
  assert.ok(cappedCalls.some(c => c.args.includes('--test-concurrency=2') && c.args.some(a => a.includes('extra.test.mjs'))));
  assert.ok(cappedCalls.some(c => c.args.includes('--test-concurrency=2') && c.args.includes('.agents/checks/impeccable.test.mjs')));
  assert.ok(cappedCalls.some(c => c.args.some(a => String(a).includes('oxlint')) && c.args.includes('--threads=2')));

  obs.clearLog();
  const full = runCheck(['--full'], { extraEnv: obs.obsEnv('broad-mock', { GITHUB_ACTIONS: 'true', GOMAXPROCS: '2' }) });
  assert.match(full.stderr, /npm ci --prefix site/);
  const fullCalls = obs.readLog();
  assert.ok(fullCalls.some(c => c.command === 'go' && c.gomaxprocs === '1' && c.args.join(' ') === 'test -p=1 -count=1 ./...'));
});

test('Go hook checks both snapshots as data with strict GOROOT gofmt, worker cap and required guard pass', { skip: !hasGo }, t => {
  const supervisorFiles = Object.fromEntries([
    'internal/supervisor/job_windows.go',
    'internal/supervisor/memory_windows.go',
    'internal/supervisor/tree_windows.go',
  ].map(name => [name, readFileSync(join(root, name), 'utf8')]));
  const { path, git, hook } = checkout(t, supervisorFiles);
  const obs = createObserver(t);
  const emptyGoroot = mkdtempSync(join(tmpdir(), 'arboveil-empty-goroot-'));
  t.after(() => rmSync(emptyGoroot, { recursive: true, force: true }));

  const sampleFile = 'internal/sample/sample.go';
  mkdirSync(dirname(path(sampleFile)), { recursive: true });
  const unformatted = 'package sample\nfunc   add(a,b int)int{return a+b}\n';
  writeFileSync(path(sampleFile), unformatted);

  obs.clearLog();
  const missingGofmt = hook('codex', undefined, obs.obsEnv('empty-goroot', { TEST_EMPTY_GOROOT: emptyGoroot }));
  assert.equal(missingGofmt.status, 2);
  assert.match(missingGofmt.stderr, /is missing .*gofmt/);
  assert.equal(obs.readLog().some(call => /gofmt(?:\.exe)?$/.test(call.command)), false);

  const workFail = hook('codex', undefined, obs.obsEnv('fake-path-gofmt'));
  assert.equal(workFail.status, 2);
  assert.match(workFail.stderr, /internal\/sample\/sample\.go: gofmt formatting mismatch/);
  assert.match(workFail.stderr, /gofmt.*-w -- 'internal\/sample\/sample\.go'/);
  assert.equal(readFileSync(path(sampleFile), 'utf8'), unformatted);

  // Stage an unformatted version while leaving the working copy formatted.
  git('add', sampleFile);
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  const stagedFmtFail = hook('codex', undefined, obs.obsEnv('fake-path-gofmt'));
  assert.equal(stagedFmtFail.status, 2);
  assert.match(stagedFmtFail.stderr, /Staged internal\/sample\/sample\.go: gofmt formatting mismatch/);

  // Stage a formatted root file and guard file with init side effects while keeping working tree safe.
  const initMarker = join(obs.dir, 'init-ran');
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');
  git('add', sampleFile);
  writeFileSync(path('staged_root.go'), `package arboveil\n\nimport "os"\n\nfunc init() {\n\t_ = os.WriteFile(${JSON.stringify(initMarker)}, []byte("ran"), 0o644)\n}\n\nfunc bad() { panic("boom") }\n`);
  git('add', 'staged_root.go');
  rmSync(path('staged_root.go'));
  const stagedGuardFail = hook('codex', undefined, obs.obsEnv());
  assert.equal(stagedGuardFail.status, 2);
  assert.match(stagedGuardFail.stderr, /Staged snapshot: TestStaticGuards failed/);
  assert.match(stagedGuardFail.stderr, /staged_root\.go:.*production panic/);
  assert.equal(existsSync(initMarker), false);
  git('rm', '-q', '--cached', 'staged_root.go');

  const guardMarker = join(obs.dir, 'guard-init-ran');
  const workingGuard = readFileSync(path('static_guards_test.go'), 'utf8');
  writeFileSync(path('static_guards_test.go'), `package arboveil_test\n\nimport "os"\n\n//nolint:errcheck\nfunc init() {\n\t_ = os.WriteFile(${JSON.stringify(guardMarker)}, []byte("ran"), 0o644)\n}\n`);
  git('add', 'static_guards_test.go');
  writeFileSync(path('static_guards_test.go'), workingGuard);
  const stagedGuardExec = hook('codex', undefined, obs.obsEnv('', { ALLOW_TEST_EDITS: '1' }));
  assert.equal(stagedGuardExec.status, 2);
  assert.match(stagedGuardExec.stderr, /Staged snapshot: TestStaticGuards failed/);
  assert.match(stagedGuardExec.stderr, /nolint/);
  assert.equal(existsSync(guardMarker), false);
  git('add', 'static_guards_test.go');

  // Stage deletion of an unsafe allowance file while keeping it on disk.
  git('rm', '-q', '--cached', 'internal/supervisor/job_windows.go');
  const stagedDeleteFail = hook('codex', undefined, obs.obsEnv());
  assert.equal(stagedDeleteFail.status, 2);
  assert.match(stagedDeleteFail.stderr, /stale unsafe allowance: internal\/supervisor\/job_windows\.go/);
  git('add', 'internal/supervisor/job_windows.go');

  writeFileSync(path(sampleFile), 'package sample\r\n\r\nfunc add(a, b int) int { return a + b }\r\n');
  assert.equal(hook('codex', undefined, obs.obsEnv()).status, 0);
  writeFileSync(path(sampleFile), 'package sample\n\nfunc add(a, b int) int { return a + b }\n');

  const skippedGuard = hook('codex', undefined, obs.obsEnv('', { GOFLAGS: '-skip=TestStaticGuards' }));
  assert.equal(skippedGuard.status, 2);
  assert.match(skippedGuard.stderr, /TestStaticGuards (?:was skipped|did not report a pass)/);

  obs.clearLog();
  const ok = hook('codex', undefined, obs.obsEnv('', { GOMAXPROCS: '1', GOFLAGS: '-p=8' }));
  assert.equal(ok.status, 0, ok.stderr);
  const calls = obs.readLog();
  assert.equal(calls.length, 4, JSON.stringify(calls));
  assert.equal(calls[0].command, 'go');
  assert.deepEqual(calls[0].args, ['env', 'GOROOT']);
  assert.match(calls[1].command, /gofmt(?:\.exe)?$/);
  assert.equal(calls[2].command, 'go');
  assert.equal(calls[2].gomaxprocs, '1');
  assert.equal(calls[2].goflags, '');
  assert.deepEqual(calls[2].args, ['test', '-json', '-p=1', '-count=1', '-run', '^TestStaticGuards$', '.']);
  assert.equal(calls[3].command, 'go');
  assert.equal(calls[3].gomaxprocs, '1');
  assert.equal(calls[3].goflags, '');
  assert.deepEqual(calls[3].args, ['test', '-json', '-p=1', '-count=1', '-run', '^TestStaticGuards$', 'static_guards_test.go']);
});
