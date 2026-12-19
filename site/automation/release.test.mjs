import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { validateLimits } from '../limits/check.mjs';
import { pins } from '../limits/index.mjs';
import { verifyArtwork, verifyFile } from './verify.mjs';
import review from './review.json' with { type: 'json' };

// Docs-only recovery must not require a new tag to supply a missing edition.
test('a reviewed correction can supply a file absent at the product pin', () => {
  const path = 'history/v0.2.0.json';
  const blob = execFileSync('git', ['rev-parse', `${review.baseline}:site/${path}`], {
    encoding: 'utf8',
  }).trim();
  verifyFile(path, pins['v0.2.0'], blob);
  assert.throws(() => verifyFile(path, pins['v0.2.0'], review.renderer), /not the reviewed edition/);
});

// A release with zero first fixes must be distinguishable from a missing review.
test('every release needs an independent list of first fixes', () => {
  const locks = structuredClone(review.releases);
  delete locks['v0.1.0'].fix;
  assert.throws(() => validateLimits({ locks }), /v0\.1\.0: missing independent fix checklist/);
});

// The release workflow must label candidates so the docs default stays stable.
test('the actual publish shell labels a candidate but not a stable release', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-label-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, 'dist'));
  const line = readFileSync('SHA256SUMS', 'utf8').split(/\r?\n/)[0];
  writeFileSync(join(cwd, 'dist', line.split(/ +/)[1] + '.sha256'), line + '\n');
  const workflow = readFileSync('../.github/workflows/release.yml', 'utf8').replaceAll('\r\n', '\n');
  const block = workflow.split('name: Create checksums and release\n')[1].split('run: |\n')[1];
  const script = block.split(/\n(?=\S| {1,9}\S)/)[0];
  const record = `gh() { if [[ "$2" == view ]]; then return 1; fi; printf '%s\n' "$@"; }`;
  for (const [tag, candidate] of [
    ['v0.2.0', false],
    ['v1.1.0-rc.1', true],
  ]) {
    const args = execFileSync('bash', ['-c', `${record}\n${script}`], {
      cwd,
      env: { PATH: process.env.PATH, TAG: tag, SystemRoot: process.env.SystemRoot },
      encoding: 'utf8',
    })
      .trim()
      .split(/\r?\n/);
    assert.deepEqual(args.slice(0, 5), ['release', 'create', tag, '--verify-tag', '--generate-notes']);
    assert.equal(args.includes('--prerelease'), candidate, tag);
  }
});

// A pinned guide must not accept another image in place of its reviewed artwork.
test('the release artwork check rejects a swapped theme digest', () => {
  const version = 'v0.2.0';
  const digests = { ...review.releases[version].artwork };
  digests['docs/diagrams/architecture-dark.svg'] = digests['docs/diagrams/architecture-light.svg'];
  assert.throws(
    () => verifyArtwork(version, pins[version], digests),
    /review changed artwork .*architecture-dark/,
  );
});
