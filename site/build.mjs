import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync, mkdirSync, rmSync } from 'node:fs';
import { createHash } from 'node:crypto';
import assert from 'node:assert/strict';
import { checkHistory } from './history/check.mjs';
import { checkCatalog } from './catalog/check.mjs';
import { checkExamples } from './examples/check.mjs';
import { validateLimits } from './limits/check.mjs';
import { pins, delta } from './catalog/index.mjs';
import { checkSite } from './verify.mjs';

const [mode, tag, sha, github] = process.argv.slice(2);
assert(['draft', 'release'].includes(mode));
const coverage = checkHistory({ github: github ? JSON.parse(readFileSync(github)) : undefined });
const stable = coverage.latestStable;
assert.equal(stable, delta.to, 'Prepare a reviewed guide for the stable version');
if (mode === 'release') {
  assert(Object.hasOwn(pins, tag) && sha && pins[tag] === sha, 'Supply reviewed tag and full commit');
}
console.log(
  checkCatalog(),
  checkExamples(),
  validateLimits({ versions: coverage.releases.map((r) => r.version) }),
);
const sums = readFileSync('SHA256SUMS', 'utf8').replaceAll('\r\n', '\n');
assert.equal(
  createHash('sha256').update(sums).digest('hex'),
  'a93ee8e72ead33354fdbc508703b66ec69e187d109753d4d5d13c62621b0e6c5',
);
const downloads = sums
  .trim()
  .split('\n')
  .map((line) => {
    const [hash, name] = line.split(/ +/);
    const [, os, cpu] = name.match(/^arboveil_0\.2\.0_(darwin|windows|linux)_(amd64|arm64)\.(zip|tar\.gz)$/);
    return { hash, name, os, cpu };
  });
rmSync('.generated', { recursive: true, force: true });
const output = '.generated/public';
mkdirSync(`${output}/raw/${stable}`, { recursive: true });
const git = (...args) => execFileSync('git', args, { maxBuffer: 8 * 1024 * 1024 });
const blob = (pin, path) => git('show', `${pin}:${path}`);
for (const file of [
  'assets/arboveil-logo.png',
  ...['why-arboveil', 'architecture', 'dependency-engine', 'lifecycle'].flatMap((d) =>
    ['light', 'dark'].map((theme) => `diagrams/${d}-${theme}.svg`),
  ),
]) {
  writeFileSync(`${output}/${file.split('/')[1]}`, blob(pins[stable], `docs/${file}`));
}
const schemas = {},
  changed = [];
for (const version of [delta.from, stable]) {
  const pin = pins[version];
  const names = git('ls-tree', '--full-tree', '--name-only', `${pin}:docs/schemas`)
    .toString()
    .trim()
    .split('\n');
  for (const file of names.filter((f) => f.endsWith('.schema.json'))) {
    const data = blob(pin, `docs/schemas/${file}`),
      name = file.split('.')[0],
      parsed = JSON.parse(data);
    if (version === stable) {
      if (JSON.stringify(parsed) !== JSON.stringify(schemas[name]))
        changed.push({ name, added: !schemas[name] });
      writeFileSync(`${output}/raw/${version}/${file}`, data);
    }
    schemas[name] = parsed;
  }
}
assert.deepEqual([changed.length, changed.filter((c) => c.added).length], [10, 2]);
const write = (path, value) => writeFileSync(path, JSON.stringify(value, null, 2) + '\n');
write('.generated/data.json', { stable, schemas, downloads, changed, draft: mode === 'draft' });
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
