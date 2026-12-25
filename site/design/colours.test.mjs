import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

// DESIGN.md, "Keeping this true": it and site/src/style.css name the same colours,
// and no other file under site/src writes one. Print styles are the exception.
const src = fileURLToPath(new URL('../src/', import.meta.url));
const read = (path) => readFileSync(path, 'utf8').replaceAll('\r\n', '\n');
const full = (hex) =>
  (hex.length === 4 ? '#' + [...hex.slice(1)].map((c) => c + c).join('') : hex).toLowerCase();

// DESIGN.md names the two prism lights by role; the stylesheet by position.
const cssName = { 'beam-auth': 'beam-a', 'beam-billing': 'beam-b' };

function design() {
  const front = read(fileURLToPath(new URL('../../DESIGN.md', import.meta.url))).split('---\n')[1];
  const block = front.split('\ncolors:\n')[1].split(/\n(?=\S)/)[0];
  const themes = {};
  let theme, primary;
  for (const line of block.split('\n')) {
    const [, indent, name, value] = line.match(/^( +)([\w-]+):(?: "(#[0-9a-fA-F]+)")?$/);
    if (indent.length === 4) themes[theme][cssName[name] ?? name] = full(value);
    else if (value) primary = full(value);
    else themes[(theme = name)] = {};
  }
  assert.equal(primary, themes.both.action, 'primary is the Install colour');
  return themes;
}

const literal = /#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})(?![\w-])|\b(?:rgba?|hsla?|hwb|oklab|oklch|lab|lch|color)\(/gi;
const named = /(?<![\w-])(?:white|black|red|green|blue|gr[ae]y|silver|orange|yellow|purple)(?![\w-])/i;

function withoutPrint(css) {
  let out = css.replace(/\/\*[\s\S]*?\*\//g, '');
  for (let start; (start = out.indexOf('@media print')) >= 0; ) {
    let depth = 0,
      end = out.indexOf('{', start);
    do depth += out[end] === '{' ? 1 : out[end] === '}' ? -1 : 0;
    while (++end < out.length && depth);
    out = out.slice(0, start) + out.slice(end);
  }
  return out;
}

const token = /--([\w-]+):\s*(#[0-9a-f]{3,8})\s*;/gi;
const tokens = (body) =>
  Object.fromEntries([...body.matchAll(token)].map(([, name, value]) => [name, full(value)]));

test('style.css and DESIGN.md hold the same colours in each theme', () => {
  const { light, dark, both } = design();
  const css = withoutPrint(read(join(src, 'style.css')));
  const blocks = [...css.matchAll(/([^{};]+)\{([^{}]*)\}/g)]
    .map(([, selector, body]) => [selector.trim(), tokens(body)])
    .filter(([, found]) => Object.keys(found).length);
  assert.deepEqual(
    blocks.map(([selector]) => selector),
    [':root', "[data-theme='dark']", ":root:not([data-theme='light'])"],
    'colour tokens live in the light, dark and system-dark blocks only',
  );
  assert.deepEqual(blocks[0][1], { ...light, ...both }, 'light theme');
  assert.deepEqual(blocks[1][1], dark, 'dark theme');
  assert.deepEqual(blocks[2][1], dark, 'system dark theme');
});

test('nothing under site/src writes a colour of its own', () => {
  for (const file of readdirSync(src, { recursive: true, withFileTypes: true })) {
    if (!file.isFile() || /\.(png|woff2|txt)$/.test(file.name)) continue;
    let text = read(join(file.parentPath, file.name));
    if (file.name.endsWith('.css')) text = withoutPrint(text);
    if (file.name === 'style.css') text = text.replace(token, '');
    assert.deepEqual(text.match(literal), null, file.name);
    for (const [, value] of text.matchAll(
      /(?<![\w-])(?:color|background|fill|stroke|border|box-shadow|stop-color)[\w-]*\s*[:=]\s*([^;}\n>]+)/g,
    ))
      assert(!named.test(value), `${file.name}: ${value}`);
  }
});
