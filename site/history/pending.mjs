import { execFileSync } from 'node:child_process';
import assert from 'node:assert/strict';
import { releases } from './index.mjs';
import { categories, guides } from './check.mjs';

// A pull request has no merge SHA yet. Review paths now, then bind its entries to
// the actual commit(s) in the release inventory after integration.
const [base, head = 'HEAD'] = process.argv.slice(2);
assert.match(base ?? '', /^[a-f0-9]{40}$/, 'Pass the full comparison base SHA');
assert.match(head, /^(HEAD|[a-f0-9]{40})$/);
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], { encoding: 'utf8' });
const range = `${base}...${head}`;
const files = (filter) => git('diff', '--no-renames', '--name-only', '-z', `--diff-filter=${filter}`, range, '--').split('\0').filter(Boolean);
const added = files('A').filter(path => /^site\/pending\/[a-z0-9-]+\.json$/.test(path));
assert(added.length, 'Missing new release note. A guide exemption never excuses a note.');
const changes = files('ACDMRT').filter(path => !added.includes(path));
const ids = new Set(releases.flatMap(r => r.entries.map(e => e.id)));
const titles = new Set();
const covered = new Set();
const report = [];
for (const path of added) {
  const entry = JSON.parse(git('show', `${head}:${path}`));
  const { id, category, title, impact, example, guide, review, paths } = entry;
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
console.log(JSON.stringify(report, null, 2));
