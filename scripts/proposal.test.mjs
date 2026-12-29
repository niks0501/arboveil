import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, copyFileSync, cpSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';

const root = resolve(import.meta.dirname, '..');
const source = (...args) => execFileSync('git', args, { cwd: root, encoding: 'utf8' }).trim();

function checkout(t) {
  const cwd = mkdtempSync(join(tmpdir(), 'arboveil notes '));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const env = { ...process.env, ARBOVEIL_CHECK_BASE: '', GITHUB_ACTIONS: '',
    GIT_ALTERNATE_OBJECT_DIRECTORIES: source('rev-parse', '--path-format=absolute', '--git-path', 'objects') };
  const path = file => join(cwd, file);
  const git = (...args) => execFileSync('git', args, { cwd, env, encoding: 'utf8' }).trim();
  git('init', '-q', '--initial-branch=main', '--object-format=sha1');
  git('checkout', source('rev-parse', 'HEAD'), '--', 'site', 'docs', 'README.md', 'LICENSE');
  cpSync(join(root, 'scripts'), path('scripts'), { recursive: true });
  for (const file of ['site/history/pending.mjs', 'site/automation/content.mjs', 'site/automation/verify.mjs']) {
    copyFileSync(join(root, file), path(file));
  }
  function commit() {
    git('add', '-A');
    git('-c', 'user.name=Documentation tests', '-c', 'user.email=docs@example.invalid', 'commit', '-qm', 'Review documentation');
    return git('rev-parse', 'HEAD');
  }
  const base = commit();
  function note(id, paths, exemption = 'No published guide changes.') {
    const entry = JSON.parse(readFileSync(path('site/pending/guide-checks.json')));
    entry.id = id;
    entry.title = id.replaceAll('-', ' ');
    entry.paths = paths;
    entry.review.guideExemption = exemption;
    writeFileSync(path(`site/pending/${id}.json`), JSON.stringify(entry));
  }
  function reject(pattern) {
    const result = spawnSync(process.execPath, ['scripts/check.mjs'], { cwd, env, encoding: 'utf8' });
    assert.equal(result.status, 2, result.stderr);
    assert.match(result.stderr, pattern);
  }
  function accept() {
    execFileSync(process.execPath, ['scripts/proposal.mjs'], { cwd, env });
  }
  return { git, path, env, base, commit, note, reject, accept };
}

// Late edits repeatedly needed follow-up notes even when the last commit was covered.
test('final verification covers the whole branch and local edits, including both sides of a rename', t => {
  const { git, path, env, base, commit, note, reject, accept } = checkout(t);
  accept();
  git('switch', '-qc', 'guides');
  const old = 'README.md', moved = 'Project guide.md';
  renameSync(path(old), path(moved));
  commit();
  reject(/Branch: Missing new release note/);
  note('move-guide', [moved]);
  reject(/No note for README.md/);
  note('move-guide', [old, moved], '');
  reject(/Review guide impact: move-guide/);
  note('move-guide', [old, moved]);
  commit();
  rmSync(path('LICENSE'));
  reject(/No note for LICENSE/);
  note('license-review', ['LICENSE', 'Old license.md']);
  reject(/Unmatched note path: Old license.md/);
  note('license-review', ['LICENSE']);
  accept();
  copyFileSync(path(moved), path('Quick start.md'));
  reject(/No note for Quick start.md/);
  git('branch', '-D', 'main');
  reject(/Need main history/);
  env.ARBOVEIL_CHECK_BASE = base;
  note('move-guide', [old, moved, 'Quick start.md']);
  accept();
});

// Restoring the checkout after staging must not hide an uncovered path or a stale renderer.
test('a clean working file cannot mask a staged proposal and verification leaves the index intact', t => {
  const { git, path, note, reject, accept } = checkout(t);
  const client = 'site/src/client.js';
  appendFileSync(path(client), '\n');
  git('add', client);
  git('restore', '--source=HEAD', '--worktree', client);
  reject(/Staged proposal: Missing new release note/);
  note('client-format', [client], '');
  git('add', 'site/pending');
  const index = git('write-tree');
  reject(/Staged proposal: Renderer changed/);
  assert.equal(git('write-tree'), index);
  git('restore', '--staged', client, 'site/pending');
  rmSync(path('site/pending/client-format.json'));
  accept();
});

// The linter cleanup in PR 113 needed a matching erratum even though output was unchanged.
test('reviewed content uses proposed bytes, including corrections, renderer inputs and package copies', t => {
  const { git, path, note, reject, accept } = checkout(t);
  for (const [file, error] of [
    ['site/limits/register.mjs', /limits\/register.mjs: not the reviewed edition/],
    ['site/editions/v0.2.1.json', /editions\/v0.2.1.json: not the reviewed edition/],
    ['site/src/client.js', /Renderer changed/],
    ['docs/packaging/homebrew/arboveil.rb', /reviewed homebrew feed/],
    ['docs/packaging/scoop/arboveil.json', /reviewed scoop feed/],
  ]) {
    appendFileSync(path(file), '\n');
    note('format-guide', [file]);
    reject(error);
    git('restore', file);
  }
  const review = 'site/automation/review.json';
  const data = JSON.parse(readFileSync(path(review)));
  data.errata.find(e => e.path === 'limits/register.mjs').evidence = '';
  writeFileSync(path(review), JSON.stringify(data));
  note('format-guide', [review]);
  reject(/Review erratum: limits\/register.mjs/);
  git('restore', review);
  rmSync(path('site/pending/format-guide.json'));
  accept();
});
