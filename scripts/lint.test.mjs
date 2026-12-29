import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { checkJS } from './check.mjs';

const root = resolve(import.meta.dirname, '..');
const script = join(root, 'scripts/check.mjs');
const sizeFiles = [
  'internal/db/db.go',
  'internal/deps/deps.go',
  'site/src/home.css',
  'site/src/style.css',
];

function checkout(t, files = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'arboveil-lint-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const git = (...args) => execFileSync('git', args, { cwd: dir, encoding: 'utf8' }).trim();
  const path = name => join(dir, name);
  git('init', '-q', '--object-format=sha1');
  for (const file of sizeFiles) {
    mkdirSync(dirname(path(file)), { recursive: true });
    copyFileSync(join(root, file), path(file));
  }
  for (const [name, content] of Object.entries(files)) {
    mkdirSync(dirname(path(name)), { recursive: true });
    writeFileSync(path(name), content);
  }
  git('add', '.');
  const base = git('write-tree');
  function hook(scriptPath = script) {
    return spawnSync(process.execPath, [scriptPath, '--hook', 'codex'], {
      cwd: dir,
      encoding: 'utf8',
      input: JSON.stringify({ cwd: dir, tool_name: 'apply_patch' }),
      env: { ...process.env, ARBOVEIL_CHECK_BASE: base },
    });
  }
  return { path, hook };
}

test('checkJS rejects oxlint-disable comments but ignores quoted literals', () => {
  for (const source of [
    '// oxlint-disable-next-line no-undef\nstart();\n',
    '/* oxlint-disable */\nstart();\n',
    '// oxlint-disable\nstart();\n',
  ]) {
    assert.throws(() => checkJS('sample.js', source), /forbidden oxlint-disable/);
  }
  assert.doesNotThrow(() => checkJS('sample.js', "const note = '// oxlint-disable-next-line';\nconsole.log(note);\n"));
});

test('check gate rejects tracked JS defects and skips unchanged bad files in hook mode', (t) => {
  const { path, hook } = checkout(t, { 'unchanged.mjs': 'missingUnchanged();\n' });
  writeFileSync(path('notes.txt'), 'unrelated edit\n');
  const unchanged = hook();
  assert.doesNotMatch(`${unchanged.stdout}\n${unchanged.stderr}`, /missingUnchanged|no-undef/);

  writeFileSync(path('unchanged.mjs'), 'missingTracked();\n');
  const tracked = hook();
  assert.equal(tracked.status, 2);
  assert.match(tracked.stderr, /missingTracked/);
  assert.match(tracked.stderr, /no-undef/);
});

test('check gate rejects untracked dash-prefixed TypeScript and Astro defects', (t) => {
  const ts = checkout(t);
  writeFileSync(ts.path('-sample.ts'), 'export function take(value: any) {\n  const unused = value;\n  return 1;\n}\n');
  const tsResult = ts.hook();
  assert.equal(tsResult.status, 2);
  assert.match(tsResult.stderr, /no-explicit-any/);
  assert.match(tsResult.stderr, /no-unused-vars/);

  const astro = checkout(t);
  writeFileSync(astro.path('bad.astro'), '---\nmissingFrontmatter();\n---\n<script>\nmissingClient();\n</script>\n');
  const astroResult = astro.hook();
  assert.equal(astroResult.status, 2);
  assert.match(astroResult.stderr, /missingFrontmatter/);
  assert.match(astroResult.stderr, /missingClient/);
  assert.match(astroResult.stderr, /no-undef/);
});

test('check gate exits 2 with npm ci --ignore-scripts when oxlint is missing', (t) => {
  const { path, hook } = checkout(t);
  const localScript = path('scripts/check.mjs');
  mkdirSync(dirname(localScript), { recursive: true });
  copyFileSync(script, localScript);
  writeFileSync(path('sample.js'), 'export const ok = 1;\n');
  const result = hook(localScript);
  assert.equal(result.status, 2);
  assert.match(result.stderr, /npm ci --ignore-scripts/);
});
