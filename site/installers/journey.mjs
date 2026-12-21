import assert from 'node:assert/strict';

// Installation guide contract: the clipboard must contain only the requested runnable command.
export async function checkInstall(browser, base, stable, { powershell, shell }) {
  const commands = [
    powershell.install, powershell.update, String.raw`$env:Path = "$env:LOCALAPPDATA\Arboveil\bin;$env:Path"`,
    shell.install, shell.update, 'export PATH="$HOME/.local/bin:$PATH"',
    'scoop bucket add arboveil https://github.com/niks0501/scoop-arboveil',
    'scoop install arboveil/arboveil', 'scoop update arboveil',
    'brew install niks0501/arboveil/arboveil', 'brew upgrade niks0501/arboveil/arboveil',
    'npm install -g @niks0501/arboveil', 'npm update -g @niks0501/arboveil',
    'arboveil --version', powershell.uninstall, shell.uninstall,
    'scoop uninstall arboveil', 'brew uninstall niks0501/arboveil/arboveil',
    'npm uninstall -g @niks0501/arboveil',
  ];
  for (const width of [1280, 390, 340]) {
    const page = await browser.newPage({ viewport: { width, height: 844 }, javaScriptEnabled: width !== 340,
      permissions: ['clipboard-write', 'clipboard-read'], reducedMotion: 'reduce' });
    try {
      await page.goto(base + 'docs/install/');
      const rows = page.locator('.command');
      await page.locator('details:has(.command) summary').click({ timeout: 3000 });
      assert.deepEqual(await rows.locator('pre:visible').allTextContents(), commands);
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
      assert.equal(await page.evaluate(() => getSelection().toString()), powershell.install);
      await page.goto(`${base}${stable}/docs/install/`);
      assert.equal(await page.locator('.command pre[data-copy^="Update"]').count(), 0);
      assert.equal(await page.getByText('Use current stable').evaluate(a => a.href), base + 'docs/install/');
    } finally {
      await page.close();
    }
  }
}
