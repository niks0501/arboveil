import { checkInstall } from './installers/journey.mjs';
import { checkHome } from './design/journey.mjs';
import { checkDesign } from './design/rules.mjs';
import { chromium } from 'playwright';
import { AxeBuilder } from '@axe-core/playwright';
import { preview } from 'astro';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { readFileSync } from 'node:fs';

const { guides, stable, releases } = JSON.parse(readFileSync('.generated/data.json'));
const { lab } = guides[stable];
const totalChanges = releases.reduce((count, release) => count + release.entries.length, 0);

// The public guide promises isolated, local replays and working deep links under the Pages prefix.
process.env.ASTRO_TELEMETRY_DISABLED = '1';
const server = await preview({ server: { host: '127.0.0.1', port: 4358 } });
const base = `http://127.0.0.1:${server.port}/arboveil/`;
const errors = [];
const browser = await chromium.launch().catch(async (error) => {
  await server.stop();
  throw error;
});
try {
  for (const [width, colorScheme] of [
    [1280, 'dark'],
    [390, 'light'],
  ]) {
    const context = await browser.newContext({
      viewport: { width, height: width === 390 ? 844 : 960 },
      colorScheme,
      reducedMotion: 'reduce',
      permissions: ['clipboard-write', 'clipboard-read'],
    });
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on('pageerror', (e) => errors.push(e.message));
    page.on('request', (r) => {
      if (!r.url().startsWith(base) && !r.url().startsWith('blob:')) errors.push(r.url());
    });
    const el = (s) => page.locator(s);
    async function shot(name) {
      assert(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        `Overflow: ${name}`,
      );
      if (process.env.SHOTS) await page.screenshot({ path: join(process.env.SHOTS, `${name}-${width}.png`) });
    }
    async function open(path) {
      const response = await page.goto(base + path);
      assert(response ? response.ok() : page.url() === base + path, path);
      await el('html.enhanced').waitFor();
    }
    // The approved release archive plan: every entry under its category with its impact showing, linked
    // counts, and examples and sources folded until a link or the search text asks for them.
    async function checkArchive() {
      for (const release of releases) {
        const section = el(`[data-release="${release.version}"]`);
        const categories = [...new Set(release.entries.map((e) => e.category))];
        assert.equal(await section.locator('[data-group]').count(), categories.length, release.version);
        for (const category of categories) {
          const count = release.entries.filter((e) => e.category === category).length;
          const link = section.getByRole('link', { name: `${count} ${category.toLowerCase()}`, exact: true });
          const heading = (await link.getAttribute('href')).slice(1);
          const group = section.locator(`[data-group]:has(> [id="${heading}"])`);
          assert.equal(await group.locator('article').count(), count, heading);
        }
      }
      assert.match(await el('[data-release="v0.1.0"] [data-group] > h3').first().textContent(), /^Security/);
      assert.equal(await el('.entry-more[open]').count(), 0, 'Entries start folded');

      const [release] = releases;
      const entry = release.entries.find((e) => !e.example.includes('`') && !e.impact.includes(e.example));
      const article = el(`[id="${release.version}-${entry.id}"]`);
      const more = article.locator('.entry-more');
      const example = article.locator('.example');
      assert(await article.locator('h4').isVisible(), 'The title shows');
      assert(!(await example.isVisible()), 'Example starts folded');
      await more.locator('summary').focus();
      await page.keyboard.press('Enter');
      await example.waitFor();
      await page.keyboard.press('Enter');
      await example.waitFor({ state: 'hidden' });

      await el('[name=text]').fill(entry.example);
      assert(await example.isVisible(), 'Search text inside a fold opens it');
      assert.equal(await el('#count').textContent(), '1 match');
      assert.equal(await el('[data-group]:visible').count(), 1, 'Only the heading over the match stays');
      await el('[name=text]').fill(entry.title);
      assert(!(await example.isVisible()), 'A title match leaves the entry folded');
      await el('[name=text]').fill(entry.example);
      await el('#filters button').click();
      assert(!(await example.isVisible()), 'Reset folds what the search opened');
      await el('[name=text]').fill('zzzzzzzz');
      assert.equal(await el('[data-group]:visible').count(), 0, 'No heading is left over nothing');
      assert.match(await el('#count').textContent(), /No matches/);
      await el('#filters button').click();

      const link = `docs/whats-new/${release.version}/#${release.version}-${entry.id}`;
      await open(link);
      assert(await example.isVisible(), 'A link to an entry opens it');

      await open('docs/search/?q=' + encodeURIComponent(entry.example));
      await el('#results a').first().click();
      await page.waitForURL(base + link);
      await example.waitFor();
    }
    await open('');
    await shot('home');
    if (process.env.AUDIT) {
      const { violations } = await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
        .analyze();
      for (const v of violations) errors.push(['home', v.id, v.nodes[0].target, v.nodes[0].failureSummary]);
    }
    await page.keyboard.press('Tab');
    assert(await el('.skip').evaluate((a) => a.matches(':focus-visible')));
    await page.keyboard.press('Enter');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'main');
    if (width < 940) {
      await el('#menu').click();
      assert(await el('#nav').isVisible());
      assert(await el('#theme').isVisible());
      assert(await el('.versions summary').isVisible());
      await page.keyboard.press('Escape');
      assert(!(await el('#nav').isVisible()));
    }
    const headerPos = await el('header').evaluate((h) => getComputedStyle(h).position);
    assert.equal(headerPos, 'sticky');
    if (width === 390) {
      for (const b of ['auth', 'billing']) {
        const box = await el(`[data-branch=${b}]`).boundingBox();
        const statusBox = await el(`[data-branch=${b}] .response`).boundingBox();
        assert(box && box.y + box.height <= 844, `${b} row fits before scroll at 390x844`);
        assert(statusBox && statusBox.y + statusBox.height <= 844, `${b} status fits before scroll at 390x844`);
      }
    }
    if (width === 1280) {
      const sceneBox = await el('.scenes').boundingBox();
      const hitBox = await el('#lab .hit:visible').boundingBox();
      assert(sceneBox && sceneBox.y + sceneBox.height <= 960, 'Request controls fit above the fold at 1280x960');
      assert(hitBox && hitBox.y + hitBox.height <= 960, 'The result fits above the fold at 1280x960');
    }
    // Links shared before the redesign still open the shared-port comparison.
    await open('?mode=shared');
    await page.waitForFunction(() => Math.abs(document.querySelector('#separate').getBoundingClientRect().top) < 120);
    await shot('collision');
    await open('');
    for (const run of lab) {
      await el(`[data-branch=${run.branch}]`).click();
      await el(`[data-scene=${run.scene}]`).click();
      const visible = el('[data-run]:visible');
      assert.equal(await visible.count(), 1);
      await visible.locator('summary').click();
      assert((await visible.innerText()).includes(run.command));
      assert((await visible.innerText()).includes(run.field));
      assert.equal(await el(`[data-branch=${run.peer}] .response`).textContent(), '200 /health');
      assert.equal(
        await el(`[data-branch=${run.branch}] .response`).textContent(),
        `${run[run.branch].response.status} ${run[run.branch].response.path}`,
      );
      await shot(run.branch + '-' + run.scene);
    }
    await el('.action').click();
    assert.equal(page.url(), base + 'docs/');
    await page.goBack();
    await page.reload();
    await el('.primary').click();
    assert.equal(page.url(), base + 'docs/install/');
    assert.equal(await el('#powershell, #shell, #archives').count(), 0);
    await shot('install');
    await open('v0.2.1/docs/install/');
    for (const os of ['windows', 'darwin', 'linux'])
      for (const cpu of ['amd64', 'arm64']) {
        await el('[name=os]').selectOption(os);
        await el('[name=cpu]').selectOption(cpu);
        assert.equal(await el('article:visible').count(), 1);
        assert((await el('article:visible > a').textContent()).includes(`${os}_${cpu}`));
      }
    for (const [name, path] of Object.entries({
      quickstart: '',
      cleanup: '#cleanup',
      guides: 'guides/',
      agents: 'agents/',
      cli: 'reference/',
      toml: 'reference/config/',
      fields: 'reference/json/trace/',
      trouble: 'troubleshooting/',
      limits: 'limits/',
      news: 'whats-new/',
      version: 'whats-new/v0.2.0/',
    })) {
      await open('docs/' + path);
      await shot(name);
      if (process.env.AUDIT) {
        const { violations } = await new AxeBuilder({ page })
          .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
          .analyze();
        for (const v of violations) errors.push([name, v.id, v.nodes[0].target, v.nodes[0].failureSummary]);
      }
      if (name === 'quickstart') {
        assert.deepEqual(
          await el('.topic-heading').allTextContents(),
          ['Get started', 'Guides', 'Reference', 'Releases'],
          'Sidebar shows the four topic groups',
        );
        assert.equal(
          await el('.sidebar nav a').count(),
          11,
          'Sidebar keeps all 11 topic links',
        );
        if (width < 940) {
          assert.equal(await el('.topics-drawer').evaluate((d) => d.open), false, 'Mobile Guide topics starts folded');
          await el('.topics-toggle').click();
          assert.equal(await el('.topics-drawer').evaluate((d) => d.open), true, 'Mobile Guide topics opens on click');
          await el('.topics-toggle').click();
          assert.equal(await el('.topics-drawer').evaluate((d) => d.open), false, 'Mobile Guide topics folds again');
        }
        const beforeY = (await el('#before').boundingBox()).y;
        const safetyY = (await el('.callout').first().boundingBox()).y;
        const step1Y = (await el('#step-1').boundingBox()).y;
        assert(beforeY < safetyY && safetyY < step1Y, 'Prerequisites and safety appear before step 1');
        assert.equal(await el('#step-1').evaluate((d) => d.open), true, 'Step 1 opens initially');
        assert.equal(await el('#guide-steps > details.step[open]').count(), 1, 'Only step 1 opens initially');
        assert.equal(await el('#guide-steps > details.step').count(), 10, 'All 10 steps exist');
        await el('.copy').first().click();
        assert.equal(
          (await page.evaluate(() => navigator.clipboard.readText())).replaceAll('\r\n', '\n'),
          await el('[data-copy]').first().textContent(),
        );
        await el('#step-8 > summary').click();
        assert.equal(await el('#step-1').evaluate((d) => d.open), true, 'Opening step 8 keeps step 1 open');
        assert.equal(await el('#step-8').evaluate((d) => d.open), true, 'Step 8 opens');
        const toggle = el('[data-steps-toggle]');
        await toggle.focus();
        await toggle.click();
        assert.equal(await el('#guide-steps > details.step[open]').count(), 10, 'Expand all opens all 10 steps');
        assert.equal(await toggle.textContent(), 'Collapse all');
        assert.equal(await toggle.evaluate((b) => document.activeElement === b), true, 'Expand all preserves focus');
        await toggle.click();
        assert.equal(await el('#guide-steps > details.step[open]').count(), 0, 'Collapse all closes all 10 steps');
        assert.equal(await toggle.textContent(), 'Expand all');
        // The approved docs layout: / opens search with the field ready for typing.
        await page.keyboard.press('/');
        await page.waitForURL(base + 'docs/search/#q');
        await page.waitForFunction(() => document.activeElement?.name === 'q');
        await open('docs/#step-5');
        assert.equal(await el('#step-5').evaluate((d) => d.open), true, 'Deep link opens folded step 5');
        assert(await el('#cleanup').isVisible(), 'Optional cleanup stays visible');
      }
      if (name === 'limits') {
        await el('[name=version]').selectOption('v0.2.0');
        assert.equal(await el('article:visible').count(), 53);
        await el('[name=category]').selectOption('Distribution');
        assert((await el('article:visible').count()) > 0);
      }
      if (name === 'news') {
        assert.equal(await el('article:visible').count(), totalChanges);
        await el('[name=version]').selectOption('v0.2.0');
        assert.equal(await el('article:visible').count(), 13);
        await el('[name=category]').selectOption('Maintenance');
        assert.equal(await el('article:visible').count(), 1);
        await el('[name=text]').fill('zzzzzzzz');
        assert.equal(await el('article:visible').count(), 0);
        await el('#filters button').click();
        assert.equal(await el('article:visible').count(), totalChanges);
        await checkArchive();
      }
    }
    if (width < 940) await el('#menu').click();
    await el('#theme').click();
    assert.notEqual(
      await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
      colorScheme,
    );
    if (width < 940) await el('#menu').click();
    for (const term of ['preview_state', '--limit', 'LIVE_KEY_BLOCKED', 'zzzzzzzz']) {
      await open('v0.2.0/docs/search/?q=' + term);
      await page.waitForFunction(() =>
        /Showing|No results|unavailable/.test(document.querySelector('#feedback').textContent),
      );
      const results = el('#results a');
      console.log(
        width,
        term,
        await el('#feedback').textContent(),
        await results
          .first()
          .getAttribute('href', { timeout: 500 })
          .catch(() => null),
      );
      await shot('search-' + term);
      if (term === 'zzzzzzzz') {
        assert.match(await el('#feedback').textContent(), /No results/);
        continue;
      }
      assert((await results.count()) > 0);
      if (term === '--limit')
        assert.match(await results.first().getAttribute('href'), /reference\/#trace-limit$/);
      await Promise.all([
        page.waitForURL((url) => url.href.startsWith(base + 'v0.2.0/')),
        results.first().click(),
      ]);
      await page.reload();
      if (new URL(page.url()).hash)
        assert(
          await page.evaluate(() => !!document.getElementById(decodeURIComponent(location.hash.slice(1)))),
        );
    }
    for (const release of releases) {
      await open(`docs/whats-new/${release.version}/`);
      assert.equal(
        (await el('#comparison').textContent()).trim(),
        release.previous ? `${release.previous} → ${release.version}` : 'No earlier release to compare',
      );
      const label = await el('[data-release] h2').innerText();
      assert(
        label.includes(
          release.prerelease ? 'Prerelease' : release.version === stable ? 'Latest stable' : 'Historical',
        ),
      );
      // Readers see what was fixed: a v0.3.0 first fix is marked on its own note only, though its
      // commit can also carry notes for added features.
      if (release.version === 'v0.3.0')
        assert.deepEqual(
          await page.evaluate(() =>
            [...document.querySelectorAll('article[id^="v0.3.0-"]')]
              .filter((a) => [...a.querySelectorAll(':scope > p > a')].some((l) => l.textContent.trim() === 'Fixed in v0.3.0'))
              .map((a) => a.id.slice('v0.3.0-'.length))
              .sort(),
          ),
          [
            'commented-live-keys',
            'exec-keeps-preview-awake',
            'orphaned-services',
            'plain-mail-settings',
            'repeated-live-keys',
            'windows-daemon-git-interrupted',
            'writable-generated-dependencies',
          ],
        );
    }
    await open('docs/reference/#trace');
    if (width < 940) await el('#menu').click();
    await el('.versions summary').click();
    await el('[data-edition][href*="v0.2.0"]').click();
    assert.equal(page.url(), base + 'v0.2.0/docs/reference/#trace');
    await open('404.html');
    assert.equal(await el('h1').textContent(), 'Page not found');
    await open('docs/reference/');
    await el('a[href*="scene=boom"]').click();
    await el('[data-run=auth-boom]:visible').waitFor();
    await context.close();
  }
  // The approved release plan: the current release and guide pages hold at 320 and 1440 wide in both themes.
  for (const colorScheme of ['light', 'dark']) {
    const context = await browser.newContext({ colorScheme, reducedMotion: 'reduce' });
    const page = await context.newPage();
    page.on('pageerror', (e) => errors.push(e.message));
    for (const width of [320, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      for (const path of [
        '', 'guides/', 'agents/', 'install/', 'reference/', 'troubleshooting/', 'limits/',
        'whats-new/', `whats-new/${releases[0].version}/`,
      ]) {
        const name = `${path || 'quickstart'} at ${width} ${colorScheme}`;
        assert((await page.goto(base + 'docs/' + path)).ok(), name);
        await page.locator('html.enhanced').waitFor();
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0, `Sideways scroll: ${name}`);
        if (process.env.SHOTS) {
          const slug = path.replaceAll('/', '-') || 'quickstart-';
          await page.screenshot({ path: join(process.env.SHOTS, `${slug}${width}-${colorScheme}.png`) });
        }
      }
    }
    await context.close();
  }
  await checkInstall(browser, base, stable, guides[stable].installers);
  await checkHome(browser, base, lab);
  await checkDesign(browser, base);
  const plain = await browser.newPage({ javaScriptEnabled: false, viewport: { width: 340, height: 760 } });
  for (const [path, selector, count] of [
    ['', '[data-run]', 6],
    ['docs/install/', '.command', 8],
    ['v0.2.1/docs/install/', 'article', 6],
    ['docs/whats-new/', 'article', totalChanges],
    ['docs/search/', '.tiles a', 10],
  ]) {
    await plain.goto(base + path);
    assert.equal(await plain.locator(selector + ':visible').count(), count);
    assert(await plain.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  assert.deepEqual(errors, []);
  console.log('Desktop, mobile and no-script journeys passed');
} finally {
  await browser.close();
  await server.stop();
}
