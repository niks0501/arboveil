import assert from 'node:assert/strict';
import { isDeepStrictEqual } from 'node:util';
import { execFileSync } from 'node:child_process';
import { checkInvocation } from '../catalog/check.mjs';
import { hostChecks } from '../limits/index.mjs';
import { bundledGuide, checkInstallClaims } from './native.mjs';
import { hash } from './github.mjs';

function checkFlags(data, checklist) {
  // Handler groups share a parser, but options such as --dry-run are reviewed per command.
  const expected = new Set(['global --help', 'global --version', 'exec --']);
  for (const flag of data.globalFlags) expected.add(`global ${flag.name}`);
  for (const { name, flags } of data.commands) {
    const group = name.startsWith('wt ') ? name : name.split(' ')[0];
    for (const flag of flags) expected.add(`${group} ${flag.name}`);
  }
  if (expected.has('doctor --parallel')) expected.add('service command --port');
  assert.deepEqual(new Set(checklist), expected, `${data.release.tag}: wrong flag owner`);
}

function checkSample(data) {
  const { tag, commit, fixture } = data.release;
  const steps = data.sample.steps;
  assert.equal(fixture, 'testdata/fixtures/node-sqlite');
  const lines = steps[0].command.split('\n');
  assert(lines.includes(`git rev-parse 'refs/tags/${tag}^{commit}'`), `${tag}: stale sample tag`);
  for (const name of ['server.js', 'package.json']) {
    const source = `${commit}:${fixture}/${name}`;
    assert(lines.includes(`git show ${source} > "$lab/shop/${name}"`), `${tag}: stale sample fixture`);
    execFileSync('git', ['--no-replace-objects', 'cat-file', '-e', source]);
  }
  for (const step of steps) {
    assert(step.command.trim() && step.expected.trim(), `${tag}: incomplete sample step`);
    for (const [, command] of step.command.matchAll(/(?:^|&& )arboveil ([^\n)>&]+)/gm)) {
      if (command === '--version') continue;
      checkInvocation(data, `arboveil ${command.trim()}`);
    }
  }
}

// The corrected historical editions predate structured installation claims. Keep their
// dated scope separate from both the current feed and the registry HTTP status list.
function installationClaims(data, version, published) {
  if (data.installClaims !== undefined) return data.installClaims;
  if (!published || !['v0.2.1', 'v0.2.2', 'v0.3.0'].includes(version)) return [];
  const date = (key) => data.limits.find((row) => row.key === key).checked;
  const claims = [{ channel: 'npm', checked: date('npm'), platforms: ['windows/amd64'] }];
  if (version === 'v0.3.0') {
    const scope = { checked: date('older-feeds'), run: 51963961501, platforms: ['windows/amd64', 'linux/amd64', 'darwin/arm64'] };
    claims.push({ ...scope, channel: 'fresh' }, { ...scope, channel: 'upgrade', from: 'v0.2.2' });
  }
  return claims;
}

export function checkContracts(data, lock, date) {
  const { tag, commit } = data.release;
  checkFlags(data, lock.flag);
  checkSample(data);
  for (const observation of data.hostChecks) {
    assert(hostChecks.some((row) => isDeepStrictEqual(row, observation)), `${tag}: unverified host check`);
  }
  const guide = bundledGuide(commit);
  for (const example of data.examples) {
    const { schema, command, output } = example;
    if (schema === 'error' && output.code === 'UNKNOWN_COMMAND') {
      assert.equal(command, 'arboveil unknown-cmd --json');
    } else checkInvocation(data, command, schema);
    // These two guides explicitly reuse the v0.2.0 skill captures, not a new install.
    if (schema === 'skill' && !['v0.2.1', 'v0.2.2'].includes(tag)) {
      assert.equal(output.bundled_version, guide, `${tag}: stale skill example`);
    }
  }
  if (lock.publishedAt) {
    assert.equal(typeof data.sums, 'string', `${tag}: missing offline checksum list`);
    assert.equal(hash(data.sums), lock.sums, `${tag}: offline checksum list changed`);
  }
  if (!date) assert(!data.sums && !lock.sums && !lock.body, `${tag}: premature publication evidence`);
  for (const row of data.limits.filter((l) => ['npm', 'older-feeds'].includes(l.key))) {
    assert(['Not verified', 'Unavailable channel'].includes(row.status), `${tag}: unsupported channel assurance`);
  }
  checkInstallClaims(tag, date, installationClaims(data, tag, date));
}
