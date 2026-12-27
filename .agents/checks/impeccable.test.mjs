import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../skills/impeccable', import.meta.url));
const read = file => readFileSync(join(root, file), 'utf8');
const playbook = name => read(`reference/${name}.md`);

// SKILL.md resolves inline reference/ paths from the skill, Markdown links from the caller.
test('Impeccable playbooks and role references resolve inside the pack', () => {
  const docs = new Set(readdirSync(root, { recursive: true })
    .filter(path => /\.(md|toml)$/.test(path)).map(path => join(root, path)));
  for (const file of docs) {
    const source = readFileSync(file, 'utf8');
    for (const [, link, inline] of source.matchAll(/\]\(([^)]+)\)|`(reference\/[\w./-]+\.md(?:#[\w-]+)?)`/g)) {
      if (link && /^https?:/.test(link)) continue;
      const [path, fragment] = (link ?? inline).split('#');
      const target = path ? resolve(inline ? root : dirname(file), path) : file;
      assert.ok(docs.has(target), `${file}: point ${link ?? inline} to a bundled reference`);
      if (fragment) {
        const headings = [...readFileSync(target, 'utf8').matchAll(/^#+ (.+)$/gm)]
          .map(([, title]) => title.toLowerCase().replace(/[^\p{L}\p{N} _-]/gu, '').replaceAll(' ', '-'));
        assert.ok(headings.includes(fragment), `${file}: use a heading from ${target} instead of #${fragment}`);
      }
    }
  }
});

test('component-review hero geometry covers the entire first viewport', () => {
  const example = playbook('component-review').match(/```json\s+([\s\S]*?)```/);
  assert.ok(example, 'component-review.md: supply a JSON hero manifest');
  const { comp, components } = JSON.parse(example[1]);
  for (const size of [comp.width, comp.height]) {
    assert.ok(Number.isInteger(size) && size > 0, 'Use positive integer comp dimensions in pixels');
  }
  assert.equal(components.length, 1, 'Use one component for the hero');
  assert.deepEqual(components[0].box, { x: 0, y: 0, w: 1, h: 1 }, 'Use the full normalized comp box');
});

test('native audit target sizes agree with both axes of each platform minimum', () => {
  const thresholds = [...playbook('audit.native').matchAll(/(\d+) (pt|dp) \((iOS|Android)\)/g)];
  for (const [platform, unit] of [['iOS', 'pt'], ['Android', 'dp']]) {
    const minimum = playbook(platform.toLowerCase()).match(/(\d+)×(\d+) (\w+) minimum/);
    assert.ok(minimum, `${platform}: specify both target dimensions in ${unit}`);
    const [, width, height, units] = minimum;
    assert.equal(units, unit, `${platform}: measure targets in ${unit}`);
    assert.equal(width, height, `${platform}: use the same minimum on both axes`);
    const audit = thresholds.filter(([, , , name]) => name === platform);
    assert.deepEqual(audit.map(([, size, u]) => [Number(size), u]), [[Number(width), unit]],
      `audit.native.md: use ${width} ${unit} for ${platform}`);
  }
});

test('Impeccable CLI forwards literal targets and locates the pack from another directory', () => {
  // Keep the engine offline and pass playbook content as data, not shell input.
  const sample = playbook('critique').match(/^([^\s]+) detect --json '\[target\]'$/m);
  assert.ok(sample, 'critique.md: give a detect --json example with a quoted target');
  const launcher = join(root, 'scripts/impeccable');
  assert.equal(resolve(root, '../../..', sample[1]), launcher, 'Use .agents/skills/impeccable/scripts/impeccable');
  const args = ['detect', '--json', "Studio's pages/index.html", 'src/*.html'];
  const probe = 'JSON.stringify([process.env.IMPECCABLE_SKILL_DIR, ...process.argv.slice(1)])';
  const output = execFileSync('sh', [launcher, '-p', probe, '--', ...args], {
    cwd: dirname(root), env: { PATH: process.env.PATH, IMPECCABLE_BIN: process.execPath, IMPECCABLE_LAUNCHER_PROBE: '1' },
  });
  assert.deepEqual(JSON.parse(output), [root, ...args], 'Export the skill directory and forward arguments with "$@"');
});

test('SKILL command links and routing menu navigate to each registered playbook once', () => {
  const commands = Object.keys(JSON.parse(read('scripts/command-metadata.json'))).sort();
  const rows = [...read('SKILL.md').matchAll(/^\| `([\w-]+)` \| (.+)$/gm)];
  assert.deepEqual(rows.map(([, name]) => name).sort(), commands, 'Match SKILL.md commands to command-metadata.json');
  for (const [, name, row] of rows) {
    const paths = [...row.matchAll(/\]\(([^)]+)\)/g)].map(([, path]) => path);
    const expected = [`reference/${name}.md`];
    if (['adapt', 'audit'].includes(name)) expected.push(`reference/${name}.native.md`);
    assert.deepEqual(paths, expected, `SKILL.md: route ${name} to ${expected.join(' and ')}`);
  }
  const menu = playbook('routing').match(/full menu by category: (.+)/)?.[1];
  assert.ok(menu, 'routing.md: supply the no-argument menu');
  const entries = [...menu.matchAll(/`([\w-]+)`/g)].map(([, name]) => name);
  assert.deepEqual(entries.sort(), commands, 'routing.md: list each command from command-metadata.json once');
});

test('native navigation ranges stay within the critique rubric menu limit', () => {
  const limit = Number(playbook('critique-rubric').match(/Navigation menus: ≤(\d+)/)?.[1]);
  assert.ok(limit > 0, 'critique-rubric.md: specify a positive menu limit');
  for (const [platform, noun] of [['ios', 'top-level sections'], ['android', 'destinations']]) {
    const range = playbook(platform).match(new RegExp(`(\\d+)–(\\d+) ${noun}`));
    assert.ok(range, `${platform}.md: give the range of ${noun}`);
    const [, min, max] = range.map(Number);
    assert.ok(1 < min && min <= max && max <= limit, `${platform}.md: order the range and cap ${noun} at ${limit}`);
  }
});

test('harden locale examples produce the promised digits and calendars', () => {
  // Parse the example arguments as data; never evaluate code from a playbook.
  const source = playbook('harden');
  const numbers = [...source.matchAll(/Intl\.NumberFormat\('([^']+)'\)\.format\((\d+)\); \/\/ (\S+)/g)];
  assert.deepEqual(numbers.map(([, locale]) => locale).sort(), ['ar-SA', 'fa-IR'], 'Show Arabic and Persian number examples');
  for (const [, locale, input, expected] of numbers) {
    const formatted = new Intl.NumberFormat(locale).format(Number(input));
    assert.equal(expected, formatted, `harden.md: show ${formatted} for ${locale}`);
  }
  const dates = [...source.matchAll(/Intl\.DateTimeFormat\('([^']+)'\)\.format\(new Date\(\)\)/g)];
  const calendars = dates.map(([, locale]) => {
    const options = new Intl.DateTimeFormat(locale).resolvedOptions();
    return [new Intl.Locale(options.locale).language, options.calendar];
  });
  assert.deepEqual(calendars.sort(), [['ar', 'islamic'], ['fa', 'persian']], 'Use ar-SA-u-ca-islamic and fa-IR for the advertised calendars');
});
