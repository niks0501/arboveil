import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { globSync, mkdtempSync, readFileSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { load } from 'cheerio';
import { marked } from 'marked';
import { directions } from '../../.agents/skills/design-taste-frontend/scripts/direct.mjs';
import { plan } from '../../.agents/skills/design-taste-frontend/scripts/story.mjs';
import { frame } from '../../.agents/skills/design-taste-frontend/scripts/lib/frame-engine.mjs';
import { checkRates } from '../../.agents/skills/design-taste-frontend/scripts/lib/rates-model.mjs';
import { rateFiles } from '../../.agents/skills/design-taste-frontend/scripts/lib/rates-view.mjs';
import { pageFiles, patterns } from '../../.agents/skills/design-taste-frontend/scripts/lib/story-sequence.mjs';
import { guide, menus, styles } from '../../.agents/skills/design-taste-frontend/scripts/lib/style-catalogue.mjs';
import { checkWords, openingWords } from '../../.agents/skills/design-taste-frontend/scripts/lib/words-fit.mjs';

const root = fileURLToPath(new URL('../../.agents/skills/design-taste-frontend/', import.meta.url));
const docs = globSync('**/*.md', { cwd: root }).map(file => ({
  file, blocks: marked.lexer(readFileSync(join(root, file), 'utf8')),
}));

function requireFile(base, path, source) {
  const target = resolve(base, path);
  assert(target.startsWith(root) && statSync(target, { throwIfNoEntry: false })?.isFile(),
    `${source}: restore ${path} or point to a file in the Taste pack`);
}

test('Taste: local guide links and style catalogue references resolve inside the compact pack', () => {
  requireFile(root, 'SKILL.md', 'Taste');
  for (const { file, blocks } of docs) {
    marked.walkTokens(blocks, token => {
      if (!['link', 'image'].includes(token.type) || /^(https?:|#)/.test(token.href)) return;
      requireFile(join(root, dirname(file)), decodeURIComponent(token.href.split('#')[0]), file);
    });
  }
  assert(styles.length > 0, 'Restore the style catalogue');
  for (const style of styles) requireFile(root, guide(style), style.id);
});

const run = (script, args, cwd) => execFileSync(process.execPath, [join(root, 'scripts', script), ...args],
  { cwd, encoding: 'utf8', timeout: 10000 });
const usage = new Map();
function help(script) {
  if (!usage.has(script)) usage.set(script, run(script, ['--help'], root));
  return usage.get(script);
}

test('Taste: documented commands expose their options and the portfolio draw writes its starter and story', t => {
  for (const { file, blocks } of docs) {
    // Fenced commands set the context for later paragraphs; inline commands only for their own block.
    let context = 'style.mjs';
    for (const block of blocks) {
      let script = context;
      marked.walkTokens([block], token => {
        const linked = token.type === 'link' && token.href.match(/\/scripts\/([\w-]+\.mjs)$/);
        if (!linked && !['code', 'codespan'].includes(token.type)) return;
        for (const line of (linked ? linked[1] : token.text).split('\n')) {
          if (line.startsWith('rive ')) continue;
          const command = line.match(/^(?:node "<skill>\/scripts\/)?([\w-]+\.mjs)\b/);
          if (line.startsWith('node ')) assert(command, `${file}: use node "<skill>/scripts/<name>.mjs"`);
          if (command) {
            script = command[1];
            requireFile(root, `scripts/${script}`, file);
            if (token.type === 'code') context = script;
          }
          const flags = (line.match(/--[a-z][\w-]*/g) ?? []).filter(flag => !flag.startsWith('--ts-'));
          if (!command && !flags.length) continue;
          const options = help(script).match(/--[a-z][\w-]*/g) ?? [];
          assert(options.length, `${file}: restore CLI help for ${script}`);
          for (const flag of flags) {
            if (flag === '--help') continue;
            assert(options.includes(flag), `${file}: replace ${flag} with an option from ${script} --help`);
          }
        }
      });
    }
  }
  const cwd = mkdtempSync(join(tmpdir(), 'taste-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const { picks } = JSON.parse(run('style.mjs', ['portfolio', 'Alpine essays', '--media', 'photo',
    '--from', 'salon,horizon,portrait', '--start', '--type', '--story', '--seed', '17', '--json'], cwd));
  const [pick] = picks;
  for (const [output, names] of [[pick.start, ['opening.html', 'opening.css', 'menu.css', 'menu.js', 'font.css', 'OFL.txt']],
    [pick.story, ['sequence.txt', 'body.html', 'body.css']]]) {
    for (const name of names) assert(statSync(join(cwd, output.folder, name)).size > 0, `Restore ${name}`);
  }
});

test('Taste Build: default public stories have eight distinct sections or more, including the opening', () => {
  for (const kind of ['site', 'product', 'place', 'portfolio', 'software']) {
    const style = styles.find(s => s.kinds.includes(kind) && !s.tasks);
    const tasks = new Set(directions[kind].map(task => task.id));
    assert(tasks.size, `Restore default ${kind} tasks`);
    // Story also offers exhibition scale for places outside the brief matcher.
    if (kind === 'place') tasks.add('scale');
    for (const id of tasks) {
      const book = plan(kind, style.id, { task: id, seed: 17 });
      const { steps } = book;
      const context = `${kind}/${id}`;
      assert.equal(steps[0].part, 'open', `${context}: start with the opening`);
      const labels = steps.map(step => step.label.trim()).filter(Boolean);
      assert(new Set(labels).size >= 8, `${context}: supply at least eight distinct sections`);
      const $ = load(pageFiles(book, patterns).html);
      assert.equal($('.ts-flow').children().length, steps.length - 1, `${context}: emit each section after the opening once`);
    }
  }
});

// Use the public input examples in the installed commands, not a second copy of their schemas.
function example(script) {
  return JSON.parse(help(script).match(/\{[^{}]+\}/)[0]);
}

test('Taste Direction: the brand stays separate from menu labels in public openings', () => {
  const input = example('style.mjs');
  const words = checkWords(input);
  assert(!words.menu.includes(input.brand), 'Keep the brand outside the menu labels');
  assert.deepEqual(words.menu, input.menu);
  for (const style of styles) {
    assert(menus[style.nav], `${style.id}: choose a known navigation pattern`);
    if (style.kinds.includes('dashboard')) continue;
    const $ = load(openingWords(frame(style.id).fragment, words));
    assert.equal($('nav[data-ts-menu] > [data-ts-home]:first-child').text(), input.brand,
      `${style.id}: put the brand first as the home item`);
  }
});

test('Taste rates: English and German show the same booking share in the selected locale', () => {
  const bookings = example('rates.mjs');
  const [, hits, total] = bookings.rows[0];
  const share = (100 * hits / total).toFixed(1) + '%';
  for (const [lang, of, decimal] of [['en', 'of', '.'], ['de', 'von', ',']]) {
    const files = rateFiles(checkRates({ ...bookings, lang }));
    const $ = load(files['rates.html']);
    assert.equal($('section').attr('lang'), lang);
    const cell = $('tbody tr td').first();
    assert.equal(cell.find('b').text(), `${hits} ${of} ${total}`, `Use ${lang} count labels`);
    assert.equal(cell.find('span').last().text(), share.replace('.', decimal), `Format percentages for ${lang}`);
  }
  assert.throws(() => checkRates({ ...bookings, lang: 'fr' }), /en or de/);
});
