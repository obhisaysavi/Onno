import { test, expect } from '@playwright/test';

test('renders Onno shell', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Onno' })).toBeVisible();
});
