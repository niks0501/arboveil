import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import evidence from './native.json' with { type: 'json' };
import review from './review.json' with { type: 'json' };
import { pins } from '../catalog/index.mjs';

const cwd = fileURLToPath(new URL('../../', import.meta.url));
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], { cwd, encoding: 'utf8' }).trim();

export function bundledGuide(sha) {
  assert.match(sha, /^[a-f0-9]{40}$/);
  const source = git('cat-file', 'blob', `${sha}:internal/onboarding/skill.go`);
  const guide = source.match(/^\s*guideVersion\s*=\s*"(\d+)"/m)?.[1];
  assert(guide, 'Missing bundled guide version');
  const file = git('cat-file', 'blob', `${sha}:internal/onboarding/SKILL.md`);
  assert.equal(file.match(/<!-- managed by arboveil skill v(\d+) -->/)?.[1], guide, 'Stale guide marker');
  return guide;
}

// A release may precede its feed update, and a feed update may precede the first successful probe.
export function nativePair(manifest = review, { feeds } = evidence) {
  const tag = manifest.channels.version;
  const tags = Object.keys(manifest.releases);
  const index = tags.indexOf(tag);
  assert(index > 0, `${tag}: missing reviewed release position`);
  const prior = tags.slice(0, index).findLast((version) => feeds[version]?.run);
  assert(prior && feeds[tag], `${tag}: missing reviewed native feed pair`);
  const pin = (version) => {
    const release = manifest.releases[version];
    assert.match(version, /^v\d+\.\d+\.\d+$/);
    assert.match(release.sums, /^[a-f0-9]{64}$/, `${version}: review published checksums`);
    const sha = release.sha ?? pins[version];
    assert.equal(git('rev-parse', '--verify', `refs/tags/${version}^{commit}`), sha, `${version}: stale native pin`);
    const { scoop, brew } = feeds[version];
    for (const ref of [scoop, brew]) assert.match(ref, /^[a-f0-9]{40}$/, `${version}: review feed commit`);
    return { version: version.slice(1), scoop, brew, guide: bundledGuide(sha) };
  };
  const previous = pin(prior);
  const current = pin(tag);
  for (const key of ['scoop', 'brew']) assert.notEqual(previous[key], current[key], `Stale ${key} feed commit`);
  if (feeds[tag].run) assert.equal(feeds[tag].from, prior, `${tag}: wrong verified upgrade source`);
  return { previous, current };
}

export function checkInstallClaims(version, date, claims, results = evidence) {
  for (const { channel, checked, platforms, from, run } of claims) {
    assert(date && checked >= date && checked <= new Date().toISOString().slice(0, 10), `${version}: installation date`);
    const npm = channel === 'npm';
    assert(npm || ['fresh', 'upgrade'].includes(channel), `Unknown installation check: ${channel}`);
    const result = (npm ? results.npm : results.feeds)[version];
    assert(result && checked === result.checked, `${version}: missing dated ${channel} result`);
    if (!npm) assert(Number.isSafeInteger(run) && run === result.run, `${version}: missing native run`);
    assert.equal(from, channel === 'upgrade' ? result.from : undefined, `${version}: upgrade source`);
    assert(Array.isArray(platforms) && platforms.length, `${version}: missing installation scope`);
    for (const platform of platforms) {
      assert(result[npm ? 'installed' : channel]?.includes(platform), `${version}: unverified ${channel} on ${platform}`);
    }
  }
}
