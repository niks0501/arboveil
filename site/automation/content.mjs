import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { hash } from './github.mjs';

const git = (...args) =>
  execFileSync('git', ['--no-replace-objects', ...args], { encoding: 'utf8' }).trimEnd();

export function verifyContent(releases, review, renderer, readBlob) {
  // The original tags predate the renderer. Later editions must use their own tagged inputs.
  const expected = new Map();
  for (const { version, sha } of releases) {
    if (['v0.1.0', 'v0.2.0'].includes(version)) expected.set('history/' + version + '.json', review.baseline);
    else expected.set('editions/' + version + '.json', sha);
  }
  for (const path of [
    'history/index.mjs',
    'history/sources.json',
    'examples',
    'catalog/commands.mjs',
    'catalog/index.mjs',
    'catalog/settings.mjs',
    'limits/register.mjs',
    'limits/index.mjs',
  ]) {
    if (path !== 'examples') expected.set(path, review.baseline);
    else
      for (const file of ['index.mjs', 'sample.mjs', 'lab.json', 'examples.json'])
        expected.set('examples/' + file, review.baseline);
  }
  assert.equal(renderer, review.renderer, 'Renderer changed: review all editions before promotion');
  const corrections = new Map();
  for (const { version, path, reason, evidence, blob } of review.errata) {
    assert(
      expected.has(path) && !corrections.has(path) && reason?.trim() && evidence?.trim() && /^[a-f0-9]{40}$/.test(blob),
      `Review erratum: ${path}`,
    );
    const match = path.match(/^.*(v[0-9][^/]+)[.]json$/);
    assert.equal(version, match?.[1] ?? 'v0.2.0', `Wrong erratum edition: ${path}`);
    corrections.set(path, blob);
  }
  for (const [path, source] of expected) {
    // Publication reads uncorrected editions directly from the product commit.
    if (!readBlob && path.startsWith('editions/') && !corrections.has(path)) continue;
    verifyFile(path, source, corrections.get(path), readBlob);
  }
}

export function verifyFile(path, source, correction, readBlob) {
  if (!correction) assert.match(source, /^[a-f0-9]{40}$/, `Missing source pin for ${path}`);
  const wanted = correction ?? git('rev-parse', '--verify', `${source}:site/${path}`);
  assert.equal(
    readBlob ? readBlob(path) : git('hash-object', `--path=${path}`, path),
    wanted,
    `${path}: not the reviewed edition; record a sourced erratum`,
  );
}

export function verifyFeeds(review, { scoop, homebrew }) {
  const hashes = { scoop: hash(scoop), homebrew: hash(homebrew) };
  for (const [name, digest] of Object.entries(hashes)) {
    assert.equal(digest, review.channels[name], `Channel drift: differs from the reviewed ${name} feed`);
  }
  return hashes;
}
