import { expect, test } from '@playwright/test';
import { SiteServerHandle, startSiteServer } from './site-helper.mjs';

let site: SiteServerHandle | null = null;

test.beforeAll(async () => {
  site = await startSiteServer();
});

test.afterAll(async () => {
  if (site) {
    await site.stop();
    site = null;
  }
});

test('bottom CTA banner has dark contrast scrim for legible white text', async ({ browser }) => {
  if (!site) throw new Error('Site server failed to start');

  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  await page.goto(site.siteURL);

  const bgImage = await page.locator('#night .night-ui').evaluate((el) => getComputedStyle(el).backgroundImage);
  expect(bgImage).toContain('linear-gradient');

  await ctx.close();
});

test('desktop nav hides redundant menu button while mobile keeps it', async ({ browser }) => {
  if (!site) throw new Error('Site server failed to start');

  const deskCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const deskPage = await deskCtx.newPage();
  await deskPage.goto(site.siteURL);
  await expect(deskPage.locator('#menuBtn')).toBeHidden();
  await expect(deskPage.locator('.nav-right a', { hasText: 'Features' })).toBeVisible();
  await expect(deskPage.locator('.nav-right a', { hasText: 'GitHub' })).toBeVisible();
  await expect(deskPage.locator('.nav-right a', { hasText: 'Get Started' })).toBeVisible();
  await deskCtx.close();

  const mobCtx = await browser.newContext({ viewport: { width: 375, height: 812 } });
  const mobPage = await mobCtx.newPage();
  await mobPage.goto(site.siteURL);
  await expect(mobPage.locator('#menuBtn')).toBeVisible();
  await mobPage.locator('#menuBtn').click();
  await expect(mobPage.locator('#menuPanel')).toBeVisible();
  await expect(mobPage.locator('#menuPanel a', { hasText: 'Features' })).toBeVisible();
  await mobCtx.close();
});
