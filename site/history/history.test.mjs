import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { releases, attachSources } from './index.mjs';
import { readHistory } from './git.mjs';
import { reconcile } from './check.mjs';
import sources from './sources.json' with { type: 'json' };

const evidence = readHistory(sources);
const report = reconcile(releases, sources, evidence);

test('the initial direct commit and split PRs reconcile in both directions', () => {
  const initial = report.releases[1];
  assert.equal(initial.previous, null);
  assert.equal(initial.entries.length, 50);
  assert.equal(initial.commits.length, 14);
  assert.equal(initial.pulls.length, 13);
  const root = initial.commits.find(c => !c.parents.length);
  assert.equal(root.pr, null);
  assert.deepEqual(root.entries, ['project-scope']);
  assert.equal(initial.files.length, 137);
  assert.equal(initial.schemas.length, 24);
  const db = initial.pulls.find(p => p.number === 10);
  assert.deepEqual(db.entries, ['macos-tests', 'database-tests', 'postgres-sessions']);
  for (const id of db.entries) {
    const entry = initial.entries.find(e => e.id === id);
    assert.deepEqual(entry.prs, [10]);
    assert.deepEqual(entry.commits, [db.sha]);
  }
  assert(initial.files.find(f => f.path === 'internal/db/db.go').entries.includes('postgres-sessions'));
});

test('real stable range includes maintenance, net schema edits and reproducible entry IDs', () => {
  const current = report.releases[0];
  assert.equal(report.latestStable, 'v0.2.0');
  assert.equal(current.previous, 'v0.1.0');
  assert.equal(current.commits.length, 13);
  assert.equal(current.pulls.length, 13);
  assert.equal(current.files.length, 64);
  assert.deepEqual(Object.fromEntries(Object.entries(Object.groupBy(current.entries, e => e.category))
    .map(([category, entries]) => [category, entries.length])), { Added: 4, Fixed: 8, Maintenance: 1 });
  assert.equal(current.schemas.filter(f => f.status === 'A').length, 2);
  assert.equal(current.schemas.filter(f => f.status === 'M').length, 8);
  assert.deepEqual(current.schemas.find(f => f.path.endsWith('/up.schema.json')).entries, ['recovery']);
  assert.deepEqual(reconcile(releases, sources, evidence), report);
});

function rejects(edit, pattern) {
  const [notes, inventory, git] = structuredClone([releases, sources, evidence]);
  edit(notes, inventory, git);
  assert.throws(() => reconcile(notes, inventory, git), pattern);
}

test('neither maintenance nor one part of a split change can disappear', () => {
  rejects(([r]) => { r.entries = r.entries.filter(e => e.category !== 'Maintenance'); },
    /PR 16: missing entry actions-node-24/);
  rejects(([, r]) => { r.entries = r.entries.filter(e => e.id !== 'postgres-sessions'); },
    /PR 10: missing entry postgres-sessions/);
  rejects(([, r]) => { r.entries.shift(); }, /missing entry project-scope/);
  rejects(notes => notes.pop(), /missing v0.1.0/);
});

test('the post-tag npm fix cannot enter v0.2.0, even with a matching note', () => {
  const later = 'c0f871eece70ca94db1d73c461bd11fc38d8182c';
  rejects(([r]) => r.entries[0].commits.push(later), /unmatched c0f871e/);
  rejects(([r]) => r.entries[0].prs.push(27), /unmatched 27/);
  rejects(([r], [s]) => {
    s.notes.push(27);
    s.commits.push({ sha: later, pr: 27, changes: [{ id: 'npm-fix' }] });
    r.entries.push({ ...r.entries[0], id: 'npm-fix', title: 'Later npm fix', commits: [later], prs: [27] });
  }, /commit range: unmatched c0f871e/);
});

test('duplicate claims, wrong versions, missing examples and unsafe guide paths fail', () => {
  rejects(([r]) => r.entries.push(r.entries[0]), /duplicate agent-skills/);
  rejects((_, [s]) => s.commits[0].changes.push(s.commits[0].changes[0]), /duplicate publish-context/);
  rejects(([r]) => { r.previous = null; }, /incorrect previous/);
  rejects(([r]) => { r.date = '2026-12-01'; }, /publication date/);
  rejects(([r]) => { r.entries[0].example = ' '; }, /incomplete entry/);
  rejects(([r]) => { r.entries[0].guide = '../'; }, /unknown guide/);
  rejects(([r]) => { r.entries[0].category = 'Other'; }, /unknown category/);
  rejects((_, [s]) => s.notes.pop(), /GitHub notes: unmatched 26/);
  rejects((_, [s]) => s.notes.push(27), /GitHub notes: missing 27/);
});

test('split changes cannot leave actual paths uncovered or claim absent files', () => {
  rejects((_, [, s]) => { s.commits.at(-1).changes[1].paths.pop(); }, /unreviewed internal\/db\/postgres_test.go/);
  rejects((_, [, s]) => { s.commits.at(-1).changes[2].paths.push('wrong.go'); }, /unchanged path wrong.go/);
  rejects((_, [, s]) => { delete s.commits.at(-1).changes[2].paths; }, /needs paths/);
  rejects((_, __, [git]) => git.files.push({ path: 'extra.schema.json', status: 'A' }), /unmatched net change/);
});

test('published links and merged PR anchors are independent checks, not PR title matches', () => {
  const repo = 'https://github.com/niks0501/arboveil';
  const github = {
    releases: sources.map(s => ({ tag_name: s.version, published_at: s.publishedAt, prerelease: false,
      draft: false, body: s.notes.map(n => `${repo}/pull/${n}`).join('\n') + '\n' + repo +
        (s.previous ? `/compare/${s.previous}...${s.version}` : `/commits/${s.version}`) })),
    pulls: sources.flatMap(s => s.commits.filter(c => c.pr).map(c => ({
      number: c.pr, merge_commit_sha: c.sha, merged_at: s.publishedAt
    })))
  };
  github.releases.push({ tag_name: 'v3.0.0', draft: true });
  const check = () => reconcile(releases, sources, evidence, github);
  assert.deepEqual(check(), report);
  const published = github.releases[0];
  published.draft = true;
  assert.throws(check, /published releases: missing v0.2.0/);
  published.draft = false;
  const original = published.body;
  published.body = original.replace('v0.1.0...', 'v0.0.1...');
  assert.throws(check, /comparison mismatch/);
  published.body = original;
  const [a, b] = github.pulls;
  [a.merge_commit_sha, b.merge_commit_sha] = [b.merge_commit_sha, a.merge_commit_sha];
  assert.throws(check, /merge SHA/);
  github.releases[0].body = github.releases[0].body.replace('/pull/16', '/pull/27');
  assert.throws(check, /published note links: missing 16/);
});

test('full DAG retains side commits, merges once, reverts, prereleases and a branch backport', t => {
  const cwd = mkdtempSync(join(tmpdir(), 'history-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (args, input = '') => execFileSync('git', args, { cwd, input, encoding: 'utf8' }).trim();
  git(['init', '--bare', '--quiet']);
  function commit(text, ...parents) {
    const blob = git(['hash-object', '-w', '--stdin'], text);
    const tree = git(['mktree'], `100644 blob ${blob}\tguide.txt\n`);
    return git(['commit-tree', tree, '-m', `change ${sequence++}`, ...parents.flatMap(p => ['-p', p])]);
  }
  let sequence = 0;
  const root = commit('original');
  const side = commit('feature', root);
  const main = commit('independent', root);
  const merge = commit('combined', main, side);
  const revert = commit('original', merge);
  const patch = commit('feature', root);
  const candidate = commit('future', revert);
  const claim = (sha, id, pr = null) => ({ sha, pr, changes: [{ id }] });
  function tag(version, day, previous, commits) {
    const sha = commits.at(-1).sha;
    git(['update-ref', `refs/tags/${version}`, sha]);
    return { version, previous, sha, prerelease: version.includes('-'), commits,
      notes: commits.map(c => c.pr).filter(Boolean), publishedAt: `2026-01-0${day}T00:00:00Z` };
  }
  const inventory = [
    tag('v2.0.0-rc.1', 5, 'v1.1.0', [claim(candidate, 'next')]),
    tag('v1.0.1', 4, 'v1.0.0', [claim(patch, 'backport', 3)]),
    tag('v1.1.0', 3, 'v1.0.0', [claim(side, 'feature'), claim(main, 'base-work'),
      claim(merge, 'feature', 1), claim(revert, 'reversal', 2)]),
    tag('v1.1.0-rc.1', 2, 'v1.0.0', [claim(side, 'feature'), claim(main, 'base-work'), claim(merge, 'feature', 1)]),
    tag('v1.0.0', 1, null, [claim(root, 'first')])
  ];
  const history = readHistory(inventory, cwd);
  const notes = attachSources(inventory.map(({ version, publishedAt, commits }) => ({
    version, date: publishedAt.slice(0, 10), summary: 'Fixture', upgrade: 'None',
    entries: [...new Set(commits.map(c => c.changes[0].id))].map(id => ({
      id, title: id, impact: 'Fixture change', example: 'Example', guide: '', category: 'Changed'
    }))
  })), inventory);
  const result = reconcile(notes, inventory, history);
  assert.equal(result.latestStable, 'v1.1.0');
  const stable = result.releases[2];
  assert.equal(stable.previous, 'v1.0.0');
  assert.equal(stable.files.length, 0);
  assert.equal(stable.commits.length, 4);
  assert.equal(stable.entries.length, 3);
  assert.deepEqual(new Set(stable.entries.find(e => e.id === 'feature').commits), new Set([side, merge]));
  assert.equal(result.releases[1].previous, 'v1.0.0');
  const missing = structuredClone(inventory);
  missing[2].commits.shift();
  assert.throws(() => reconcile(notes, missing, history), /commit range: missing/);
  assert.throws(() => readHistory([{ ...inventory[0], prerelease: false }], cwd), /prerelease flag/);
  assert.throws(() => readHistory([{ ...inventory[0], version: 'main' }], cwd), /invalid release tag/);
  git(['update-ref', 'refs/tags/v2.0.0-rc.1', root]);
  assert.throws(() => readHistory(inventory, cwd), /moved tag/);
});
