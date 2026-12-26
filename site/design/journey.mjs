// What the approved redesign plan asks of the built home page (ARBO website redesign, "Done when"
// and the eight chapters): the recorded replay's facts, sleep at 15 minutes, a first screen that
// holds the controls and their result, every state readable without JavaScript or motion, no
// sideways scroll, a visible focus ring and the visitor's install method.
import assert from 'node:assert/strict';

// Typed from the recorded run, so a change to the replay has to be deliberate. The database names
// come from the capture itself: a worktree's slug follows the path it was recorded at.
const replayOf = (lab) => {
  const name = (branch) =>
    lab.find((run) => run.branch === branch && run.scene === 'health')[branch].status.database.name;
  const [auth, billing] = [name('auth'), name('billing')];
  const slug = (database) => database.replace(/\.sqlite$/, '');
  return [
    ['auth', 'health', '200 /health', `auth answers from its own database, ${auth}.`],
    ['auth', 'boom', '500 /boom', 'auth failed at server.js:68. billing still answers 200.'],
    ['auth', 'mail', '200 /send-mail', `auth caught “Welcome from ${slug(auth)}”. billing has no mail.`],
    ['billing', 'health', '200 /health', `billing answers from its own database, ${billing}.`],
    ['billing', 'boom', '500 /boom', 'billing failed at server.js:68. auth still answers 200.'],
    ['billing', 'mail', '200 /send-mail', `billing caught “Welcome from ${slug(billing)}”. auth has no mail.`],
  ];
};
const widths = [1920, 1440, 1000, 768, 480, 390, 340, 320];
const agents = {
  'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36': 'Windows',
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15': 'macOS and Linux',
  'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36': 'macOS and Linux',
  'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15': 'Any (npm)',
};

async function visit(browser, base, options) {
  const context = await browser.newContext(options);
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  await page.goto(base);
  if (options.javaScriptEnabled !== false) await page.locator('html.enhanced').waitFor();
  return { context, page };
}

const sideways = (page) => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
const opacities = (page, selector) =>
  page.locator(selector).evaluateAll((els) => els.map((e) => getComputedStyle(e).opacity));

// With no motion or no script the pull-apart chapter rests on its final state.
async function assertSeparated(page, label) {
  const separated = await opacities(page, '#separate .new');
  assert(separated.length && separated.every((o) => o === '1'), `${label}: separated values show`);
  assert((await opacities(page, '#separate .old')).every((o) => o === '0'), `${label}: shared values are gone`);
  assert.deepEqual(await opacities(page, '#separate .steps3 li'), ['1', '1', '1'], `${label}: all three captions show`);
}

export async function checkHome(browser, base, lab) {
  const replay = replayOf(lab);
  {
    const { context, page } = await visit(browser, base, { viewport: { width: 1280, height: 860 } });
    for (const [branch, scene, response, sentence] of replay) {
      await page.locator(`button[data-branch=${branch}]`).click();
      await page.locator(`button[data-scene=${scene}]`).click();
      // The result lands when the request has run up the wire.
      await page.locator(`[data-run=${branch}-${scene}]:visible`).waitFor();
      assert.equal(await page.locator(`button[data-branch=${branch}] .response`).textContent(), response);
      assert.equal((await page.locator('#lab .hit:visible').innerText()).trim(), sentence);
      const red = await page.locator('#lab .cell:has(.prism.bad) button[data-branch]').evaluateAll((b) => b.map((e) => e.dataset.branch));
      assert.deepEqual(red, scene === 'boom' ? [branch] : [], `${branch} ${scene}: only the broken branch turns red`);
    }

    const top = () => page.evaluate(() => document.querySelector('#separate').getBoundingClientRect().top + scrollY);
    const length = await page.evaluate(() => document.querySelector('#separate').offsetHeight - innerHeight);
    for (const [at, mode] of [[0, 'shared'], [1, 'isolated']]) {
      await page.evaluate((y) => scrollTo(0, y), (await top()) + length * at);
      await page.locator(`#separate[data-mode=${mode}]`).waitFor();
    }

    for (const [minutes, state, asleep] of [[14, 'auth is awake', 0], [15, 'auth is asleep', 1]]) {
      await page.locator('#idle').fill(String(minutes));
      assert.equal(await page.locator('.dial .state').textContent(), state);
      assert.equal(await page.locator('.bed .prism.asleep').count(), asleep);
    }
    await page.locator('[data-wake]').click();
    assert.equal(await page.locator('#idle').inputValue(), '0');
    assert.equal(await page.locator('.dial .state').textContent(), 'auth is awake');

    await page.reload();
    await page.locator('html.enhanced').waitFor();
    let stops = 0;
    for (; stops < 60; stops++) {
      await page.keyboard.press('Tab');
      const focus = await page.evaluate(() => {
        const el = document.activeElement;
        if (el === document.body) return null;
        const style = getComputedStyle(el);
        return { name: el.outerHTML.slice(0, 80), ring: style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) >= 2 };
      });
      if (!focus) break;
      assert(focus.ring, `No focus ring: ${focus.name}`);
    }
    // WebKit leaves links out of the plain Tab order, as Safari does.
    assert(stops > 10, `Keyboard reached only ${stops} controls`);
    await context.close();
  }

  for (const [width, height] of [[1280, 720], [390, 800]]) {
    const { context, page } = await visit(browser, base, { viewport: { width, height }, reducedMotion: 'reduce' });
    for (const selector of ['#lab .dock', '#lab .hit:visible', '#lab summary:visible']) {
      const box = await page.locator(selector).boundingBox();
      assert(box.y + box.height <= height, `${selector} is below the first ${width}×${height} screen`);
    }
    await context.close();
  }

  for (const colorScheme of ['light', 'dark']) {
    const { context, page } = await visit(browser, base, { viewport: { width: 1280, height: 900 }, colorScheme, reducedMotion: 'reduce' });
    await assertSeparated(page, `${colorScheme} with reduced motion`);
    for (const width of widths) {
      await page.setViewportSize({ width, height: 800 });
      assert.equal(await sideways(page), 0, `Sideways scroll at ${width} ${colorScheme}`);
    }
    await context.close();
  }

  {
    const { context, page } = await visit(browser, base, { viewport: { width: 340, height: 760 }, javaScriptEnabled: false });
    assert.deepEqual(
      (await page.locator('#lab .hit:visible').allInnerTexts()).map((t) => t.trim()),
      replay.map(([, , , sentence]) => sentence),
    );
    assert.equal(await page.locator('[data-method]:visible').count(), 3);
    assert.equal(await page.locator('.dial:visible').count(), 0, 'The dial needs the script');
    await assertSeparated(page, 'without JavaScript');
    assert.equal(await sideways(page), 0, 'Sideways scroll without JavaScript');
    await context.close();
  }

  for (const [userAgent, tab] of Object.entries(agents)) {
    const { context, page } = await visit(browser, base, { userAgent });
    assert.equal((await page.locator('[role=tab][aria-selected=true]').textContent()).trim(), tab, userAgent);
    assert.equal(await page.locator('[data-method]:visible').count(), 1);
    await context.close();
  }
}
