import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { parse } from 'yaml';
import { candidate, proposedLocks } from './candidate.mjs';
import { checkContracts } from './contracts.mjs';
import { checkFixEntries, editions } from './editions.mjs';
import { bundledGuide, checkInstallClaims, nativePair } from './native.mjs';
import { checkInvocation } from '../catalog/check.mjs';
import { publicationOrder } from '../history/check.mjs';
import { pins } from '../catalog/index.mjs';
import review from './review.json' with { type: 'json' };
import nativeEvidence from './native.json' with { type: 'json' };

const releaseWorkflow = parse(readFileSync('../.github/workflows/release.yml', 'utf8'));
const nativeWorkflow = parse(readFileSync('../.github/workflows/native-packages.yml', 'utf8'));

function stepRun(job, stepName) {
  return job.steps.find((s) => s.name === stepName).run;
}

// Part E: workflow contract binds both review and publish to the same main commit and evidence stamp.
test('release workflow validates contracts before build and rechecks before publish with independent docs dispatch', () => {
  const { review: reviewJob, build, publish, npm, documentation } = releaseWorkflow.jobs;
  assert.equal(build.needs, 'review');
  assert.deepEqual(publish.needs, ['review', 'build']);
  assert.equal(npm.needs, 'publish');
  assert.equal(documentation.needs, 'publish');
  assert.equal(reviewJob.outputs.evidence, '${{ steps.contracts.outputs.stamp }}');

  const reviewCheckout = reviewJob.steps.find((s) => s.uses?.startsWith('actions/checkout@') && s.with?.path === 'contracts');
  assert.equal(reviewCheckout.with.ref, 'refs/heads/main');
  assert.equal(reviewCheckout.with['fetch-depth'], 0);
  const reviewContracts = reviewJob.steps.find((s) => s.id === 'contracts');
  assert.match(reviewContracts.run, /node automation\/candidate\.mjs "\$TAG" review/);
  const pinStep = reviewJob.steps.find((s) => s.id === 'pin');
  assert.equal(pinStep.env.CHECKED_MAIN, '${{ steps.contracts.outputs.head }}');

  const publishContracts = publish.steps.find((s) => s.id === 'contracts');
  assert.match(publishContracts.run, /node automation\/candidate\.mjs "\$TAG" confirm/);
  assert.equal(publishContracts.env.REVIEWED, '${{ needs.review.outputs.evidence }}');
  const confirmStep = publish.steps.at(-2);
  assert.equal(confirmStep.env.CHECKED_MAIN, '${{ steps.contracts.outputs.head }}');
  assert.equal(confirmStep.env.BUILT, '${{ needs.review.outputs.commit }}');

  assert.equal(nativeWorkflow.jobs.packages.steps[0].with['fetch-depth'], 0);
  assert(nativeWorkflow.on.pull_request.paths.includes('site/automation/native.mjs'));
  assert(nativeWorkflow.on.pull_request.paths.includes('site/automation/native.json'));
});

// Part E: github.mjs rejects a main checkout drift between candidate validation and pin/confirm.
test('release pin and confirm reject CHECKED_MAIN mismatch', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-checked-main-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  execFileSync('git', ['init', '--quiet'], { cwd });
  execFileSync('git', ['config', 'user.email', 'test@example.invalid'], { cwd });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd });
  execFileSync('git', ['commit', '--allow-empty', '--quiet', '-m', 'init'], { cwd });
  execFileSync('git', ['remote', 'add', 'origin', resolve('..')], { cwd });
  for (const file of ['/site/automation/github.mjs', '/site/automation/review.json', '/site/history/sources.json']) {
    cpSync('..' + file, join(cwd, file));
  }
  const tag = 'v0.3.0';
  const commit = execFileSync('git', ['rev-parse', `refs/tags/${tag}^{commit}`], { encoding: 'utf8' }).trim();
  const output = join(cwd, 'out');
  writeFileSync(output, '');
  const run = (mode, env) => spawnSync(process.execPath, ['site/automation/github.mjs', mode], {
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
  const bad = run('pin', { CHECKED_MAIN: '0'.repeat(40) });
  assert.equal(bad.status, 1);
  assert.match(bad.stderr, /main changed after edition review/);
  assert.equal(readFileSync(output, 'utf8'), '');
  const badConfirm = run('confirm', { BUILT: commit, CHECKED_MAIN: '0'.repeat(40) });
  assert.equal(badConfirm.status, 1);
  assert.match(badConfirm.stderr, /main changed after edition review/);
});

// Part E: publish shell rejects missing/mismatched repository context and leaves existing releases untouched.
test('publish shell enforces repository context and preserves existing releases', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-publish-shell-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, 'dist'));
  const line = readFileSync('SHA256SUMS', 'utf8').split(/\r?\n/)[0];
  writeFileSync(join(cwd, 'dist', line.split(/ +/)[1] + '.sha256'), line + '\n');
  const script = stepRun(releaseWorkflow.jobs.publish, 'Create checksums and release');
  const recordMissing = 'gh() { if [[ "$2" == view ]]; then return 1; fi; printf \'%s\\n\' "$@"; }';
  const recordExists = 'gh() { if [[ "$2" == view ]]; then return 0; fi; printf \'UNEXPECTED:%s\\n\' "$@"; return 9; }';

  const missingRepo = spawnSync('bash', ['-c', `${recordMissing}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: 'v0.3.0', GITHUB_REPOSITORY: 'niks0501/arboveil' },
    encoding: 'utf8',
  });
  assert.equal(missingRepo.status, 1);
  assert.match(missingRepo.stderr, /Missing or incorrect GH_REPO/);

  const actionsNoRepo = spawnSync('bash', ['-c', `${recordMissing}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: 'v0.3.0', GITHUB_ACTIONS: 'true' },
    encoding: 'utf8',
  });
  assert.equal(actionsNoRepo.status, 1);
  assert.match(actionsNoRepo.stderr, /Missing or incorrect GH_REPO/);

  const wrongRepo = spawnSync('bash', ['-c', `${recordMissing}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: 'v0.3.0', GITHUB_REPOSITORY: 'niks0501/arboveil', GH_REPO: 'other/repo' },
    encoding: 'utf8',
  });
  assert.equal(wrongRepo.status, 1);
  assert.match(wrongRepo.stderr, /Missing or incorrect GH_REPO/);

  const existing = spawnSync('bash', ['-c', `${recordExists}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: 'v0.3.0', GITHUB_REPOSITORY: 'niks0501/arboveil', GH_REPO: 'niks0501/arboveil' },
    encoding: 'utf8',
  });
  assert.equal(existing.status, 0, existing.stderr);
  assert.match(existing.stdout, /already exists; leaving its assets unchanged/);
});

// Part E: npm publish shell checks local paths, scope, version and platform-before-launcher order.
test('npm publish shell validates manifests and publishes platform packages before launcher', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-npm-shell-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const version = '0.3.0';
  const names = [
    ...['win32', 'darwin', 'linux'].flatMap((os) => ['x64', 'arm64'].map((cpu) => `arboveil-${os}-${cpu}`)),
    'arboveil',
  ];
  const writeManifests = (override = () => ({})) => {
    for (const dirName of names) {
      const dir = join(cwd, 'npm-out', dirName);
      mkdirSync(dir, { recursive: true });
      writeFileSync(join(dir, 'package.json'), JSON.stringify({
        name: `@niks0501/${dirName}`,
        version,
        ...override(dirName),
      }));
    }
  };
  writeManifests();
  const script = stepRun(releaseWorkflow.jobs.npm, 'Publish platform packages, then the launcher');
  const recorder = [
    'npm() {',
    '  if [[ "$1" == view ]]; then',
    '    if [[ "$2" == "@niks0501/arboveil-win32-x64@0.3.0" ]]; then return 0; fi',
    '    return 1',
    '  fi',
    '  printf \'%s\\n\' "$*"',
    '}',
  ].join('\n');

  const ok = spawnSync('bash', ['-c', `${recorder}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: `v${version}` },
    encoding: 'utf8',
  });
  assert.equal(ok.status, 0, ok.stderr);
  const calls = ok.stdout.trim().split('\n').filter((line) => line.startsWith('publish '));
  assert.equal(calls.length, 6);
  assert.equal(calls.at(-1), 'publish --access public ./npm-out/arboveil');
  assert(!calls.includes('publish --access public ./npm-out/arboveil-win32-x64'));
  assert.match(ok.stdout, /@niks0501\/arboveil-win32-x64@0\.3\.0 is already published; skipping/);

  writeManifests((dirName) => dirName === 'arboveil' ? { name: '@other/arboveil' } : {});
  const badScope = spawnSync('bash', ['-c', `${recorder}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: `v${version}` },
    encoding: 'utf8',
  });
  assert.equal(badScope.status, 1);
  assert.match(badScope.stderr, /@other\/arboveil/);

  writeManifests((dirName) => dirName === 'arboveil-linux-amd64' || dirName === 'arboveil-linux-x64' ? { version: '0.2.2' } : {});
  const badVersion = spawnSync('bash', ['-c', `${recorder}\n${script}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: `v${version}` },
    encoding: 'utf8',
  });
  assert.equal(badVersion.status, 1);
  assert.match(badVersion.stderr, /0\.2\.2/);

  const badPathScript = script.replace('./npm-out/arboveil)', './npm-out/./arboveil)');
  writeManifests();
  const badPath = spawnSync('bash', ['-c', `${recorder}\n${badPathScript}`], {
    cwd,
    env: { PATH: process.env.PATH, TAG: `v${version}` },
    encoding: 'utf8',
  });
  assert.equal(badPath.status, 1);
});

// Part E: candidate validation covers missing edition, checklists, stale pins, renderer, artwork and contracts.
test('candidate validation rejects missing checklists, stale pins, renderer drift and premature publication fields', () => {
  assert.deepEqual(proposedLocks(review), []);
  const proposal = structuredClone(review);
  delete proposal.releases['v0.3.0'].publishedAt;
  assert.deepEqual(proposedLocks(proposal), ['v0.3.0']);

  assert.throws(() => candidate('v9.9.9', review), /v9\.9\.9: missing main review/);

  const missingFeature = structuredClone(review);
  missingFeature.releases['v0.2.2'].feature = [];
  assert.throws(() => candidate('v0.2.2', missingFeature), /v0\.2\.2: missing independent feature checklist/);

  const missingFlag = structuredClone(review);
  delete missingFlag.releases['v0.2.2'].flag;
  assert.throws(() => candidate('v0.2.2', missingFlag), /v0\.2\.2: missing independent flag checklist/);

  const stalePin = structuredClone(review);
  const oldV030 = JSON.parse(
    execFileSync('git', ['--no-replace-objects', 'show', `${review.releases['v0.3.0'].sha}:site/automation/review.json`], {
      encoding: 'utf8',
    }),
  );
  stalePin.releases['v0.3.0'].sha = oldV030.releases['v0.3.0'].sha;
  assert.throws(() => candidate('v0.3.0', stalePin), /v0\.3\.0: moved tag or incorrect pin/);

  const badRenderer = structuredClone(review);
  badRenderer.renderer = '0'.repeat(40);
  assert.throws(() => candidate('v0.3.0', badRenderer), /Renderer changed/);

  const badNotes = structuredClone(review);
  delete badNotes.releases['v0.3.0'].publishedAt;
  badNotes.releases['v0.3.0'].generatedNotes = [];
  assert.throws(() => candidate('v0.3.0', badNotes), /v0\.3\.0: generated notes differ from inventory/);

  const badArtwork = structuredClone(review);
  badArtwork.releases['v0.3.0'].artwork['docs/diagrams/architecture-dark.svg'] = '0'.repeat(64);
  assert.throws(() => candidate('v0.3.0', badArtwork), /review changed artwork/);

  // Proposals must never be mixed with publication evidence.
  assert.throws(() => editions({ releases: [] }, 'v0.3.0', review), /Proposals are not publication evidence/);
  assert(publicationOrder({ version: 'v0.3.0' }, { version: 'v0.2.2', publishedAt: '2026-12-22T00:00:00Z' }) > 0);
});

// Part E: checkContracts rejects flag owner drift, stale sample fixture, premature sums/body and unsupported assurances.
test('checkContracts catches contract drift and premature publication evidence', () => {
  const { guides } = editions();
  const data = guides['v0.3.0'];
  const lock = review.releases['v0.3.0'];
  const date = '2026-12-26';
  checkContracts(data, lock, date);

  const badFlag = structuredClone(lock);
  badFlag.flag = badFlag.flag.filter((f) => f !== 'global --json');
  assert.throws(() => checkContracts(data, badFlag, date), /wrong flag owner/);

  const badSample = structuredClone(data);
  badSample.sample.steps[0].command = badSample.sample.steps[0].command.replace('v0.3.0', 'v0.2.2');
  assert.throws(() => checkContracts(badSample, lock, date), /stale sample tag/);

  const badSkill = structuredClone(data);
  const skill = badSkill.examples.find((e) => e.schema === 'skill');
  skill.output.bundled_version = '1';
  assert.throws(() => checkContracts(badSkill, lock, date), /stale skill example/);

  const badChannel = structuredClone(data);
  badChannel.limits.find((l) => l.key === 'npm').status = 'Supported';
  assert.throws(() => checkContracts(badChannel, lock, date), /unsupported channel assurance/);

  assert.throws(() => checkContracts(data, lock, undefined), /premature publication evidence/);
  const badSums = structuredClone(lock);
  delete badSums.publishedAt;
  delete badSums.body;
  badSums.sums = '0'.repeat(64);
  assert.throws(() => checkContracts(data, badSums, undefined), /premature publication evidence/);

  const badHost = structuredClone(data);
  badHost.hostChecks.push({ check: 'invented' });
  assert.throws(() => checkContracts(badHost, lock, date), /unverified host check/);

  assert.throws(() => checkInvocation(data, 'arboveil status --bogus', 'status'), /unknown option --bogus/);
  assert.throws(() => checkFixEntries({ version: 'v0.3.0', entries: [], commits: [] }, [
    { key: 'k', commit: '0'.repeat(40), evidence: ['a'] },
  ]), /needs exactly one entry/);
});

// Part E: nativePair derives target/guide from review + history, supports feed lag, and rejects stale/broader claims.
test('nativePair and checkInstallClaims enforce reviewed feeds, guide versions and dated scopes', () => {
  assert.equal(bundledGuide(pins['v0.2.0']), '2');
  assert.equal(bundledGuide(review.releases['v0.2.2'].sha), '3');
  assert.equal(bundledGuide(review.releases['v0.3.0'].sha), '4');

  const pair = nativePair(review, nativeEvidence);
  assert.equal(pair.previous.version, '0.2.2');
  assert.equal(pair.current.version, '0.3.0');
  assert.equal(pair.current.guide, '4');

  // Legitimate feed lag: feeds exist for v0.3.0 without a completed probe run yet.
  const lagging = structuredClone(nativeEvidence);
  delete lagging.feeds['v0.3.0'].run;
  delete lagging.feeds['v0.3.0'].from;
  const lagPair = nativePair(review, lagging);
  assert.equal(lagPair.previous.version, '0.2.2');
  assert.equal(lagPair.current.version, '0.3.0');

  const sameScoop = structuredClone(nativeEvidence);
  sameScoop.feeds['v0.3.0'].scoop = sameScoop.feeds['v0.2.2'].scoop;
  assert.throws(() => nativePair(review, sameScoop), /Stale scoop feed commit/);

  const wrongFrom = structuredClone(nativeEvidence);
  wrongFrom.feeds['v0.3.0'].from = 'v0.2.0';
  assert.throws(() => nativePair(review, wrongFrom), /wrong verified upgrade source/);

  const unknownTag = structuredClone(review);
  unknownTag.channels.version = 'v9.9.9';
  assert.throws(() => nativePair(unknownTag, nativeEvidence), /missing reviewed release position/);

  // Valid scoped claim passes; broader platform, missing run, wrong date or wrong source fail.
  const validClaim = [{
    channel: 'upgrade',
    checked: '2026-12-26',
    run: 51963961501,
    from: 'v0.2.2',
    platforms: ['windows/amd64'],
  }];
  checkInstallClaims('v0.3.0', '2026-12-26', validClaim, nativeEvidence);
  assert.throws(() => checkInstallClaims('v0.3.0', '2026-12-26', [
    { ...validClaim[0], platforms: ['freebsd/amd64'] },
  ], nativeEvidence), /unverified upgrade on freebsd\/amd64/);
  assert.throws(() => checkInstallClaims('v0.3.0', '2026-12-26', [
    { ...validClaim[0], checked: '2026-12-25' },
  ], nativeEvidence), /installation date/);
  assert.throws(() => checkInstallClaims('v0.3.0', '2026-12-26', [
    { ...validClaim[0], run: 999 },
  ], nativeEvidence), /missing native run/);
  assert.throws(() => checkInstallClaims('v0.3.0', '2026-12-26', [
    { ...validClaim[0], from: 'v0.2.0' },
  ], nativeEvidence), /upgrade source/);
  assert.throws(() => checkInstallClaims('v0.3.0', undefined, validClaim, nativeEvidence), /installation date/);
});
