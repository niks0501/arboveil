import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';
import { hash } from './github.mjs';
import review from './review.json' with { type: 'json' };

// Feeds can lag a release. Compare the reviewed bytes before checkout converts line endings.
test('committed package copies match the reviewed feed hashes', () => {
  for (const [channel, path] of [
    ['scoop', 'docs/packaging/scoop/arboveil.json'],
    ['homebrew', 'docs/packaging/homebrew/arboveil.rb'],
  ]) {
    const expected = review.channels?.[channel];
    assert.ok(expected, `${path}: missing reviewed ${channel} hash`);
    const bytes = execFileSync('git', ['--no-replace-objects', 'cat-file', 'blob', `HEAD:${path}`]);
    assert.equal(hash(bytes), expected, `${path}: differs from the reviewed ${channel} feed`);
  }
});
