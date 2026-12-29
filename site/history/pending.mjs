import { execFileSync } from 'node:child_process';
import assert from 'node:assert/strict';

export const categories = new Set(['Added', 'Changed', 'Fixed', 'Breaking', 'Removed', 'Deprecated',
  'Security', 'Performance', 'Documentation', 'Testing', 'Packaging', 'Maintenance']);
export const guides = new Set(['', 'reference/', 'agents/', 'install/', 'guides/', 'troubleshooting/', 'limits/']);

// A pull request has no merge SHA yet. Bind notes to paths in the proposed
// tree, then to actual commits in the release inventory after integration.
export function pending(base, head, git) {
  const files = filter => git('diff', '--no-relative', '--no-renames', '--name-only', '-z',
    `--diff-filter=${filter}`, base, head, '--').toString().split('\0').filter(Boolean);
  const added = files('A').filter(path => path.startsWith('site/pending/'));
  assert(added.length, 'Missing new release note. A guide exemption never excuses a note.');
  const changes = files('ACDMRT').filter(path => !added.includes(path));
  const json = path => JSON.parse(git('cat-file', 'blob', `${head}:${path}`));
  const ids = new Set(['v0.1.0', 'v0.2.0'].flatMap(version =>
    json(`site/history/${version}.json`).entries.map(entry => entry.id)));
  const titles = new Set();
  const covered = new Set();
  const report = [];
  for (const path of added) {
    const entry = json(path);
    const { id, category, title, impact, example, guide, review, paths } = entry;
    assert.match(id, /^[a-z0-9]+(?:-[a-z0-9]+)*$/, `Invalid note ID: ${path}`);
    assert.equal(path, `site/pending/${id}.json`);
    assert(!ids.has(id), `Duplicate note ${id}`);
    ids.add(id);
    assert(!titles.has(title), `Duplicate change: ${title}`);
    titles.add(title);
    assert(categories.has(category) && guides.has(guide), `Invalid category or guide: ${id}`);
    for (const field of [title, impact, example, review?.limits]) assert(field?.trim(), `Incomplete note: ${id}`);
    assert(Array.isArray(paths) && paths.length && new Set(paths).size === paths.length, `Missing or duplicate paths: ${id}`);
    const matches = new Set();
    for (const selector of paths) {
      const hits = changes.filter(file => selector.endsWith('/') ? file.startsWith(selector) : file === selector);
      assert(hits.length, `Unmatched note path: ${selector}`);
      for (const file of hits) {
        assert(!matches.has(file), `Duplicate claim: ${id} ${file}`);
        matches.add(file);
        covered.add(file);
      }
    }
    assert(review.guideExemption?.trim() || [...matches].some(file => file.startsWith('site/src/')), `Review guide impact: ${id}`);
    report.push({ id, category, title, impact, example, guide, review, files: [...matches] });
  }
  for (const file of changes) assert(covered.has(file), `No note for ${file}`);
  return report;
}

if (import.meta.main) {
  const [base, head = 'HEAD'] = process.argv.slice(2);
  assert.match(base ?? '', /^[a-f0-9]{40}$/, 'Pass the full comparison base SHA');
  assert.match(head, /^(HEAD|[a-f0-9]{40})$/);
  const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args]);
  const start = git('merge-base', base, head).toString().trim();
  console.log(JSON.stringify(pending(start, head, git), null, 2));
}
