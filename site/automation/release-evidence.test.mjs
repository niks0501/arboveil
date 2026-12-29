import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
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

  writeManifests((dirName) => dirName === 'arboveil-linux-x64' ? { version: '0.2.2' } : {});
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

test('candidate validation rejects missing checklists, stale pins, missing errata, renderer drift and premature fields', () => {
  for (const tag of proposedLocks(review)) candidate(tag, review);
  const proposal = structuredClone(review);
  delete proposal.releases['v0.3.0'].publishedAt;
  assert(proposedLocks(proposal).includes('v0.3.0'));

  assert.throws(() => candidate('v9.9.9', review), /v9\.9\.9: missing main review/);

  const noV021Erratum = structuredClone(review);
  noV021Erratum.errata = noV021Erratum.errata.filter((e) => e.version !== 'v0.2.1');
  assert.throws(() => candidate('v0.2.1', noV021Erratum), /v0\.2\.1: missing editions\/v0\.2\.1\.json/);

  const noV022Erratum = structuredClone(review);
  noV022Erratum.errata = noV022Erratum.errata.filter((e) => e.version !== 'v0.2.2');
  delete noV022Erratum.releases['v0.3.0'];
  delete noV022Erratum.releases['v0.2.2'].publishedAt;
  delete noV022Erratum.releases['v0.2.2'].sums;
  delete noV022Erratum.releases['v0.2.2'].body;
  assert.throws(() => candidate('v0.2.2', noV022Erratum), /v0\.2\.2:.*fix|v0\.2\.2: review previous limit/);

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

  assert.throws(() => editions({ releases: [] }, 'v0.3.0', review), /Proposals are not publication evidence/);
  assert(publicationOrder({ version: 'v0.3.0' }, { version: 'v0.2.2', publishedAt: '2026-12-22T00:00:00Z' }) > 0);
});

test('untagged proposed lock validates end-to-end and candidate CLI rejects changed evidence stamps', (t) => {
  const clone = mkdtempSync(join(tmpdir(), 'release-proposed-lock-'));
  t.after(() => rmSync(clone, { recursive: true, force: true }));
  execFileSync('git', ['clone', '--quiet', '--local', '--shared', resolve('..'), clone]);
  symlinkSync(resolve('node_modules'), join(clone, 'site', 'node_modules'), process.platform === 'win32' ? 'junction' : 'dir');
  for (const file of ['candidate.mjs', 'content.mjs', 'contracts.mjs', 'editions.mjs', 'github.mjs', 'native.json', 'native.mjs', 'verify.mjs']) {
    cpSync(join('automation', file), join(clone, 'site', 'automation', file));
  }
  for (const file of ['check.mjs', 'git.mjs']) {
    cpSync(join('history', file), join(clone, 'site', 'history', file));
  }
  cpSync(join('catalog', 'check.mjs'), join(clone, 'site', 'catalog', 'check.mjs'));
  cpSync(join('catalog', 'source.mjs'), join(clone, 'site', 'catalog', 'source.mjs'));
  cpSync(join('examples', 'check.mjs'), join(clone, 'site', 'examples', 'check.mjs'));
  cpSync(join('limits', 'check.mjs'), join(clone, 'site', 'limits', 'check.mjs'));

  const output = join(clone, 'output');
  writeFileSync(output, '');
  const reviewRun = spawnSync(process.execPath, ['automation/candidate.mjs', 'v0.3.0', 'review'], {
    cwd: join(clone, 'site'),
    encoding: 'utf8',
    env: { PATH: process.env.PATH, GITHUB_OUTPUT: output },
  });
  assert.equal(reviewRun.status, 0, reviewRun.stderr);
  const stamp = readFileSync(output, 'utf8').match(/^stamp=([a-f0-9]{64})$/m)?.[1];
  assert(stamp, 'missing stamp output');

  writeFileSync(output, '');
  const okConfirm = spawnSync(process.execPath, ['automation/candidate.mjs', 'v0.3.0', 'confirm'], {
    cwd: join(clone, 'site'),
    encoding: 'utf8',
    env: { PATH: process.env.PATH, GITHUB_OUTPUT: output, REVIEWED: stamp },
  });
  assert.equal(okConfirm.status, 0, okConfirm.stderr);

  const badConfirm = spawnSync(process.execPath, ['automation/candidate.mjs', 'v0.3.0', 'confirm'], {
    cwd: join(clone, 'site'),
    encoding: 'utf8',
    env: { PATH: process.env.PATH, GITHUB_OUTPUT: output, REVIEWED: '0'.repeat(64) },
  });
  assert.equal(badConfirm.status, 1);
  assert.match(badConfirm.stderr, /evidence changed since build/);

  // Validate an untagged proposed lock using the reviewed v0.3.0 edition JSON with sums removed.
  execFileSync('git', ['tag', '-d', 'v0.3.0'], { cwd: clone });
  const prePubEdition = JSON.parse(readFileSync(join(clone, 'site', 'editions', 'v0.3.0.json'), 'utf8'));
  delete prePubEdition.sums;
  const prePubPath = join(clone, 'site', 'editions', 'v0.3.0.json');
  writeFileSync(prePubPath, JSON.stringify(prePubEdition, null, 2) + '\n');
  const prePubBlob = execFileSync('git', ['hash-object', '--path=editions/v0.3.0.json', prePubPath], {
    cwd: join(clone, 'site'),
    encoding: 'utf8',
  }).trim();
  const prePub = structuredClone(review);
  delete prePub.releases['v0.3.0'].publishedAt;
  delete prePub.releases['v0.3.0'].sums;
  delete prePub.releases['v0.3.0'].body;
  prePub.errata.find((e) => e.version === 'v0.3.0').blob = prePubBlob;
  const script = `
    import assert from 'node:assert/strict';
    import { candidate } from './automation/candidate.mjs';
    const manifest = JSON.parse(process.argv[1]);
    const result = candidate('v0.3.0', manifest);
    assert.equal(result.commit, manifest.releases['v0.3.0'].sha);
    const bad = structuredClone(manifest);
    bad.releases['v0.3.0'].flag = [];
    assert.throws(() => candidate('v0.3.0', bad), /v0\\.3\\.0: missing independent flag checklist/);
  `;
  const untagged = spawnSync(process.execPath, ['--input-type=module', '-e', script, JSON.stringify(prePub)], {
    cwd: join(clone, 'site'),
    encoding: 'utf8',
  });
  assert.equal(untagged.status, 0, untagged.stderr);
});

test('checkContracts catches contract drift and premature publication evidence', () => {
  const { guides } = editions();
  const data = guides['v0.3.0'];
  const lock = review.releases['v0.3.0'];
  const date = '2026-12-26';
  checkContracts(data, lock, date);

  const unpublishedData = structuredClone(data);
  delete unpublishedData.sums;
  const unpublishedLock = structuredClone(lock);
  delete unpublishedLock.publishedAt;
  delete unpublishedLock.sums;
  delete unpublishedLock.body;
  checkContracts(unpublishedData, unpublishedLock, undefined);

  assert.throws(() => checkContracts(data, unpublishedLock, undefined), /premature publication evidence/);
  assert.throws(
    () => checkContracts(unpublishedData, { ...unpublishedLock, sums: '0'.repeat(64) }, undefined),
    /premature publication evidence/,
  );
  assert.throws(
    () => checkContracts(unpublishedData, { ...unpublishedLock, body: '0'.repeat(64) }, undefined),
    /premature publication evidence/,
  );
  assert.throws(
    () => checkContracts(
      { ...unpublishedData, installClaims: [{ channel: 'npm', checked: date, platforms: ['windows/amd64'] }] },
      unpublishedLock,
      undefined,
    ),
    /installation date/,
  );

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

  const badHost = structuredClone(data);
  badHost.hostChecks.push({ check: 'invented' });
  assert.throws(() => checkContracts(badHost, lock, date), /unverified host check/);

  assert.throws(() => checkInvocation(data, 'arboveil status --bogus', 'status'), /unknown option --bogus/);
  assert.throws(() => checkFixEntries({ version: 'v0.3.0', entries: [], commits: [] }, [
    { key: 'k', commit: '0'.repeat(40), evidence: ['a'] },
  ]), /needs exactly one entry/);
});

test('nativePair and checkInstallClaims enforce reviewed feeds, guide versions and dated scopes', () => {
  assert.equal(bundledGuide(pins['v0.2.0']), '2');
  assert.equal(bundledGuide(review.releases['v0.2.2'].sha), '3');
  assert.equal(bundledGuide(review.releases['v0.3.0'].sha), '4');

  const livePair = nativePair(review, nativeEvidence);
  assert.notEqual(livePair.previous.scoop, livePair.current.scoop);
  assert.notEqual(livePair.previous.brew, livePair.current.brew);
  assert.match(livePair.current.guide, /^\d+$/);

  const historical = structuredClone(review);
  historical.channels.version = 'v0.3.0';
  const pair = nativePair(historical, nativeEvidence);
  assert.equal(pair.previous.version, '0.2.2');
  assert.equal(pair.current.version, '0.3.0');
  assert.equal(pair.current.guide, '4');

  const lagging = structuredClone(nativeEvidence);
  delete lagging.feeds['v0.3.0'].run;
  delete lagging.feeds['v0.3.0'].from;
  const lagPair = nativePair(historical, lagging);
  assert.equal(lagPair.previous.version, '0.2.2');
  assert.equal(lagPair.current.version, '0.3.0');

  const sameScoop = structuredClone(nativeEvidence);
  sameScoop.feeds['v0.3.0'].scoop = sameScoop.feeds['v0.2.2'].scoop;
  assert.throws(() => nativePair(historical, sameScoop), /Stale scoop feed commit/);

  const wrongFrom = structuredClone(nativeEvidence);
  wrongFrom.feeds['v0.3.0'].from = 'v0.2.0';
  assert.throws(() => nativePair(historical, wrongFrom), /wrong verified upgrade source/);

  const unknownTag = structuredClone(historical);
  unknownTag.channels.version = 'v9.9.9';
  assert.throws(() => nativePair(unknownTag, nativeEvidence), /missing reviewed release position/);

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
