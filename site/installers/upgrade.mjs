import assert from 'node:assert/strict';

// The native jobs run without npm. Numeric ordering is sufficient for canonical stable tags.
const { compare } = new Intl.Collator('en', { numeric: true });

export function upgradePair(releases) {
  const stable = Object.keys(releases).filter(tag => {
    if (tag.includes('-') || !Object.hasOwn(releases[tag], 'publishedAt')) return false;
    assert.match(tag, /^v(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}$/);
    assert(Number.isFinite(Date.parse(releases[tag].publishedAt)), `${tag}: invalid publication date`);
    return true;
  });
  const current = stable.sort(compare).at(-1);
  assert(current, 'No published stable release');
  const { previous } = releases[current];
  assert(stable.includes(previous) && previous !== current, `${current}: expected an earlier published stable release`);
  for (const tag of [previous, current]) {
    assert.match(releases[tag].sums, /^[a-f0-9]{64}$/, `${tag}: missing or invalid reviewed checksum`);
  }
  return { previous, current };
}
