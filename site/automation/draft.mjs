import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';

const [event, base, head] = process.argv.slice(2);
for (const sha of [base, head]) assert.match(sha, /^[0-9a-f]{40}$/);
assert(['pull_request', 'push'].includes(event));
const git = (...args) => execFileSync('git', args, { encoding: 'utf8' }).trim();
const ranges = [];
if (event === 'pull_request') ranges.push([base, head]);
else {
  // Each first-parent integration must carry its own notes, even for a reverted batch.
  const commits = git('rev-list', '--first-parent', '--reverse', `${base}..${head}`).split('\n');
  let parent = base;
  for (const commit of commits) {
    assert.equal(git('rev-parse', `${commit}^1`), parent, 'Non-linear main update: review integration range');
    ranges.push([parent, commit]);
    parent = commit;
  }
}
const report = ranges.map(([before, after]) => {
  console.log(`Reviewing ${before}…${after}`);
  const changes = JSON.parse(
    execFileSync(process.execPath, ['history/pending.mjs', before, after], {
      stdio: ['ignore', 'pipe', 'inherit'],
      encoding: 'utf8',
    }),
  );
  console.log(changes);
  return { before, after, changes };
});
mkdirSync('.generated', { recursive: true });
writeFileSync('.generated/pending.json', JSON.stringify(report, null, 2));
