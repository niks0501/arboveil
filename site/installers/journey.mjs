import assert from 'node:assert/strict';

// Installation guide contract: current and latest pages offer only package managers; pinned older records keep direct commands.
export async function checkInstall(browser, base, stable, { powershell, shell }) {
  const commands = [
    'scoop bucket add arboveil https://github.com/niks0501/scoop-arboveil',
    'scoop install arboveil/arboveil', 'scoop update arboveil',
    'brew install niks0501/arboveil/arboveil', 'brew upgrade niks0501/arboveil/arboveil',
    'npm install -g @niks0501/arboveil', 'npm update -g @niks0501/arboveil',
    'arboveil --version',
    'scoop uninstall arboveil', 'brew uninstall niks0501/arboveil/arboveil',
    'npm uninstall -g @niks0501/arboveil',
  ];
  const latestCommands = commands.filter(c => !c.includes(' update ') && !c.includes(' upgrade '));
  for (const width of [1280, 390, 340]) {
    const page = await browser.newPage({ viewport: { width, height: 844 }, javaScriptEnabled: width !== 340,
      permissions: ['clipboard-write', 'clipboard-read'], reducedMotion: 'reduce' });
    try {
      await page.goto(base + 'docs/install/');
      const rows = page.locator('.command');
      await page.locator('details:has(.command) summary').click({ timeout: 3000 });
      assert.deepEqual(await rows.locator('pre:visible').allTextContents(), commands);
      assert.equal(await page.locator('#powershell, #shell, #archives').count(), 0);
      assert(!(await page.textContent('main')).includes(powershell.install));
      assert(!(await page.textContent('main')).includes(shell.install));
      if (width === 340) continue;
      for (const [i, expected] of commands.entries()) {
        const row = rows.nth(i);
        const label = await row.locator('pre').getAttribute('data-copy');
        await page.getByRole('button', { name: `Copy ${label}`, exact: true }).click();
        await row.getByText('Copied', { exact: true }).waitFor();
        assert.equal(await page.evaluate(() => navigator.clipboard.readText()), expected);
      }
      await page.route(base + 'docs/install/', async route => {
        const response = await route.fetch();
        await route.fulfill({ response, headers: { ...response.headers(), 'permissions-policy': 'clipboard-write=()' } });
      });
      await page.reload();
      await rows.first().getByRole('button').click();
      await rows.first().getByText('Select and copy manually').waitFor({ timeout: 3000 });
      assert.equal(await page.evaluate(() => getSelection().toString()), commands[0]);
      await page.goto(`${base}${stable}/docs/install/`);
      assert.equal(await page.locator('.command pre[data-copy^="Update"]').count(), 0);
      assert.equal(await page.locator('#powershell, #shell, #archives').count(), 0);
      await page.locator('details:has(.command) summary').click({ timeout: 3000 });
      assert.deepEqual(await page.locator('.command pre:visible').allTextContents(), latestCommands);
      assert.equal(await page.getByText('Use current stable').evaluate(a => a.href), base + 'docs/install/');
      await page.goto(`${base}v0.2.1/docs/install/`);
      assert.equal(await page.locator('#powershell, #shell, #archives').count(), 3);
      assert.equal(await page.locator('.command pre[data-copy^="Install · Windows · PowerShell"]').count(), 1);
      assert.equal(await page.locator('.command pre[data-copy^="Install · Linux, servers & macOS · POSIX shell"]').count(), 1);
    } finally {
      await page.close();
    }
  }
}
