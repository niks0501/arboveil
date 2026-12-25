import { installers } from './installers/generate.mjs';
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync, mkdirSync, rmSync, copyFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { editions, baseline } from './automation/editions.mjs';
import { verifyPublication, verifyAssets, verifyArtwork } from './automation/verify.mjs';
import { hash } from './automation/github.mjs';
import { checkSite } from './verify.mjs';

const [mode, tag, sha, publication] = process.argv.slice(2);
const github = mode === 'draft' ? tag : publication;
assert(['draft', 'release'].includes(mode));
const evidence = github ? JSON.parse(readFileSync(github)) : undefined;
const { coverage, ...data } = editions(evidence);
const { guides, pins } = data;
const stable = coverage.latestStable;
assert(guides[stable], 'Prepare a reviewed guide for the stable version');
if (mode === 'release') {
  assert(
    coverage.releases.some((r) => r.version === tag && r.sha === sha),
    'Supply reviewed tag and full commit',
  );
  if (process.env.GITHUB_ACTIONS) assert(evidence, 'Promotion requires live release evidence');
}
if (evidence) coverage.channels = await verifyPublication(coverage, evidence);
const sums = readFileSync('SHA256SUMS', 'utf8').replaceAll('\r\n', '\n');
assert.equal(hash(sums), 'a93ee8e72ead33354fdbc508703b66ec69e187d109753d4d5d13c62621b0e6c5');
rmSync('.generated', { recursive: true, force: true });
const output = '.generated/public';
mkdirSync(output, { recursive: true });
// The Public Sans licence travels with the font the pages load.
copyFileSync('src/fonts/OFL.txt', `${output}/fonts-OFL.txt`);
// The launch video is served locally from the site root so it opens without external requests.
copyFileSync('media/arboveil-launch-voiceover.mp4', `${output}/arboveil-launch-voiceover.mp4`);
const git = (...args) => execFileSync('git', args, { maxBuffer: 8 * 1024 * 1024 });
const blob = (pin, path) => git('show', `${pin}:${path}`);
for (const version of Object.keys(guides)) {
  mkdirSync(`${output}/${version}`, { recursive: true });
  for (const [path, bytes] of verifyArtwork(version, pins[version])) {
    const name = path.split('/').at(-1);
    writeFileSync(`${output}/${version}/${name}`, bytes);
    if (version === stable) writeFileSync(`${output}/${name}`, bytes);
  }
}
const schemas = {};
for (const [version, pin] of Object.entries(pins)) {
  const names = git('ls-tree', '--full-tree', '--name-only', `${pin}:docs/schemas`)
    .toString()
    .trim()
    .split('\n');
  schemas[version] = {};
  if (guides[version]) mkdirSync(`${output}/raw/${version}`, { recursive: true });
  for (const file of names.filter((f) => f.endsWith('.schema.json'))) {
    assert.match(file, /^[a-z][a-z0-9_-]*\.schema\.json$/);
    const bytes = blob(pin, `docs/schemas/${file}`);
    schemas[version][file.split('.')[0]] = JSON.parse(bytes);
    if (guides[version]) writeFileSync(`${output}/raw/${version}/${file}`, bytes);
  }
}
for (const [version, guide] of Object.entries(guides)) {
  const release = coverage.releases.find((r) => r.version === version);
  const before = schemas[release.previous];
  guide.schemas = schemas[version];
  guide.changed = Object.keys(guide.schemas)
    .filter((name) => JSON.stringify(guide.schemas[name]) !== JSON.stringify(before[name]))
    .map((name) => ({ name, added: !before[name] }));
  release.schemaDelta = {
    changed: guide.changed,
    removed: Object.keys(before).filter((name) => !guide.schemas[name]),
  };
  if (version === baseline)
    assert.deepEqual([guide.changed.length, guide.changed.filter((c) => c.added).length], [10, 2]);
  const archives = evidence
    ? verifyAssets(
        evidence.releases.find((r) => r.tag_name === version),
        version,
      )
    : new Map(
        (version === baseline ? sums : guide.sums)
          .trim()
          .split('\n')
          .map((line) => line.split(/ +/).reverse()),
      );
  assert.equal(archives.size, 6, `${version}: six archives required`);
  guide.installers = installers(output, version, archives);
  guide.downloads = [...archives].map(([name, hash]) => {
    const [, number, os, cpu] = name.match(
      /^arboveil_([^_]+)_(darwin|windows|linux)_(amd64|arm64)\.(zip|tar\.gz)$/,
    );
    assert.equal(`v${number}`, version);
    assert.match(hash, /^[a-f0-9]{64}$/);
    return { hash, name, os, cpu };
  });
}
const write = (path, value) => writeFileSync(path, JSON.stringify(value, null, 2) + '\n');
write('.generated/data.json', { ...data, stable, draft: mode === 'draft' });
write('.generated/coverage.json', coverage);
process.env.ASTRO_TELEMETRY_DISABLED = '1';
const run = (tool, ...args) => {
  const { bin } = JSON.parse(readFileSync(`node_modules/${tool}/package.json`));
  execFileSync(
    process.execPath,
    [`node_modules/${tool}/` + (typeof bin === 'string' ? bin : bin[tool]), ...args],
    { stdio: 'inherit' },
  );
};
run('astro', 'build');
if (mode === 'release') rmSync('dist/review', { recursive: true, force: true });
run('pagefind', '--site', 'dist');
checkSite(coverage);
