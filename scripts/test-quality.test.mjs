import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { checkJS } from './check.mjs';

const hasGo = (() => {
  try {
    execFileSync('go', ['version'], { stdio: 'ignore' });
    return true;
  } catch {
    return false;
  }
})();

test('checkJS rejects focused, unconditionally skipped and trivially true Node test constructs', () => {
  const rejected = [
    ['test.only', "import test from 'node:test';\ntest.only('a', () => {});\n", /focused Node test/],
    ['it.only alias', "import { it as spec } from 'node:test';\nspec.only('a', () => {});\n", /focused Node test/],
    ['describe.only namespace', "import * as nt from 'node:test';\nnt.describe.only('a', () => {});\n", /focused Node test/],
    ['computed only', "import test from 'node:test';\ntest['only']('a', () => {});\n", /focused Node test/],
    ['options only true', "import test from 'node:test';\ntest('a', { only: true }, () => {});\n", /only: true/],
    ['options only !false', "import test from 'node:test';\ntest('a', { only: !false }, () => {});\n", /only: true/],
    ['test.skip', "import test from 'node:test';\ntest.skip('a', () => {});\n", /unconditionally skipped/],
    ['test.todo', "import test from 'node:test';\ntest.todo('a', () => {});\n", /unconditionally skipped/],
    ['options skip true', "import test from 'node:test';\ntest('a', { skip: true }, () => {});\n", /skip: true/],
    ['options skip reason', "import test from 'node:test';\ntest('a', { skip: 'later' }, () => {});\n", /skip: "later"/],
    ['options todo true', "import test from 'node:test';\ntest('a', { todo: true }, () => {});\n", /todo: true/],
    ['entry t.skip()', "import test from 'node:test';\ntest('a', t => { t.skip('disabled'); });\n", /t\.skip at entry/],
    ['assert(true)', "import assert from 'node:assert/strict';\nassert(true);\n", /trivially true assertion/],
    ['assert.ok(true)', "import assert from 'node:assert/strict';\nassert.ok(true);\n", /trivially true assertion/],
    ['assert.ok(1)', "import assert from 'node:assert';\nassert.ok(1);\n", /trivially true assertion/],
    ['named ok alias', "import { ok as check } from 'node:assert/strict';\ncheck('yes');\n", /trivially true assertion/],
    ['assert.equal identical literals', "import assert from 'node:assert/strict';\nassert.equal(1, 1);\n", /trivially true assertion/],
    ['assert.strictEqual identical strings', "import assert from 'node:assert/strict';\nassert.strictEqual('a', 'a');\n", /trivially true assertion/],
    ['assert.deepEqual identical null', "import assert from 'node:assert/strict';\nassert.deepEqual(null, null);\n", /trivially true assertion/],
    ['named strictEqual alias', "import { strictEqual as eq } from 'node:assert/strict';\neq(true, true);\n", /trivially true assertion/],
  ];
  for (const [label, src, pattern] of rejected) {
    assert.throws(() => checkJS('scripts/sample.test.mjs', src), pattern, label);
  }
});

test('checkJS allows conditional skips, comments, strings, shadowed names and non-trivial assertions', () => {
  const allowed = [
    ['conditional platform skip', "import test from 'node:test';\ntest('linux', { skip: process.platform === 'win32' }, () => {});\n"],
    ['conditional tool skip', "import test from 'node:test';\nconst hasGo = false;\ntest('go', { skip: !hasGo }, () => {});\n"],
    ['options only false', "import test from 'node:test';\ntest('a', { only: false }, () => {});\n"],
    ['conditional t.skip inside if', "import test from 'node:test';\ntest('a', t => { if (process.platform === 'win32') { t.skip('win'); return; } });\n"],
    ['comments and strings', "import test from 'node:test';\n// test.only('a', () => {})\ntest('doc', () => { const s = 'assert.ok(true) test.skip()'; if (!s) throw new Error('empty'); });\n"],
    ['template literal example', "import assert from 'node:assert/strict';\nconst example = `import test from 'node:test';\ntest.only('x', () => assert.ok(true));`;\nassert.equal(example.includes('only'), true);\n"],
    ['shadowed test and assert params', "import test from 'node:test';\nimport assert from 'node:assert/strict';\nfunction helper(test, assert) { test.only('x', () => {}); assert.ok(true); }\ntest('ok', () => { helper({ only() {} }, { ok() {} }); });\n"],
    ['unrelated object methods', "import test from 'node:test';\nconst fake = { only() {}, skip() {}, ok() {} };\ntest('ok', () => { fake.only(); fake.skip(); fake.ok(true); });\n"],
    ['non-trivial assertions', "import assert from 'node:assert/strict';\nconst x = 1 + 1;\nassert.equal(x, 2);\nassert.ok(x > 0);\nassert.strictEqual(0, -0);\n"],
    ['non-test script ignored', "import test from 'node:test';\ntest.only('example', () => {});\n"],
  ];
  for (const [label, src] of allowed) {
    const file = label === 'non-test script ignored' ? 'scripts/helper.mjs' : 'scripts/sample.test.mjs';
    assert.doesNotThrow(() => checkJS(file, src), label);
  }
});

test('Go hook rejects staged test-quality violations without modifying working files', { skip: !hasGo }, () => {
  const dir = mkdtempSync(join(tmpdir(), 'arboveil-tq-'));
  try {
    writeFileSync(join(dir, 'go.mod'), 'module example.com/tq\n\ngo 1.27\n');
    for (const stub of ['internal/db/db.go', 'internal/deps/deps.go', 'site/src/home.css', 'site/src/style.css']) {
      mkdirSync(join(dir, stub, '..'), { recursive: true });
      writeFileSync(join(dir, stub), stub.endsWith('.go') ? 'package stub\n' + '// line\n'.repeat(1001) : '/* x */\n'.repeat(1001));
    }
    mkdirSync(join(dir, 'internal/supervisor'), { recursive: true });
    for (const sup of ['internal/supervisor/job_windows.go', 'internal/supervisor/memory_windows.go', 'internal/supervisor/tree_windows.go']) {
      writeFileSync(join(dir, sup), execFileSync('git', ['show', `HEAD:${sup}`], { encoding: 'utf8' }));
    }
    writeFileSync(join(dir, 'static_guards_test.go'), execFileSync('git', ['show', 'HEAD:static_guards_test.go'], { encoding: 'utf8' }));
    writeFileSync(join(dir, 'test_quality_guards_test.go'), readFileSync('test_quality_guards_test.go', 'utf8'));
    const cleanGo = [
      'package pkg',
      '',
      'import (',
      '\t"database/sql"',
      '\t"testing"',
      ')',
      '',
      'func TestOK(t *testing.T) {',
      '\tvar db *sql.DB',
      '\t_, err := db.Exec("SELECT 1")',
      '\t_ = err',
      '}',
      '',
    ].join('\n');
    const badGo = [
      'package pkg',
      '',
      'import (',
      '\t"database/sql"',
      '\t"testing"',
      ')',
      '',
      'func TestBad(t *testing.T) {',
      '\tvar db *sql.DB',
      '\t_, _ = db.Exec("INSERT INTO t VALUES (1)")',
      '}',
      '',
    ].join('\n');
    mkdirSync(join(dir, 'internal/pkg'), { recursive: true });
    writeFileSync(join(dir, 'internal/pkg/db_test.go'), cleanGo);
    execFileSync('git', ['init'], { cwd: dir, stdio: 'ignore' });
    execFileSync('git', ['config', 'user.email', 'test@example.com'], { cwd: dir, stdio: 'ignore' });
    execFileSync('git', ['config', 'user.name', 'Test'], { cwd: dir, stdio: 'ignore' });
    execFileSync('git', ['add', '.'], { cwd: dir, stdio: 'ignore' });
    execFileSync('git', ['commit', '-m', 'init'], { cwd: dir, stdio: 'ignore' });

    const checkScript = join(process.cwd(), 'scripts/check.mjs');
    const hookInput = JSON.stringify({ cwd: dir, tool_name: 'Write', tool_input: { file_path: join(dir, 'internal/pkg/db_test.go') } });

    const childEnv = { ...process.env, ALLOW_TEST_EDITS: '1', ARBOVEIL_CHECK_BASE: 'HEAD' };
    delete childEnv.GITHUB_ACTIONS;

    // Clean baseline passes.
    execFileSync(process.execPath, [checkScript, '--hook', 'codex'], {
      cwd: dir, input: hookInput, encoding: 'utf8', env: childEnv,
    });

    // Stage a discarded SQL Exec error while working tree stays clean.
    writeFileSync(join(dir, 'internal/pkg/db_test.go'), badGo);
    execFileSync('git', ['add', 'internal/pkg/db_test.go'], { cwd: dir, stdio: 'ignore' });
    writeFileSync(join(dir, 'internal/pkg/db_test.go'), cleanGo);

    assert.throws(() => {
      execFileSync(process.execPath, [checkScript, '--hook', 'codex'], {
        cwd: dir, input: hookInput, encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'],
        env: childEnv,
      });
    }, /Staged snapshot: TestTestQualityGuards failed/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
