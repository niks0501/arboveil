import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { checkJS } from './check.mjs';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');

// Exercise the repository's edit policy against Git's index and working tree
// without committing anything or depending on an installed Git identity.
function checkout(t) {
  const cwd = mkdtempSync(join(tmpdir(), 'arboveil check '));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  const path = name => join(cwd, name);
  git('init', '-q', '--object-format=sha1');
  for (const file of ['readme_test.go', 'scripts/check.test.mjs', 'internal/db/db.go', 'internal/deps/deps.go', 'site/src/home.css', 'site/src/style.css']) {
    mkdirSync(dirname(path(file)), { recursive: true });
    copyFileSync(join(root, file), path(file));
  }
  git('add', '.');
  const base = git('write-tree');
  function hook(host, payload, allow = '') {
    return spawnSync(process.execPath, [script, '--hook', host], {
      cwd, encoding: 'utf8', input: JSON.stringify({ cwd: path('scripts'), ...payload }),
      env: { ...process.env, ARBOVEIL_CHECK_BASE: base, ALLOW_TEST_EDITS: allow },
    });
  }
  return { git, path, hook };
}

function rejected(result, pattern) {
  assert.equal(result.status, 2, result.stderr);
  assert.match(result.stderr, pattern);
}

test('test edit policy covers tracked edits, staged renames and deletions, not additions', t => {
  const { path, hook, git } = checkout(t);
  const check = allow => hook('codex', { tool_name: 'apply_patch' }, allow);
  const baseTree = git('write-tree');
  appendFileSync(path('readme_test.go'), '\n');
  rejected(check(), /Existing tests changed: readme_test.go/);
  git('add', 'readme_test.go');
  git('restore', '--source', baseTree, '--worktree', 'readme_test.go');
  rejected(check(), /Existing tests changed: readme_test.go/);
  git('restore', '--source', baseTree, '--staged', 'readme_test.go');
  renameSync(path('scripts/check.test.mjs'), path('scripts/check.mjs'));
  git('add', '-A');
  rejected(check(), /Existing tests changed: scripts\/check.test.mjs/);
  rmSync(path('readme_test.go'));
  rejected(check(), /Existing tests changed: readme_test.go/);
  // The override must reach the next guard, not turn off verification.
  appendFileSync(path('internal/db/db.go'), '\n');
  rejected(check('1'), /db.go: .* exceeds/);
});

test('Codex post-edit command resolves the checkout from a subdirectory and reads stdin', t => {
  const { path, git } = checkout(t);
  copyFileSync(script, path('scripts/check.mjs'));
  const base = git('write-tree');
  git('rm', '--cached', 'readme_test.go');
  const config = JSON.parse(readFileSync(join(root, '.codex/hooks.json'), 'utf8'));
  const { command } = config.hooks.PostToolUse[0].hooks[0];
  const result = spawnSync(command, {
    shell: true, cwd: path('scripts'), encoding: 'utf8',
    input: JSON.stringify({ tool_name: 'apply_patch', cwd: path('scripts') }),
    env: { ...process.env, ARBOVEIL_CHECK_BASE: base, ALLOW_TEST_EDITS: '' },
  });
  rejected(result, /Existing tests changed: readme_test.go/);
});

test('size policy counts an unterminated last line, excludes fixtures and rejects stale allowances', t => {
  const { path, hook, git } = checkout(t);
  const check = () => hook('claude', { tool_name: 'Write' });
  const source = readFileSync(path('internal/db/db.go'), 'utf8').split('\n');
  mkdirSync(path('testdata'));
  writeFileSync(path('testdata/input.go'), source.join('\n'));
  writeFileSync(path('new_test.go'), source.slice(0, 1000).join('\n') + '\n');
  git('add', 'new_test.go');
  writeFileSync(path('large file.go'), source.slice(0, 1000).join('\n') + '\n// end');
  rejected(check(), /large file.go: 1001 lines exceeds 1000/);
  rmSync(path('large file.go'));
  writeFileSync(path('internal/db/db.go'), source.slice(0, 1000).join('\n'));
  rejected(check(), /db.go: remove stale size allowance/);
});

test('JS shortcut policy rejects suppressions and empty handlers beyond the storage exceptions', () => {
  for (const directive of ['@ts-ignore', '@ts-nocheck', 'eslint-disable-next-line']) {
    assert.throws(() => checkJS('client.js', `// ${directive}\nstart();`), /forbidden/);
  }
  for (const path of ['site/src/client.js', 'site/src/Layout.astro']) {
    const src = readFileSync(join(root, path), 'utf8');
    checkJS(path, src);
    assert.throws(() => checkJS(path, src + '\ntry { start(); } catch (error) { /* ignored */ }'), /empty catch/);
  }
});

test('hook contracts preserve shell results and request at most one Antigravity continuation', t => {
  const { hook, path } = checkout(t);
  const ag = payload => {
    const result = hook('antigravity', payload);
    assert.equal(result.status, 0, result.stderr);
    return JSON.parse(result.stdout);
  };
  const write = { hookEventName: 'PostToolUse', toolCall: { name: 'write_file' } };
  assert.deepEqual(ag(write), {});
  appendFileSync(path('readme_test.go'), '\n');
  assert.match(ag(write).overwriteResult, /Existing tests changed/);
  const stop = { hookEventName: 'Stop', terminationReason: 'NO_TOOL_CALL', continuationActive: false };
  const result = ag(stop);
  assert.equal(result.decision, 'continue');
  assert.match(result.reason, /Existing tests changed/);
  assert.deepEqual(ag({ ...stop, continuationActive: true }), {});
  assert.deepEqual(ag({ ...stop, terminationReason: 'USER_CANCELED' }), {});
  assert.deepEqual(ag({ toolCall: { name: 'run_command', args: { CommandLine: 'npm ci' } } }), {});
  const shell = command => hook('claude', { tool_name: 'Bash', tool_input: { command } });
  assert.equal(shell('git status --short').status, 0);
  rejected(shell('git status && npm ci'), /Existing tests changed/);
});
