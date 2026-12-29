import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { editions } from './editions.mjs';
import { verifyContent } from './content.mjs';
import { verifyArtwork } from './verify.mjs';
import review from './review.json' with { type: 'json' };
import backfill from './backfill.json' with { type: 'json' };
import native from './native.json' with { type: 'json' };
import { hash } from './github.mjs';

export function candidate(tag, manifest = review) {
  assert(Object.hasOwn(manifest.releases, tag), `${tag}: missing main review`);
  const { coverage, pins, guides } = editions(undefined, tag, manifest);
  assert(Object.hasOwn(pins, tag), `${tag}: missing product pin`);
  const renderer = execFileSync('git', ['--no-replace-objects', 'rev-parse', 'HEAD:site/src'], { encoding: 'utf8' }).trim();
  verifyContent(coverage.releases, manifest, renderer);
  if (guides[tag]) verifyArtwork(tag, pins[tag], manifest.releases[tag].artwork);
  return { commit: pins[tag], latestStable: coverage.latestStable };
}

export function proposedLocks(manifest = review) {
  return Object.keys(manifest.releases).filter((tag) =>
    !['v0.1.0', 'v0.2.0'].includes(tag) && !manifest.releases[tag].publishedAt,
  );
}

if (import.meta.main) {
  const [tag, phase] = process.argv.slice(2);
  const { commit } = candidate(tag);
  console.log(`${tag}: checked ${commit} against the reviewed edition`);
  if (phase) {
    assert(['review', 'confirm'].includes(phase));
    const head = execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
    // The release pin alone cannot detect edited checklists, native evidence or a replacement erratum between jobs.
    const stamp = hash(JSON.stringify({ tag, commit, review, backfill, native }));
    if (phase === 'confirm') assert.equal(stamp, process.env.REVIEWED, `${tag}: evidence changed since build`);
    appendFileSync(process.env.GITHUB_OUTPUT, `head=${head}\nstamp=${stamp}\n`);
  }
}
