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
