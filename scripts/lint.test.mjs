import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { checkJS, lintJS } from './check.mjs';

const root = resolve(import.meta.dirname, '..');
const oxlintBin = join(root, 'node_modules/oxlint/bin/oxlint');
const oxlintConfig = join(root, '.oxlintrc.json');

function tempDir(t) {
  const dir = mkdtempSync(join(tmpdir(), 'arboveil-lint-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function runOxlint(file) {
  return spawnSync(process.execPath, [oxlintBin, '--deny-warnings', '-c', oxlintConfig, file], {
    cwd: root,
    encoding: 'utf8',
  });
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

test('oxlint rejects undefined identifiers in JavaScript files', (t) => {
  const file = join(tempDir(t), 'bad.mjs');
  writeFileSync(file, 'missingGlobal();\n');
  const result = runOxlint(file);
  assert.notEqual(result.status, 0);
  assert.match(`${result.stdout}\n${result.stderr}`, /no-undef/);
});

test('oxlint rejects explicit any and unused variables in TypeScript files', (t) => {
  const file = join(tempDir(t), 'bad.ts');
  writeFileSync(file, 'export function take(value: any) {\n  const unused = value;\n  return 1;\n}\n');
  const result = runOxlint(file);
  assert.notEqual(result.status, 0);
  const output = `${result.stdout}\n${result.stderr}`;
  assert.match(output, /no-explicit-any/);
  assert.match(output, /no-unused-vars/);
});

test('oxlint rejects frontmatter and script defects in Astro files', (t) => {
  const file = join(tempDir(t), 'bad.astro');
  writeFileSync(file, '---\nmissingFrontmatter();\n---\n<script>\nmissingClient();\n</script>\n');
  const result = runOxlint(file);
  assert.notEqual(result.status, 0);
  const output = `${result.stdout}\n${result.stderr}`;
  assert.match(output, /missingFrontmatter/);
  assert.match(output, /missingClient/);
  assert.match(output, /no-undef/);
});

test('lintJS fails loudly with npm ci --ignore-scripts guidance when oxlint is missing', (t) => {
  const dir = tempDir(t);
  const missingBin = join(dir, 'node_modules/oxlint/bin/oxlint');
  assert.throws(
    () => lintJS(['scripts/check.mjs'], { bin: missingBin, config: oxlintConfig, cwd: root }),
    /npm ci --ignore-scripts/,
  );

  // Verify the same failure exits 2 through scripts/check.mjs --hook on a JS edit.
  const baseFiles = [
    'scripts/check.mjs',
    'internal/db/db.go',
    'internal/deps/deps.go',
    'site/src/home.css',
    'site/src/style.css',
  ];
  for (const file of baseFiles) {
    mkdirSync(join(dir, file, '..'), { recursive: true });
    copyFileSync(join(root, file), join(dir, file));
  }
  execFileSync('git', ['init', '-q', '--object-format=sha1'], { cwd: dir });
  execFileSync('git', ['add', ...baseFiles], { cwd: dir });
  const base = execFileSync('git', ['write-tree'], { cwd: dir, encoding: 'utf8' }).trim();
  writeFileSync(join(dir, 'sample.js'), 'export const ok = 1;\n');
  const result = spawnSync(process.execPath, [join(dir, 'scripts/check.mjs'), '--hook', 'codex'], {
    cwd: dir,
    encoding: 'utf8',
    input: JSON.stringify({ cwd: dir, tool_name: 'apply_patch' }),
    env: { ...process.env, ARBOVEIL_CHECK_BASE: base },
  });
  assert.equal(result.status, 2);
  assert.match(result.stderr, /npm ci --ignore-scripts/);
});
