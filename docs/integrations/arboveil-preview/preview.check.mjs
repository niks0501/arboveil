import { test, expect } from '@playwright/test';

test('the assigned preview serves this change', async ({ page, baseURL }) => {
  expect(baseURL).toBe(process.env.ARBOVEIL_ORIGIN);
  await page.goto('/');
  expect(new URL(page.url()).origin).toBe(baseURL);
  await expect(page.locator('h1')).toHaveText(process.env.PREVIEW_HEADING);
});
