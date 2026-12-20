import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { validateLimits } from '../limits/check.mjs';
import { pins } from '../limits/index.mjs';
import { hash } from './github.mjs';
import { verifyArtwork, verifyFile } from './verify.mjs';
import review from './review.json' with { type: 'json' };

// Docs-only recovery must not require a new tag to supply a missing edition.
test('a reviewed correction can supply a file absent at the product pin', () => {
  const path = 'history/v0.2.0.json';
  const blob = execFileSync('git', ['rev-parse', `${review.baseline}:site/${path}`], {
    encoding: 'utf8',
  }).trim();
  verifyFile(path, pins['v0.2.0'], blob);
  assert.throws(() => verifyFile(path, pins['v0.2.0'], review.renderer), /not the reviewed edition/);
});

// A release with zero first fixes must be distinguishable from a missing review.
test('every release needs an independent list of first fixes', () => {
  const locks = structuredClone(review.releases);
  delete locks['v0.1.0'].fix;
  assert.throws(() => validateLimits({ locks }), /v0\.1\.0: missing independent fix checklist/);
});

// The release workflow must label candidates so the docs default stays stable.
test('the actual publish shell labels a candidate but not a stable release', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'release-label-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, 'dist'));
  const line = readFileSync('SHA256SUMS', 'utf8').split(/\r?\n/)[0];
  writeFileSync(join(cwd, 'dist', line.split(/ +/)[1] + '.sha256'), line + '\n');
  const workflow = readFileSync('../.github/workflows/release.yml', 'utf8').replaceAll('\r\n', '\n');
  const block = workflow.split('name: Create checksums and release\n')[1].split('run: |\n')[1];
  const script = block.split(/\n(?=\S| {1,9}\S)/)[0];
  const record = `gh() { if [[ "$2" == view ]]; then return 1; fi; printf '%s\n' "$@"; }`;
  for (const [tag, candidate] of [
    ['v0.2.0', false],
    ['v1.1.0-rc.1', true],
  ]) {
    const args = execFileSync('bash', ['-c', `${record}\n${script}`], {
      cwd,
      env: { PATH: process.env.PATH, TAG: tag, SystemRoot: process.env.SystemRoot },
      encoding: 'utf8',
    })
      .trim()
      .split(/\r?\n/);
    assert.deepEqual(args.slice(0, 5), ['release', 'create', tag, '--verify-tag', '--generate-notes']);
    assert.equal(args.includes('--prerelease'), candidate, tag);
  }
});

// A pinned guide must not accept another image in place of its reviewed artwork.
test('the release artwork check rejects a swapped theme digest', () => {
  const version = 'v0.2.0';
  const digests = { ...review.releases[version].artwork };
  digests['docs/diagrams/architecture-dark.svg'] = digests['docs/diagrams/architecture-light.svg'];
  assert.throws(
    () => verifyArtwork(version, pins[version], digests),
    /review changed artwork .*architecture-dark/,
  );
});

// Approved artwork must pass, and static SVG checks must reject active content even with a matching digest.
test('the release artwork check accepts approved v0.2.0 artwork and local SVG references', (t) => {
  const version = 'v0.2.0';
  const verified = verifyArtwork(version, pins[version]);
  assert.equal(verified.length, 9);

  const fixture = createArtworkFixture(t);
  const { tree, digests } = fixture.withArchitectureDark((bytes) =>
    Buffer.from(
      bytes
        .toString('utf8')
        .replace('<svg ', '<svg xmlns:xlink="http://www.w3.org/1999/xlink" ')
        .replace(
          '</svg>',
          '  <defs><linearGradient id="g"><stop offset="0%" stop-color="#fff"/></linearGradient></defs>\n' +
            '  <rect id="box" fill="url(#g)"/><use href="#box"/><use xlink:href="#box"/>\n</svg>',
        ),
    ),
  );
  assert.equal(verifyArtwork(version, tree, digests, fixture.cwd).length, 9);
});

test('the release artwork check rejects SVG scripts, event handlers, javascript URIs, foreignObject and external resources', (t) => {
  const version = 'v0.2.0';
  const fixture = createArtworkFixture(t);
  const inject = (base, snippet, prefix = '') =>
    Buffer.from(prefix + base.toString('utf8').replace('</svg>', `${snippet}\n</svg>`));
  const cases = [
    ['script element', (base) => inject(base, '<script>alert(1)</script>'), /unsafe SVG element <script>/],
    ['namespaced script element', (base) => inject(base, '<svg:script>alert(1)</svg:script>'), /unsafe SVG element <svg:script>/],
    ['event handler attribute', (base) => inject(base, '<rect onload="alert(1)"/>'), /unsafe SVG event handler onload/],
    ['javascript URI in href', (base) => inject(base, '<a href="javascript:alert(1)"/>'), /unsafe SVG javascript\/active URI/],
    [
      'entity-encoded javascript URI in xlink:href',
      (base) => inject(base, '<a xlink:href="&#106;ava&#x09;script:alert(1)"/>'),
      /unsafe SVG javascript\/active URI/,
    ],
    [
      'foreignObject element',
      (base) => inject(base, '<foreignObject><div xmlns="http://www.w3.org/1999/xhtml">x</div></foreignObject>'),
      /unsafe SVG element <foreignObject>/,
    ],
    [
      'external image https URL',
      (base) => inject(base, '<image href="https://example.invalid/pixel.png"/>'),
      /unsafe SVG external resource/,
    ],
    [
      'external protocol-relative xlink:href',
      (base) => inject(base, '<use xlink:href="//example.invalid/sprite.svg#a"/>'),
      /unsafe SVG external resource/,
    ],
    [
      'external stylesheet @import',
      (base) => inject(base, '<style>@import url("https://example.invalid/a.css");</style>'),
      /unsafe SVG external CSS @import/,
    ],
    [
      'external CSS url() in style attribute',
      (base) => inject(base, '<rect style="fill: url(https://example.invalid/bg.png)"/>'),
      /unsafe SVG external resource/,
    ],
    [
      'external xml-stylesheet directive',
      (base) => inject(base, '', '<?xml-stylesheet type="text/css" href="https://example.invalid/a.css"?>\n'),
      /unsafe SVG directive \?xml-stylesheet/,
    ],
    [
      'external DOCTYPE directive',
      (base) => inject(base, '', '<!DOCTYPE svg SYSTEM "https://example.invalid/svg.dtd">\n'),
      /unsafe SVG directive !DOCTYPE/,
    ],
  ];

  for (const [label, mutate, pattern] of cases) {
    const { tree, digests } = fixture.withArchitectureDark(mutate);
    assert.throws(() => verifyArtwork(version, tree, digests, fixture.cwd), pattern, label);
  }
});

function createArtworkFixture(t) {
  const version = 'v0.2.0';
  const target = 'docs/diagrams/architecture-dark.svg';
  const cwd = mkdtempSync(join(tmpdir(), 'artwork-fixture-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (args, input = '') => execFileSync('git', args, { cwd, input, encoding: 'utf8' }).trim();
  git(['init', '--bare', '--quiet']);

  const baseDigests = {};
  const assets = [];
  const otherDiagrams = [];
  let targetBytes;
  for (const path of Object.keys(review.releases[version].artwork)) {
    const bytes = execFileSync('git', ['--no-replace-objects', 'show', `${pins[version]}:${path}`], {
      maxBuffer: 8 * 1024 * 1024,
    });
    baseDigests[path] = hash(bytes);
    if (path === target) {
      targetBytes = bytes;
      continue;
    }
    const blob = git(['hash-object', '-w', '--stdin'], bytes);
    const entry = `100644 blob ${blob}\t${path.split('/').at(-1)}\n`;
    if (path.startsWith('docs/assets/')) assets.push(entry);
    else otherDiagrams.push(entry);
  }
  const assetsTree = git(['mktree'], assets.join(''));
  return {
    cwd,
    withArchitectureDark(mutate) {
      const bytes = mutate(targetBytes);
      const blob = git(['hash-object', '-w', '--stdin'], bytes);
      const diagrams = [...otherDiagrams, `100644 blob ${blob}\tarchitecture-dark.svg\n`];
      const diagramsTree = git(['mktree'], diagrams.join(''));
      const docsTree = git(['mktree'], `040000 tree ${assetsTree}\tassets\n040000 tree ${diagramsTree}\tdiagrams\n`);
      const tree = git(['mktree'], `040000 tree ${docsTree}\tdocs\n`);
      return { tree, digests: { ...baseDigests, [target]: hash(bytes) } };
    },
  };
}
