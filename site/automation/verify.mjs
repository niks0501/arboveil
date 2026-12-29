import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { load } from 'cheerio';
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
  const read = async (url, headers) =>
    fetch(url, { headers, redirect: 'error', signal: AbortSignal.timeout(20000) });
  const base = 'https://api.github.com/repos/niks0501/';
  const manifest = async (path) => {
    const response = await read(base + path, { Accept: 'application/vnd.github.raw+json' });
    assert(response.ok, `${path}: channel unknown (${response.status})`);
    return response.text();
  };
  const scoop = await manifest('scoop-arboveil/contents/arboveil.json');
  const brew = await manifest('homebrew-arboveil/contents/Formula/arboveil.rb');
  const packages = [
    '@niks0501/arboveil',
    ...['win32', 'linux', 'darwin'].flatMap((os) => ['x64', 'arm64'].map((cpu) => `@niks0501/arboveil-${os}-${cpu}`)),
  ];
  const npm = await Promise.all(
    packages.map(async (name) =>
      read(`https://registry.npmjs.org/${name.replace('/', '%2F')}/${latest.slice(1)}`).then(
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

const svgNamespaces = new Set([
  'http://www.w3.org/2000/svg',
  'http://www.w3.org/1999/xlink',
  'http://www.w3.org/XML/1998/namespace',
]);
const unsafeSvgTags = new Set([
  'script',
  'foreignobject',
  'handler',
  'iframe',
  'embed',
  'object',
  'applet',
  'set',
  'animate',
  'animatemotion',
  'animatetransform',
]);
const referenceAttrs = new Set(['href', 'src', 'action']);

function decodeCss(text) {
  return text
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\\([0-9a-fA-F]{1,6})\s?/g, (_, hex) => {
      const code = Number.parseInt(hex, 16);
      return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : '';
    });
}

function stripControlAndSpace(text) {
  return [...text].filter((ch) => ch.charCodeAt(0) > 0x20).join('');
}

function assertSafeCss(css, version, path) {
  const clean = decodeCss(css);
  assert(!/@import\b/i.test(clean), `${version}: unsafe SVG external CSS @import in ${path}`);
  for (const match of clean.matchAll(/url\s*\(([^)]*)\)/gi)) {
    const raw = match[1].trim().replace(/^['"]|['"]$/g, '');
    const compact = stripControlAndSpace(raw);
    assert(
      !/^(?:javascript|vbscript|data):/i.test(compact),
      `${version}: unsafe SVG javascript/active URI in ${path}`,
    );
    assert(
      compact.startsWith('#'),
      `${version}: unsafe SVG external resource url(${raw}) in ${path}`,
    );
  }
  assert(
    !/(?:^|[\s"'(=,])(?:https?:|ftp:|file:)?\/\//i.test(clean),
    `${version}: unsafe SVG external resource in ${path}`,
  );
  assert(
    !/\b(?:javascript|vbscript|data)\s*:/i.test(clean),
    `${version}: unsafe SVG javascript/active URI in ${path}`,
  );
}

function assertSafeSvg(version, path, bytes) {
  const $ = load(bytes.toString('utf8'), { xml: true });
  let sawSvgRoot = false;
  const walk = (nodes) => {
    for (const node of nodes) {
      if (node.type === 'directive') {
        assert.equal(
          node.name.toLowerCase(),
          '?xml',
          `${version}: unsafe SVG directive ${node.name} in ${path}`,
        );
        continue;
      }
      if (node.type !== 'tag') continue;
      const localTag = node.name.split(':').at(-1).toLowerCase();
      if (localTag === 'svg') sawSvgRoot = true;
      assert(!unsafeSvgTags.has(localTag), `${version}: unsafe SVG element <${node.name}> in ${path}`);
      for (const [name, value] of Object.entries(node.attribs ?? {})) {
        const lower = name.toLowerCase();
        const localAttr = lower.split(':').at(-1);
        if (lower === 'xmlns' || lower.startsWith('xmlns:')) {
          assert(
            svgNamespaces.has(value.trim()),
            `${version}: unsafe SVG external namespace ${name} in ${path}`,
          );
          continue;
        }
        assert(!/^on[a-z]+$/i.test(localAttr), `${version}: unsafe SVG event handler ${name} in ${path}`);
        const compact = stripControlAndSpace(value);
        assert(
          !/(?:javascript|vbscript|data):/i.test(compact),
          `${version}: unsafe SVG javascript/active URI in ${path}`,
        );
        if (lower === 'style') {
          assertSafeCss(value, version, path);
          continue;
        }
        if (referenceAttrs.has(localAttr)) {
          assert(
            compact.startsWith('#'),
            `${version}: unsafe SVG external resource in ${name} of ${path}`,
          );
          continue;
        }
        if (/url\s*\(/i.test(value)) assertSafeCss(value, version, path);
        assert(
          !/(?:^|[\s"'(=,])(?:https?:|ftp:|file:)?\/\//i.test(value),
          `${version}: unsafe SVG external resource in ${name} of ${path}`,
        );
      }
      if (localTag === 'style') assertSafeCss($(node).text(), version, path);
      if (node.children?.length) walk(node.children);
    }
  };
  walk($.root().contents().toArray());
  assert(sawSvgRoot, `${version}: invalid SVG root in ${path}`);
}

// Only the reviewed files may cross the tag boundary. The lock lives on main,
// never in the tagged data being checked against it.
export function verifyArtwork(version, pin, digests = review.releases[version]?.artwork, cwd) {
  assert.deepEqual(
    Object.keys(digests ?? {}).sort(),
    images.toSorted(),
    `${version}: review all nine images`,
  );
  return images.map((path) => {
    const bytes = execFileSync('git', ['--no-replace-objects', 'show', `${pin}:${path}`], {
      cwd,
      maxBuffer: 8 * 1024 * 1024,
    });
    assert.equal(hash(bytes), digests[path], `${version}: review changed artwork ${path}`);
    if (path.endsWith('.svg')) assertSafeSvg(version, path, bytes);
    return [path, bytes];
  });
}
