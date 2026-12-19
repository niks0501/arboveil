import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import semver from 'semver';
import { releases } from './index.mjs';
import sources from './sources.json' with { type: 'json' };
import { readHistory } from './git.mjs';

export const categories = new Set(['Added', 'Changed', 'Fixed', 'Breaking', 'Removed', 'Deprecated',
  'Security', 'Performance', 'Documentation', 'Testing', 'Packaging', 'Maintenance']);
export const guides = new Set(['', 'reference/', 'agents/', 'install/', 'guides/', 'troubleshooting/', 'limits/']);
const repo = 'https://github.com/niks0501/arboveil';

function unique(items, label) {
  assert(Array.isArray(items), `${label}: expected a list`);
  const seen = new Set();
  for (const item of items) {
    assert(!seen.has(item), `${label}: duplicate ${item}`);
    seen.add(item);
  }
  return seen;
}

function match(actual, expected, label) {
  const found = unique(actual, label);
  for (const item of expected) assert(found.has(item), `${label}: missing ${item}`);
  for (const item of found) assert(expected.includes(item), `${label}: unmatched ${item}`);
}

function checkGitHub({ releases, pulls }, inventory, evidence) {
  const published = releases.filter(r => !r.draft);
  match(published.map(r => r.tag_name), inventory.map(s => s.version), 'published releases');
  const merged = pulls.filter(p => p.merged_at);
  unique(merged.map(p => p.number), 'GitHub pulls');
  for (const { version, prerelease, publishedAt, previous, notes, commits } of inventory) {
    const release = published.find(r => r.tag_name === version);
    assert.equal(release.prerelease, prerelease, `${version}: GitHub prerelease`);
    assert.equal(release.published_at, publishedAt, `${version}: GitHub publication date`);
    const links = [...release.body.matchAll(/https:\/\/github\.com\/niks0501\/arboveil\/pull\/(\d+)\b/g)];
    match(links.map(m => Number(m[1])), notes, `${version}: published note links`);
    const range = previous ? `compare/${previous}...${version}` : `commits/${version}`;
    const comparisons = release.body.match(/https:\/\/github\.com\/niks0501\/arboveil\/(?:compare|commits)\/[^\s)]+/g);
    assert.deepEqual(comparisons, [`${repo}/${range}`], `${version}: GitHub comparison mismatch`);
    const shas = new Set(evidence.find(e => e.version === version).commits.map(c => c.sha));
    const inRange = merged.filter(p => shas.has(p.merge_commit_sha));
    match(inRange.map(p => p.number), notes, `${version}: merged GitHub PRs`);
    for (const pr of inRange) {
      assert.equal(commits.find(c => c.pr === pr.number)?.sha, pr.merge_commit_sha,
        `${version}: PR ${pr.number} merge SHA`);
    }
  }
}

function checkRelease(release, source, evidence) {
  const { version, entries, summary, upgrade, date } = release;
  for (const key of ['previous', 'sha', 'prerelease', 'version']) {
    assert.equal(source[key], evidence[key], `${version}: incorrect ${key} in sources`);
    assert.equal(release[key], evidence[key], `${version}: incorrect ${key} in notes`);
  }
  assert.equal(date, evidence.publishedAt.slice(0, 10), `${version}: publication date`);
  assert(summary?.trim() && upgrade?.trim(), `${version}: missing summary or upgrade advice`);
  assert(entries.length && evidence.commits.length, `${version}: empty history`);
  unique(entries.map(e => e.id), `${version}: entries`);
  unique(entries.map(e => e.title), `${version}: titles`);
  const { notes } = source;
  unique(notes, `${version}: GitHub notes`);
  assert(notes.every(n => Number.isSafeInteger(n) && n > 0), `${version}: invalid PR number`);
  match(source.commits.map(c => c.sha), evidence.commits.map(c => c.sha), `${version}: commit range`);
  match(source.commits.map(c => c.pr).filter(pr => pr !== null), notes, `${version}: GitHub notes`);

  const claims = new Map(entries.map(({ id }) => [id, { commits: [], prs: new Set() }]));
  const commits = evidence.commits.map(({ sha, parents, files }) => {
    const { pr, changes } = source.commits.find(c => c.sha === sha);
    const label = `${version} ${sha}${pr ? ` PR ${pr}` : ''}`;
    const ids = changes.map(c => c.id);
    assert(ids.length, `${label}: no changes reviewed`);
    unique(ids, label);
    const mapped = files.map(file => ({ ...file, entries: [] }));
    for (const { id, paths } of changes) {
      const claim = claims.get(id);
      assert(claim, `${label}: missing entry ${id}`);
      claim.commits.push(sha);
      if (pr !== null) claim.prs.add(pr);
      if (paths === undefined) {
        assert.equal(ids.length, 1, `${label}: split change ${id} needs paths`);
        for (const file of mapped) file.entries.push(id);
      } else {
        assert(paths.length, `${label}: no paths for ${id}`);
        for (const path of unique(paths, `${label} ${id}`)) {
          const hits = mapped.filter(f => path.endsWith('/') ? f.path.startsWith(path) : f.path === path);
          assert(hits.length, `${label}: ${id} claims unchanged path ${path}`);
          for (const file of hits) {
            assert(!file.entries.includes(id), `${label}: duplicate path claim ${file.path} for ${id}`);
            file.entries.push(id);
          }
        }
      }
    }
    for (const file of mapped) assert(file.entries.length, `${label}: unreviewed ${file.path}`);
    return { sha, parents, pr, entries: ids, files: mapped };
  });

  const checked = entries.map(({ id, category, title, impact, example, guide, commits, prs }) => {
    const label = `${version} ${id}`;
    assert.match(id, /^[a-z0-9]+(?:-[a-z0-9]+)*$/);
    assert(categories.has(category), `${label}: unknown category`);
    assert(title?.trim() && impact?.trim() && example?.trim(), `${label}: incomplete entry`);
    assert(guides.has(guide), `${label}: unknown guide`);
    const claim = claims.get(id);
    assert(claim.commits.length, `${label}: no reviewed source`);
    match(commits, claim.commits, `${label}: commits`);
    match(prs, [...claim.prs], `${label}: PRs`);
    return { id, category, commits, prs };
  });
  const pulls = notes.map(number => ({ number, sha: commits.find(c => c.pr === number).sha,
    entries: checked.filter(e => e.prs.includes(number)).map(e => e.id) }));
  const files = evidence.files.map(file => {
    const changes = commits.flatMap(c => c.files.filter(f => f.path === file.path));
    assert(changes.length, `${version}: unmatched net change ${file.path}`);
    return { ...file, entries: [...new Set(changes.flatMap(f => f.entries))] };
  });
  const schemas = files.filter(f => /^docs\/schemas\/[^/]+\.schema\.json$/.test(f.path));
  return { version, date, previous: release.previous, sha: release.sha, prerelease: release.prerelease,
    entries: checked, commits, pulls, files, schemas };
}

export function reconcile(notes, inventory, evidence, github) {
  const versions = inventory.map(s => s.version);
  unique(versions, 'release inventory');
  match(notes.map(r => r.version), versions, 'reviewed releases');
  match(evidence.map(e => e.version), versions, 'Git evidence');
  const sorted = inventory.toSorted((a, b) => b.publishedAt.localeCompare(a.publishedAt)
    || semver.rcompare(a.version, b.version));
  assert.deepEqual(notes.map(r => r.version), sorted.map(s => s.version), 'expected newest publication first');
  if (github !== undefined) checkGitHub(github, inventory, evidence);
  const reports = notes.map(r => checkRelease(r, inventory.find(s => s.version === r.version),
    evidence.find(e => e.version === r.version)));
  const stable = reports.filter(r => !r.prerelease).sort((a, b) => semver.rcompare(a.version, b.version));
  return { latestStable: stable[0]?.version ?? null, releases: reports };
}

export function checkHistory({ github, cwd } = {}) {
  return reconcile(releases, sources, readHistory(sources, cwd), github);
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    assert(args.length <= 1, 'usage: node history/check.mjs [github.json]');
    const github = args.length ? JSON.parse(readFileSync(args[0], 'utf8')) : undefined;
    console.log(JSON.stringify(checkHistory({ github }), null, 2));
  } catch (error) {
    console.error(`Release coverage failed: ${error.message}`);
    process.exitCode = 1;
  }
}
