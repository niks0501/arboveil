import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { data, Evaluator, Lexer, Parser } from '@actions/expressions';
import { parse } from 'yaml';

const root = resolve(import.meta.dirname, '..');
const read = name => readFileSync(join(root, name), 'utf8');
const stylesheet = 'site/src/style.css';

// Run the configured commands in a real index, without depending on another
// checkout's staged changes or recursively launching this integration suite.
function checkout(t) {
  const cwd = mkdtempSync(join(tmpdir(), 'arboveil staged '));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const path = name => join(cwd, name);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
  git('init', '-q', '--object-format=sha1');
  git('config', 'core.autocrlf', 'false');
  const copy = (name, dest = name) => {
    mkdirSync(dirname(path(dest)), { recursive: true });
    copyFileSync(join(root, name), path(dest));
  };
  for (const name of ['.gitignore', '.oxlintrc.json', 'package.json', 'go.mod', 'internal/db/db.go',
    'internal/deps/deps.go', 'site/src/home.css', stylesheet, 'site/src/client.js', '.agents/hooks.json']) copy(name);
  for (const file of readdirSync(join(root, 'scripts'))) {
    if (file.endsWith('.mjs') && !file.endsWith('.test.mjs')) copy(`scripts/${file}`);
  }
  // The size fixtures aren't complete Go packages. Give vet a complete root
  // package and a module boundary instead of substituting a fake Go command.
  copy('go.mod', 'internal/go.mod');
  copy('internal/aperr/errors.go', 'errors.go');
  symlinkSync(join(root, 'node_modules'), path('node_modules'), 'junction');
  git('add', '.');
  const base = git('write-tree');
  const env = { ...process.env, CLAUDE_PROJECT_DIR: cwd, ARBOVEIL_CHECK_BASE: base, ALLOW_TEST_EDITS: '' };
  delete env.NODE_TEST_CONTEXT;
  function hook(host, event) {
    const config = { codex: '.codex/hooks.json', claude: '.claude/settings.json', antigravity: '.agents/hooks.json' };
    const settings = JSON.parse(read(config[host]));
    const hooks = settings.hooks ?? settings['arboveil-verify'];
    const [entry] = hooks[event.hookEventName ?? 'PostToolUse'];
    const { command } = entry.hooks?.[0] ?? entry;
    const dir = path(host === 'antigravity' ? '.agents' : 'scripts');
    const options = { cwd: dir, input: JSON.stringify({ cwd: dir, ...event }), env, encoding: 'utf8' };
    // cmd.exe doesn't expand Claude's POSIX project variable. Exercise the
    // same Node entry point there without introducing an sh prerequisite.
    if (process.platform === 'win32' && host === 'claude') {
      return spawnSync(process.execPath, [path('scripts/check.mjs'), '--hook', host], options);
    }
    return spawnSync(command, { ...options, shell: true });
  }
  return { cwd, path, git, base, env, hook, copy };
}

function rejected(result, reason) {
  assert.equal(result.status, 2, result.stderr);
  assert.match(result.stderr, reason);
}

test('a restored stylesheet cannot hide staged growth from the Claude edit hook', t => {
  const { git, path, base, hook } = checkout(t);
  const edit = () => hook('claude', { tool_name: 'Write' });
  const lines = read(stylesheet).trimEnd().split('\n').length;
  appendFileSync(path(stylesheet), 'body { color: red; }\n');
  git('add', stylesheet);
  git('restore', '--source', base, '--worktree', stylesheet);
  const staged = git('write-tree');
  const reason = new RegExp(`style\\.css: ${lines + 1} lines exceeds ${lines}`);
  rejected(edit(), reason);
  assert.equal(git('write-tree'), staged);
  git('restore', '--source', base, '--staged', stylesheet);
  appendFileSync(path(stylesheet), 'body { color: red; }\n');
  rejected(edit(), reason);
});

test('Codex checks both sides of a partially staged script and lints renamed blobs without touching the index', t => {
  const { git, path, hook } = checkout(t);
  const edit = () => hook('codex', { tool_name: 'apply_patch' });
  const client = 'site/src/client.js';
  git('mv', '--', client, '-theme picker.ts');
  const dest = path('-theme picker.ts');
  writeFileSync(dest, 'export const mode = /[//]/; try { console.log(mode); } catch {}\n');
  git('add', '--', '-theme picker.ts');
  writeFileSync(dest, 'export const mode = "light";\n');
  rejected(edit(), /-theme picker\.ts:1: empty catch block/);
  writeFileSync(dest, 'export function theme(mode: any) { return mode; }\n');
  git('add', '--', '-theme picker.ts');
  rmSync(dest);
  const staged = git('write-tree');
  rejected(edit(), /no-explicit-any/);
  assert.equal(git('write-tree'), staged);
  writeFileSync(dest, 'export const mode = "dark";\n');
  git('add', '--', '-theme picker.ts');
  appendFileSync(dest, '// @ts-ignore\n');
  rejected(edit(), /-theme picker\.ts:2: forbidden @ts-ignore/);
});

test('Antigravity reports staged Astro violations and clears after a valid edit with excluded fixtures', t => {
  const { git, path, hook, copy } = checkout(t);
  const edit = () => hook('antigravity', { hookEventName: 'PostToolUse', toolCall: { name: 'edit_file' } });
  const page = path('site/src/Theme.astro');
  writeFileSync(page, '<script>\ntry { document.body.focus(); } catch { /* ignored */ }\n</script>');
  git('add', 'site');
  writeFileSync(page, '<h1>Theme</h1>');
  const failure = edit();
  assert.equal(failure.status, 0, failure.stderr);
  assert.match(JSON.parse(failure.stdout).overwriteResult, /Theme\.astro:2: empty catch block/);
  const stop = hook('antigravity', { hookEventName: 'Stop', terminationReason: 'NO_TOOL_CALL', continuationActive: false });
  assert.equal(JSON.parse(stop.stdout).decision, 'continue');
  copy(stylesheet, 'testdata/oversized.css');
  writeFileSync(path('testdata/script.js'), 'try { run(); } catch {}');
  git('add', '.');
  rmSync(path('testdata'), { recursive: true });
  appendFileSync(path('site/src/client.js'), '\ndocument.body.focus();\n');
  git('add', 'site');
  appendFileSync(path('site/src/client.js'), 'document.body.blur();\n');
  const clean = edit();
  assert.equal(clean.status, 0, clean.stderr);
  assert.deepEqual(JSON.parse(clean.stdout), {});
});

function evaluate(expression, github) {
  const context = JSON.parse(JSON.stringify({ github }), data.reviver);
  const source = expression.match(/^\$\{\{(.+)\}\}$/)?.[1] ?? expression;
  const { tokens } = new Lexer(source).lex();
  const tree = new Parser(tokens, ['github'], []).parse();
  return new Evaluator(tree, context).evaluate().coerceString();
}

test('reviewed CI edits use the merge parent or push base without bypassing staged checks', t => {
  const { git, path, cwd, env, copy } = checkout(t);
  copy('scripts/script-policy.test.mjs');
  git('add', 'scripts');
  const before = git('write-tree');
  appendFileSync(path('scripts/script-policy.test.mjs'), '\n');
  appendFileSync(path(stylesheet), 'body { color: red; }\n');
  git('add', stylesheet);
  git('restore', '--source', before, '--worktree', stylesheet);
  const { jobs } = parse(read('.github/workflows/ci.yml'));
  for (const job of [jobs.test, jobs['test-linux']]) {
    const step = job.steps.find(s => s.env?.ARBOVEIL_CHECK_BASE);
    const expression = step.env.ARBOVEIL_CHECK_BASE;
    assert.equal(evaluate(expression, { event_name: 'pull_request', event: {} }), 'HEAD^1');
    const base = evaluate(expression, { event_name: 'push', event: { before } });
    assert.equal(base, before);
    const options = { cwd, encoding: 'utf8', shell: true };
    const run = allow => spawnSync(step.run, { ...options, env: { ...env, GITHUB_ACTIONS: 'true', ARBOVEIL_CHECK_BASE: base, ALLOW_TEST_EDITS: allow } });
    rejected(run(''), /Existing tests changed: scripts\/script-policy\.test\.mjs/);
    rejected(run(step.env.ALLOW_TEST_EDITS), /style\.css: .* lines exceeds/);
  }
});

test('the final verifier discovers additional script test files', t => {
  const { cwd, path, env, copy } = checkout(t);
  copy('scripts/script-policy.test.mjs', 'scripts/handlers.test.mjs');
  copy('.agents/checks/impeccable.test.mjs');
  symlinkSync(join(root, '.agents/skills'), path('.agents/skills'), 'junction');
  const result = spawnSync(process.execPath, ['scripts/check.mjs'], { cwd, env: { ...env, GITHUB_ACTIONS: 'true' }, encoding: 'utf8' });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /empty catches in interpolation and after regex slashes/);
});

test('hook checks keep the script root lint policy across checkouts', t => {
  const other = checkout(t);
  const config = JSON.parse(read('.oxlintrc.json'));
  config.rules['typescript/no-explicit-any'] = 'off';
  writeFileSync(other.path('.oxlintrc.json'), JSON.stringify(config));
  writeFileSync(other.path('site/src/value.ts'), 'export const value: any = 1;\n');
  const result = spawnSync(process.execPath, [join(root, 'scripts/check.mjs'), '--hook', 'claude'], {
    cwd: root,
    input: JSON.stringify({ cwd: other.cwd, tool_name: 'Write' }),
    env: { ...other.env, ARBOVEIL_CHECK_BASE: other.base },
    encoding: 'utf8',
  });
  rejected(result, /no-explicit-any/);
});
