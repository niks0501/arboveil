import assert from 'node:assert/strict';
import test from 'node:test';
import { checkJS } from './check.mjs';

// The two missed handlers in the verifier audit are executable despite the surrounding literals.
test('empty catches in interpolation and after regex slashes report the catch line', () => {
  assert.throws(() => checkJS('message.js', [
    'const label = `status: ${(() => {',
    '  try { return readStatus(); }',
    '  catch (error) { /* ignored */ }',
    '})()}`;',
  ].join('\n')), /message\.js:3: empty catch block/);
  assert.throws(() => checkJS('path.mjs', 'const path = /[//]/; try { load(path); } catch {}'),
    /path\.mjs:1: empty catch block/);
  assert.throws(() => checkJS('status.ts', 'try { read(); }\ncatch ({message = format()}: unknown) {}'),
    /status\.ts:2: empty catch block/);
});

test('only real comment directives are forbidden, at the directive line', () => {
  checkJS('docs.tsx', [
    'const label = "// @ts-nocheck";',
    'const example = `try { f(); } catch {} // eslint-disable`;',
    'const slash = /[//]oxlint-disable/;',
    'try { render(<p>// @ts-ignore</p>); } catch (error) { throw error; }',
  ].join('\n'));
  assert.throws(() => checkJS('status.ts', [
    'const message = `résumé: ${/*',
    '  @ts-ignore',
    '*/ read()}`;',
  ].join('\r\n')), /status\.ts:2: forbidden @ts-ignore/);
  assert.throws(() => checkJS('path.js', 'const path = /[//]/; // oxlint-disable-next-line'),
    /path\.js:1: forbidden oxlint-disable/);
});

test('Astro frontmatter and inline scripts are checked independently of markup and data', () => {
  const page = [
    '---',
    'const title: string = "What’s new";',
    '---',
    '<!-- // @ts-ignore -->',
    '<h1>{title} // eslint-disable</h1>',
    '<script type="application/json">{"example":"catch {}"}</script>',
    '<script>console.log("// oxlint-disable");</script>',
    '<script is:inline>',
    'try { show(); }',
    'catch (error) { console.error(error); }',
    '</script>',
  ].join('\n');
  checkJS('guide.astro', page);
  assert.throws(() => checkJS('guide.astro', page.replace('const title', '// @ts-nocheck\nconst title')),
    /guide\.astro:2: forbidden @ts-nocheck/);
  assert.throws(() => checkJS('guide.astro', page.replace('console.error(error);', '/* ignore */')),
    /guide\.astro:10: empty catch block/);
});

test('theme storage cannot excuse another operation or a duplicate empty catch', () => {
  const write = "localStorage.setItem('theme', html.dataset.theme);";
  const read = "document.documentElement.dataset.theme = localStorage.getItem('theme') || '';";
  for (const [path, operation] of [['site/src/client.js', write], ['site/src/Layout.astro', read]]) {
    const source = code => path.endsWith('.astro') ? `<script is:inline>${code}</script>` : code;
    const allowed = `try { ${operation} } catch {}`;
    assert.throws(() => checkJS(path, source(`try { save(); ${operation} } catch {}`)), /:1: empty catch/);
    assert.throws(() => checkJS(path, source(`${allowed}\n${allowed}`)), /:2: empty catch/);
    assert.throws(() => checkJS(`copy/${path}`, source(allowed)), /:1: empty catch/);
  }
});
