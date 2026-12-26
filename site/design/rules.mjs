// DESIGN.md rules that every built page keeps: Typography (no label above a headline, monospace
// names, listed sizes), "One filled button per view", Prism addresses, Layout ("All of it fits the
// first screen"), Command block, Focus and Motion ("Presses and hovers take 320ms").
import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import { load } from 'cheerio';

const design = readFileSync(new URL('../../DESIGN.md', import.meta.url), 'utf8').replaceAll('\r\n', '\n');
const front = design.split('---\n')[1];
const sizes = [...front.split('\ntypography:\n')[1].split(/\n(?=\S)/)[0].matchAll(/fontSize: (.+)/g)].map((m) => m[1]);
const action = front.match(/\n {4}action: "#([0-9a-f]{6})"/)[1].match(/../g).map((h) => parseInt(h, 16));
const filled = `rgb(${action.join(', ')})`;

// Read from the built files, so every page of every edition is covered.
function checkPages() {
  const files = globSync('dist/**/*.html');
  assert(files.length > 100, `Only ${files.length} built pages`);
  const names = [
    /`/,
    /(?<![\w-])--[a-z]/,
    /(?<![\w$])[A-Z]{2,}_[A-Z_]{2,}/,
    /(?<![\w./-])[a-z]{2,}_[a-z_]{2,}(?!\w)/,
    /(?<![\w-])(?:arboveil\.toml|SHA256SUMS)(?![\w-])/,
  ];
  const failures = [];
  for (const file of files) {
    const $ = load(readFileSync(file, 'utf8'));
    $('main h1, main article h3, main article h4').each((_, heading) => {
      const before = $(heading).prevAll().text().trim();
      if (before && (heading.tagName === 'h1' || $(heading).parent().is('article')))
        failures.push(`${file}: "${before.slice(0, 40)}" sits above a headline`);
    });
    // The home page sets its names in the monospace face without code elements.
    if ($('.frame.home').length) continue;
    $('main code, main pre, main .example, main select, main script, main template').remove();
    const text = $('main').find('*').addBack().contents().filter((_, node) => node.type === 'text');
    text.each((_, node) => {
      for (const name of names) if (name.test(node.data)) failures.push(`${file}: plain name in "${node.data.trim().slice(0, 80)}"`);
    });
  }
  assert.deepEqual(failures.slice(0, 10), [], `${failures.length} page faults`);
}

// Every size on screen is one DESIGN.md names, worked out by the browser at this viewport.
const unlisted = (page) =>
  page.evaluate((sizes) => {
    const probe = document.body.appendChild(document.createElement('div'));
    const listed = sizes.map((size) => {
      probe.style.fontSize = size;
      return parseFloat(getComputedStyle(probe).fontSize);
    });
    probe.remove();
    const title = listed[sizes.indexOf('clamp(22px, 2.6vw, 28px)')];
    const labels = '.bar, .bar *, .topic-heading, .toc-title, .find kbd, .pick .ad';
    const found = new Set();
    for (const el of document.body.querySelectorAll('*')) {
      if (el.closest('svg, script, template')) continue;
      const writes = [...el.childNodes].some((n) => n.nodeType === 3 && n.data.trim()) || el.matches('input, select');
      if (!writes) continue;
      const size = parseFloat(getComputedStyle(el).fontSize);
      if (listed.some((s) => Math.abs(s - size) < 0.05)) continue;
      if (size >= 12.5 && size <= 13 && el.matches(labels)) continue;
      // An address shrinks to fit rather than break.
      if (size < title && el.closest('.big')) continue;
      found.add(`${el.tagName.toLowerCase()}.${el.className} ${size}px`);
    }
    return [...found];
  }, sizes);

// Flags written in sentences, rows and headings that a line break cuts in two.
const broken = (page) =>
  page.evaluate(() => {
    const cut = [];
    const walk = document.createTreeWalker(document.querySelector('main'), NodeFilter.SHOW_TEXT);
    for (let node; (node = walk.nextNode()); ) {
      if (node.parentElement.closest('pre, script, template, select')) continue;
      for (const match of node.data.matchAll(/(?<![\w-])--[a-z][\w-]*/g)) {
        const range = document.createRange();
        range.setStart(node, match.index);
        range.setEnd(node, match.index + match[0].length);
        if (new Set([...range.getClientRects()].map((box) => Math.round(box.top))).size > 1) cut.push(match[0]);
      }
    }
    return cut;
  });

// The most filled buttons on screen together, a screen at a time down the page.
async function mostFilled(page) {
  const height = page.viewportSize().height;
  const end = await page.evaluate(() => document.documentElement.scrollHeight);
  let most = 0;
  for (let y = 0; y < end; y += Math.floor(height / 3)) {
    await page.evaluate((top) => scrollTo(0, top), y);
    most = Math.max(
      most,
      await page.locator('a, button').evaluateAll(
        (all, filled) =>
          all.filter((el) => {
            const box = el.getBoundingClientRect();
            return box.width && box.bottom > 0 && box.top < innerHeight && getComputedStyle(el).backgroundColor === filled;
          }).length,
        filled,
      ),
    );
  }
  return most;
}

// One page of each kind in the current edition and a pinned one: JSON responses share a template.
const built = () =>
  ['', 'v0.2.0/'].flatMap((edition) =>
    globSync(`dist/${edition}docs/**/index.html`)
      .map((file) => file.replaceAll('\\', '/').slice('dist/'.length, -'index.html'.length))
      .filter((path) => !/reference\/json\/(?!up\/|error\/)[^/]+\/$/.test(path)),
  );

export async function checkDesign(browser, base) {
  checkPages();
  const paths = ['', 'v0.2.0/', '404.html', 'review/', ...built()];
  for (const [width, height] of [[1280, 720], [390, 800]]) {
    const context = await browser.newContext({ viewport: { width, height }, reducedMotion: 'reduce', colorScheme: 'dark' });
    const page = await context.newPage();
    for (const path of paths) {
      await page.goto(base + path);
      await page.locator('html.enhanced').waitFor();
      assert.deepEqual(await unlisted(page), [], `${path} at ${width}: sizes DESIGN.md does not list`);
      assert.deepEqual(await broken(page), [], `${path} at ${width}: flags cut across lines`);
      // The dark theme gives each command block an edge, since it nearly matches the page.
      const bare = await page.locator('pre').evaluateAll((all) => {
        const line = getComputedStyle(document.documentElement).getPropertyValue('--line').trim();
        const probe = document.body.appendChild(document.createElement('div'));
        probe.style.color = line;
        const edge = getComputedStyle(probe).color;
        probe.remove();
        return all.filter((pre) => {
          const style = getComputedStyle(pre);
          return style.borderTopWidth !== '1px' || style.borderTopColor !== edge;
        }).length;
      });
      assert.equal(bare, 0, `${path}: command blocks without an edge`);
    }

    await page.goto(base);
    await page.locator('html.enhanced').waitFor();
    assert.equal(await mostFilled(page), 1, `Home at ${width}: one filled button per view`);
    await context.close();
  }

  for (const [width, height] of [[1280, 720], [768, 1024], [390, 800]]) {
    const context = await browser.newContext({ viewport: { width, height }, reducedMotion: 'reduce' });
    const page = await context.newPage();
    await page.goto(base);
    await page.locator('html.enhanced').waitFor();
    for (const branch of ['billing', 'auth']) {
      await page.locator(`button[data-branch=${branch}]`).click();
      const address = await page.locator(`button[data-branch=${branch}] .ad`).textContent();
      const shown = page.getByText(address, { exact: true }).and(page.locator('#lab .ad, #lab .addressed')).filter({ visible: true });
      assert.equal(await shown.count(), 1, `${branch}’s address shows once at ${width}×${height}`);
      const box = await shown.boundingBox();
      assert(box.x >= 0 && box.x + box.width <= width && box.y + box.height <= height, `${address} is cut off at ${width}`);
    }
    await context.close();
  }

  for (const [reducedMotion, expected] of [['no-preference', '0.32s'], ['reduce', '0s']]) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion });
    const page = await context.newPage();
    await page.goto(base + 'docs/');
    await page.locator('html.enhanced').waitFor();
    for (const selector of ['#nav a', '.copy', '.sidebar nav a', '.toc a', '.step-summary', 'footer a']) {
      const durations = await page.locator(selector).first().evaluate((el) => getComputedStyle(el).transitionDuration);
      assert.deepEqual([...new Set(durations.split(', '))], [expected], `${selector} with ${reducedMotion} motion`);
    }
    // A focus ring sits outside a step row, so nothing may clip it.
    await page.locator('.step-summary').first().focus();
    assert.equal(await page.locator('.step-summary').first().evaluate((el) => getComputedStyle(el).outlineOffset), '3px');
    assert.equal(await page.locator('.steps').evaluate((el) => getComputedStyle(el).overflow), 'visible');
    await context.close();
  }
}
