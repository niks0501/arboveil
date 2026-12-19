import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import semver from 'semver';
import { attachSources, releases as original } from '../history/index.mjs';
import sources from '../history/sources.json' with { type: 'json' };
import { reconcile } from '../history/check.mjs';
import { readHistory } from '../history/git.mjs';
import { checkCatalog } from '../catalog/check.mjs';
import { readRelease } from '../catalog/source.mjs';
import * as catalog from '../catalog/index.mjs';
import * as samples from '../examples/index.mjs';
import { checkExamples } from '../examples/check.mjs';
import { limits, reviews, fixes, hostChecks } from '../limits/index.mjs';
import { validateLimits } from '../limits/check.mjs';
import review from './review.json' with { type: 'json' };
import backfill from './backfill.json' with { type: 'json' };

const git = (...args) =>
  execFileSync('git', ['--no-replace-objects', ...args], { encoding: 'utf8', maxBuffer: 16 * 1024 * 1024 });
export const baseline = 'v0.2.0';

// A reviewed main-side map binds the final commit and PR numbers, which cannot be
// known by the commit itself. Only JSON crosses the tag boundary, never modules.
function readEdition(version, sha) {
  assert(semver.valid(version) && version === `v${semver.valid(version)}` && /^[0-9a-f]{40}$/.test(sha));
  assert.equal(
    git('rev-parse', '--verify', `refs/tags/${version}^{commit}`).trim(),
    sha,
    `${version}: moved tag`,
  );
  const path = `editions/${version}.json`;
  const correction = review.errata.find((e) => e.version === version && e.path === path);
  const data = correction ? readFileSync(path, 'utf8') : git('show', `${sha}:site/${path}`);
  const edition = JSON.parse(data, (_, v) =>
    typeof v === 'string' ? v.replaceAll('$RELEASE_COMMIT', sha) : v,
  );
  assert.equal(edition.release.tag, version);
  assert.equal(edition.release.commit, sha);
  return edition;
}

function checkPending(report, notes) {
  for (const commit of report.commits) {
    const added = commit.files.filter((f) => f.status === 'A' && f.path.startsWith('site/pending/'));
    const notesForCommit = added.map((file) => {
      const pending = JSON.parse(git('show', `${commit.sha}:${file.path}`));
      assert.equal(file.path, `site/pending/${pending.id}.json`, `${commit.sha}: wrong pending note path`);
      assert(pending.review?.limits?.trim(), `${commit.sha}: missing limits review`);
      return pending;
    });
    for (const pending of [...notesForCommit, ...(backfill[commit.sha] ?? [])]) {
      const label = `${report.version} ${commit.sha} ${pending.id}`;
      assert(commit.entries.includes(pending.id), `${label}: missing integrated change ${pending.id}`);
      const entry = notes.entries.find((e) => e.id === pending.id);
      for (const field of ['title', 'category', 'impact', 'example', 'guide'])
        assert.equal(entry[field], pending[field], `${label}: ${field} differs from reviewed note`);
      assert(pending.paths?.length, `${label}: missing path review`);
      for (const selector of pending.paths) {
        const files = commit.files.filter((f) =>
          selector.endsWith('/') ? f.path.startsWith(selector) : f.path === selector,
        );
        assert(
          files.length && files.every((f) => f.entries.includes(pending.id)),
          `${label}: reconcile ${selector}`,
        );
      }
    }
  }
}

export function editions(github) {
  const inventory = [...sources];
  const releases = [...original];
  const guides = { [baseline]: { ...catalog, ...samples, hostChecks } };
  const rows = [...limits],
    mappings = [...reviews],
    resolutions = [...fixes];
  const required = [...reviews];
  const snapshots = { ...catalog.pins };
  const predecessors = {};
  for (const [version, lock] of Object.entries(review.releases)) {
    if (Object.hasOwn(catalog.pins, version)) continue;
    const published = github?.releases.find((r) => !r.draft && r.tag_name === version);
    if (!published && !lock.publishedAt) continue;
    const { sha, commits, previous } = lock;
    const edition = readEdition(version, sha);
    const publishedAt = lock.publishedAt ?? published.published_at;
    const notes = commits.map((c) => c.pr).filter((n) => n !== null);
    inventory.push({
      version,
      sha,
      commits,
      previous,
      notes,
      publishedAt,
      prerelease: !!semver.prerelease(version),
    });
    const [release] = attachSources(
      [{ ...edition.notes, version, date: publishedAt.slice(0, 10) }],
      inventory,
    );
    releases.push(release);
    snapshots[version] = sha;
    predecessors[version] = previous;
    rows.push(...edition.limits);
    mappings.push(...edition.reviews);
    resolutions.push(...edition.fixes);
    for (const kind of ['feature', 'flag']) {
      assert(lock[kind]?.length, `${version}: missing independent ${kind} checklist`);
      required.push(...lock[kind].map((name) => ({ kind, name, version })));
    }
    guides[version] = edition;
  }
  const dates = new Map(inventory.map((r) => [r.version, r.publishedAt]));
  releases.sort(
    (a, b) =>
      dates.get(b.version).localeCompare(dates.get(a.version)) || semver.rcompare(a.version, b.version),
  );
  const coverage = reconcile(releases, inventory, readHistory(inventory), github);
  for (const r of coverage.releases) {
    const data = guides[r.version];
    if (!data) continue;
    const { sha, version, previous } = r;
    checkPending(
      r,
      releases.find((n) => n.version === version),
    );
    const contracts = checkCatalog(data, readRelease(previous, snapshots), readRelease(version, snapshots));
    const examples = checkExamples(data.examples, data.lab, data.release);
    console.log(version, contracts, examples);
    r.contracts = contracts;
    r.examples = examples;
    if (version !== baseline) {
      assert(
        data.sample?.steps?.length && data.provenance?.examples?.trim() && data.comparison?.trim(),
        `${version}: missing guide, comparison or capture provenance`,
      );
      assert.equal(
        git('rev-parse', `${sha}:site/src`).trim(),
        review.releases[version].renderer,
        `${version}: review guide differences from tag`,
      );
      for (const prior of rows.filter((row) => row.version === previous)) {
        const carried = rows.some((row) => row.version === version && row.key === prior.key);
        const reviewed = data.retired?.[prior.key]?.trim();
        assert(carried || reviewed, `${version}: review previous limit ${prior.key}`);
      }
    }
  }
  coverage.limits = validateLimits({
    rows,
    mappings,
    resolutions,
    snapshots,
    predecessors,
    expectedReviews: required,
    versions: releases.map((r) => r.version),
  });
  console.log(coverage.limits);
  return { coverage, releases, guides, limits: rows, reviews: mappings, fixes: resolutions, pins: snapshots };
}
