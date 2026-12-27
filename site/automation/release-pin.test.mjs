import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { parse } from 'yaml';

const { jobs } = parse(readFileSync('../.github/workflows/release.yml', 'utf8'));
const { review, build, publish, npm, documentation } = jobs;
const pin = review.steps.at(-1);
const confirm = publish.steps.at(-2);

// The release review must gate every archive and both independent publication paths.
test('only successful review, build and confirmation unlock publication', () => {
  assert.equal(build.needs, 'review');
  assert.deepEqual(publish.needs, ['review', 'build']);
  assert.equal(npm.needs, 'publish');
  assert.equal(documentation.needs, 'publish');
  for (const gate of [review, build, publish, npm, documentation, pin, confirm, publish.steps.at(-1)]) {
    assert.equal(gate.if, undefined);
    assert.equal(gate['continue-on-error'], undefined);
  }
  for (const [job, guard] of [[review, pin], [publish, confirm]]) {
    const checkout = job.steps[job.steps.indexOf(guard) - 1];
    assert.equal(checkout.with.ref, 'refs/heads/main');
    assert.equal(checkout.with.path, guard['working-directory']);
  }
  assert.equal(review.outputs.commit, '${{ steps.' + pin.id + '.outputs.commit }}');
  assert.equal(build.strategy.matrix.include.length, 6);
  const commit = '${{ needs.review.outputs.commit }}';
  assert.equal(build.steps[0].with.ref, commit);
  assert.equal(publish.steps[0].with.ref, commit);
  assert.equal(confirm.env.BUILT, commit);
  assert.equal(confirm.env.CHECKOUT, '${{ steps.' + publish.steps[0].id + '.outputs.commit }}');
});

// The v0.3.0 product still carries the superseded lock; only main reviewed both late fixes.
test('the release guard rejects stale, missing or moved pins and peels an original retry', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-pin-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  execFileSync('git', ['init', '--quiet'], { cwd });
  execFileSync('git', ['remote', 'add', 'origin', resolve('..')], { cwd });
  // Match the hosted commit-only fetch instead of repacking the product tree locally.
  execFileSync('git', ['config', 'remote.origin.uploadpack', 'git -c uploadpack.allowFilter=true upload-pack'], { cwd });
  for (const file of review.steps.at(-2).with['sparse-checkout'].trim().split('\n')) {
    cpSync('..' + file, join(cwd, file));
  }
  const tag = 'v0.3.0';
  const git = (...args) => execFileSync('git', args, { encoding: 'utf8' }).trim();
  const commit = git('rev-parse', `refs/tags/${tag}^{commit}`);
  const path = 'site/automation/review.json';
  const old = JSON.parse(git('show', `${commit}:${path}`));
  const stale = old.releases[tag].sha;
  const output = join(cwd, 'output');
  function run(step, env = {}, rejection) {
    writeFileSync(output, '');
    const result = spawnSync('bash', ['-ec', step.run], {
      cwd,
      encoding: 'utf8',
      env: {
        PATH: process.env.PATH,
        GITHUB_REPOSITORY: 'niks0501/arboveil',
        GITHUB_OUTPUT: output,
        GITHUB_EVENT_NAME: 'workflow_dispatch',
        TAG: tag,
        ...env,
      },
    });
    if (rejection) {
      assert.equal(result.status, 1);
      assert.match(result.stderr, rejection);
      assert.equal(readFileSync(output, 'utf8'), '');
    } else assert.equal(result.status, 0, result.stderr);
    return readFileSync(output, 'utf8');
  }
  const push = { GITHUB_EVENT_NAME: 'push', GITHUB_REF: `refs/tags/${tag}`, GITHUB_SHA: commit };
  assert.equal(run(pin, push), `commit=${commit}\n`);
  run(pin, { ...push, GITHUB_SHA: stale }, /differs from tag push/);
  const built = { BUILT: commit, CHECKOUT: commit };
  run(confirm, built);
  run(confirm, { BUILT: stale, CHECKOUT: stale }, /changed since build/);
  run(confirm, { ...built, CHECKOUT: stale }, /checkout differs/);
  const original = 'v0.1.0';
  assert.equal(run(pin, { TAG: original }), `commit=${git('rev-parse', `refs/tags/${original}^{commit}`)}\n`);
  const lock = (data) => writeFileSync(join(cwd, path), JSON.stringify(data));
  lock(old);
  run(pin, {}, /main reviewed/);
  run(confirm, { BUILT: stale, CHECKOUT: stale }, /main reviewed/);
  delete old.releases[tag].sha;
  lock(old);
  run(pin, {}, /full release commit/);
  delete old.releases[tag];
  lock(old);
  run(confirm, built, /missing main review/);
  execFileSync('git', ['config', 'remote.origin.uploadpack', 'git -c uploadpack.hideRefs=refs/tags/ upload-pack'], { cwd });
  run(pin, { TAG: original }, /missing remote tag/);
});
