import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import review from './review.json' with { type: 'json' };
import { hash } from './github.mjs';

const git = (...args) =>
  execFileSync('git', ['--no-replace-objects', ...args], { encoding: 'utf8' }).trimEnd();
const download = 'https://github.com/niks0501/arboveil/releases/download/';

function verifyContent(coverage) {
  // The original tags predate the renderer. Later editions must use their own tagged inputs.
  const expected = new Map();
  for (const { version, sha } of coverage.releases) {
    if (['v0.1.0', 'v0.2.0'].includes(version)) expected.set('history/' + version + '.json', review.baseline);
    else expected.set('editions/' + version + '.json', sha);
  }
  for (const path of [
    'history/index.mjs',
    'history/sources.json',
    'examples',
    'catalog/commands.mjs',
    'catalog/index.mjs',
    'catalog/settings.mjs',
    'limits/register.mjs',
    'limits/index.mjs',
  ]) {
    if (path !== 'examples') expected.set(path, review.baseline);
    else
      for (const file of ['index.mjs', 'sample.mjs', 'lab.json', 'examples.json'])
        expected.set('examples/' + file, review.baseline);
  }
  assert.equal(
    git('rev-parse', 'HEAD:site/src'),
    review.renderer,
    'Renderer changed: review all editions before promotion',
  );
  const corrections = new Map();
  for (const { version, path, reason, evidence, blob } of review.errata) {
    assert(
      expected.has(path) && !corrections.has(path) && reason?.trim() && evidence?.trim(),
      `Review erratum: ${path}`,
    );
    const match = path.match(/^.*(v[0-9][^/]+)[.]json$/);
    assert.equal(version, match?.[1] ?? 'v0.2.0', `Wrong erratum edition: ${path}`);
    corrections.set(path, blob);
  }
  for (const [path, source] of expected) {
    if (path.startsWith('editions/') && !corrections.has(path)) continue;
    verifyFile(path, source, corrections.get(path));
  }
}

export function verifyFile(path, source, correction) {
  const wanted = correction ?? git('rev-parse', '--verify', `${source}:site/${path}`);
  assert.equal(
    git('hash-object', `--path=${path}`, path),
    wanted,
    `${path}: not the reviewed edition; record a sourced erratum`,
  );
}

export function verifyAssets(release, version) {
  const lock = review.releases[version];
  assert(lock, `${version}: missing publication review`);
  if (lock.generatedNotes) {
    const lines = release.body
      .split(String.fromCharCode(10))
      .map((line) => line.trimEnd())
      .filter(Boolean);
    assert.equal(lines.shift(), "## What's Changed");
    assert(lines.pop()?.startsWith('**Full Changelog**: '), 'Missing comparison');
    assert.deepEqual(lines, lock.generatedNotes, version + ': published changes differ from review');
  } else
    assert.equal(
      hash(release.body),
      lock.body,
      `${version}: published prose changed; review the entire release body`,
    );
  const names = new Map(release.assets.map((a) => [a.name, a]));
  assert.equal(names.size, release.assets.length, `${version}: duplicate assets`);
  function digest(name) {
    const asset = names.get(name);
    assert(
      asset?.state === 'uploaded' && asset.size > 0 && /^sha256:[a-f0-9]{64}$/.test(asset.digest),
      `${version}: missing or incomplete ${name}`,
    );
    assert.equal(
      asset.browser_download_url,
      `${download}${version}/${name}`,
      `Unexpected asset URL: ${name}`,
    );
    return asset.digest.slice(7);
  }
  const archives = new Map();
  let sums = '';
  for (const os of ['darwin', 'linux', 'windows'])
    for (const cpu of ['amd64', 'arm64']) {
      const name = `arboveil_${version.slice(1)}_${os}_${cpu}.${os === 'windows' ? 'zip' : 'tar.gz'}`;
      const value = digest(name);
      const line = `${value}  ${name}\n`;
      assert.equal(digest(`${name}.sha256`), hash(line), `${name}: checksum sidecar mismatch`);
      sums += line;
      archives.set(name, value);
    }
  assert.equal(digest('SHA256SUMS'), hash(sums), `${version}: archive digests disagree with SHA256SUMS`);
  if (!lock.generatedNotes || lock.sums)
    assert.equal(hash(sums), lock.sums, `${version}: release assets replaced; review checksums`);
  return archives;
}

async function channels(version, archives, latest) {
  const read = async (url) => fetch(url, { redirect: 'error', signal: AbortSignal.timeout(20000) });
  const base = 'https://raw.githubusercontent.com/niks0501/';
  const manifest = async (path) => {
    const response = await read(base + path);
    assert(response.ok, `${path}: channel unknown (${response.status})`);
    return response.text();
  };
  const scoop = await manifest('scoop-arboveil/HEAD/arboveil.json');
  const brew = await manifest('homebrew-arboveil/HEAD/Formula/arboveil.rb');
  const packages = [
    'arboveil',
    ...['win32', 'linux', 'darwin'].flatMap((os) => ['x64', 'arm64'].map((cpu) => `arboveil-${os}-${cpu}`)),
  ];
  const npm = await Promise.all(
    packages.map(async (name) =>
      read(`https://registry.npmjs.org/${name}/${latest.slice(1)}`).then(
        (r) => r.status,
        () => null,
      ),
    ),
  );
  const current = { version, scoop: hash(scoop), homebrew: hash(brew), npm };
  console.log('Public channel readings:', current);
  if (JSON.stringify(npm) !== JSON.stringify(review.channels.npm))
    console.warn('::warning::Registry status changed or unavailable; review npm separately.');
  assert.deepEqual(
    { ...current, npm: review.channels.npm },
    review.channels,
    'Channel drift: review public manifests and registry status before refreshing limits',
  );
  const windows = JSON.parse(scoop);
  assert.equal(`v${windows.version}`, version);
  assert(brew.includes(`version "${version.slice(1)}"`));
  for (const [name, digest] of archives) {
    const url = download + version + '/' + name;
    if (name.includes('_windows_')) {
      const entry = windows.architecture[name.endsWith('amd64.zip') ? '64bit' : 'arm64'];
      assert(entry.url === url && entry.hash === digest, `Scoop mismatch: ${name}`);
    } else {
      assert(
        brew.replaceAll('#{version}', version.slice(1)).includes(`url "${url}"\n      sha256 "${digest}"`),
        `Homebrew mismatch: ${name}`,
      );
    }
  }
  return current;
}

export async function verifyPublication(coverage, github) {
  verifyContent(coverage);
  let archives;
  for (const { version, sha } of coverage.releases) {
    assert.equal(github.pins[version], sha, `${version}: remote tag moved`);
    const checked = verifyAssets(
      github.releases.find((r) => r.tag_name === version),
      version,
    );
    if (version === review.channels.version) archives = checked;
  }
  return channels(review.channels.version, archives, coverage.latestStable);
}

const images = [
  'docs/assets/arboveil-logo.png',
  ...['why-arboveil', 'architecture', 'dependency-engine', 'lifecycle'].flatMap((name) =>
    ['light', 'dark'].map((theme) => `docs/diagrams/${name}-${theme}.svg`),
  ),
];

// Only the reviewed files may cross the tag boundary. The lock lives on main,
// never in the tagged data being checked against it.
export function verifyArtwork(version, pin, digests = review.releases[version]?.artwork) {
  assert.deepEqual(
    Object.keys(digests ?? {}).sort(),
    images.toSorted(),
    `${version}: review all nine images`,
  );
  return images.map((path) => {
    const bytes = execFileSync('git', ['--no-replace-objects', 'show', `${pin}:${path}`], {
      maxBuffer: 8 * 1024 * 1024,
    });
    assert.equal(hash(bytes), digests[path], `${version}: review changed artwork ${path}`);
    return [path, bytes];
  });
}
