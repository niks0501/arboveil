import assert from 'node:assert/strict';
import test from 'node:test';
import review from '../automation/review.json' with { type: 'json' };
import { upgradePair } from './upgrade.mjs';

const stable = {
  'v0.2.2': review.releases['v0.2.2'],
  'v0.2.1': review.releases['v0.2.1'],
};
const published = { 'v0.3.0': review.releases['v0.3.0'], ...stable };

// Direct upgrades follow stable publication, not the order that reviews land in the file.
test('the direct probe advances only when v0.3.0 is published as stable', () => {
  const before = { previous: 'v0.2.1', current: 'v0.2.2' };
  assert.deepEqual(upgradePair(stable), before);
  const { sha, previous } = published['v0.3.0'];
  assert.deepEqual(upgradePair({ ...stable, 'v0.3.0': { sha, previous } }), before);
  assert.deepEqual(upgradePair({ ...stable, 'v0.3.0-rc.1': published['v0.3.0'] }), before);
  assert.deepEqual(upgradePair(published), { previous: 'v0.2.2', current: 'v0.3.0' });
});

// A broken review must stop the probe before either download, not select an older pair.
test('the direct probe requires both reviewed checksums and a published predecessor', () => {
  for (const tag of ['v0.2.2', 'v0.3.0']) {
    const releases = structuredClone(published);
    delete releases[tag].sums;
    assert.throws(() => upgradePair(releases), /missing or invalid reviewed checksum/);
  }
  const releases = structuredClone(published);
  delete releases['v0.2.2'].publishedAt;
  assert.throws(() => upgradePair(releases), /earlier published stable/);
});
