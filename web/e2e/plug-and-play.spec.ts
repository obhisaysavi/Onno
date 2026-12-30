import { expect, test } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import { PnPHubHandle, startPnPHub } from './pnp-helper.mjs';

let hub: PnPHubHandle | null = null;

test.beforeAll(async () => {
  hub = await startPnPHub();
});

test.afterAll(async () => {
  if (hub) {
    await hub.stop();
    hub = null;
  }
});

test('passwordless onboarding checklist, sharing, QR, tabs, desktop & phone WCAG AA', async ({ browser }) => {
  if (!hub) throw new Error('Hub failed to start');

  // Desktop 1440x900 Light
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();

  // Unauthenticated view shows passwordless onno open screen (no password input).
  await page.goto(hub.hubURL);
  await expect(page.getByRole('heading', { name: /Open/i })).toBeVisible();
  await expect(page.locator('input[type="password"]')).toHaveCount(0);

  // Open via single-use link -> lands on Getting started checklist.
  await page.goto(hub.mintOpenURL());
  await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await expect(page.getByText('1. Connect your agent')).toBeVisible();
  await expect(page.getByText('2. Add your files')).toBeVisible();
  await expect(page.getByText('3. Share with another PC or phone')).toBeVisible();

  await page.screenshot({ path: hub.shotPath('desktop-checklist-light.png'), fullPage: true });
  const axeLight = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axeLight.violations).toEqual([]);

  // Navigate to Sharing tab -> open Add a person or PC, open Phone QR.
  await page.getByRole('button', { name: /Sharing/i }).first().click();
  await expect(page.getByRole('heading', { name: /Share/i })).toBeVisible();

  await page.getByRole('button', { name: /Add a person or PC/i }).click();
  await page.getByLabel(/Name \(person or PC\)/i).fill('Second PC');
  await page.getByRole('button', { name: /Create invite command/i }).click();
  await expect(page.getByText(/Windows \(PowerShell\)/i)).toBeVisible();
  await expect(page.getByText(/macOS & Linux/i)).toBeVisible();
  await page.screenshot({ path: hub.shotPath('desktop-invite-modal.png'), fullPage: true });
  await page.getByRole('button', { name: 'Done' }).click();

  await page.getByRole('button', { name: /Open on a phone/i }).click();
  await expect(page.getByRole('img', { name: /Single-use phone login QR code/i })).toBeVisible();
  await page.screenshot({ path: hub.shotPath('desktop-phone-qr.png'), fullPage: true });
  await page.keyboard.press('Escape');

  // Visit Things to try & Tools tabs.
  await page.getByRole('button', { name: /Things to try/i }).first().click();
  await expect(page.getByRole('heading', { name: 'Things to try' })).toBeVisible();
  await page.getByRole('button', { name: /^Tools$/i }).first().click();
  await expect(page.getByRole('heading', { name: 'Tools', exact: true })).toBeVisible();
  await expect(page.getByRole('cell', { name: 'get_skill' })).toBeVisible();

  // Switch to Dark theme & check axe.
  await page.getByRole('button', { name: /Switch to dark theme/i }).click();
  await page.getByRole('button', { name: /Getting started/i }).first().click();
  await page.screenshot({ path: hub.shotPath('desktop-checklist-dark.png'), fullPage: true });
  const axeDark = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axeDark.violations).toEqual([]);

  await ctx.close();

  // Phone 390x844 Light
  const phoneCtx = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const phonePage = await phoneCtx.newPage();
  await phonePage.goto(hub.mintOpenURL());
  await expect(phonePage.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await phonePage.screenshot({ path: hub.shotPath('phone-checklist-light.png'), fullPage: true });
  const axePhone = await new AxeBuilder({ page: phonePage }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axePhone.violations).toEqual([]);
  await phoneCtx.close();
});

test('invalid login_code URL shows visible error banner instead of silent failure', async ({ browser }) => {
  if (!hub) throw new Error('Hub failed to start');

  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();

  await page.goto(`${hub.hubURL}/?login_code=INVALID_EXPIRED_CODE`);
  const alert = page.getByRole('alert');
  await expect(alert).toBeVisible();
  await expect(alert).toContainText(/invalid|expired|already used/i);
  await ctx.close();
});

test('phone-width 375px Sharing actions fit within viewport without horizontal clipping', async ({ browser }) => {
  if (!hub) throw new Error('Hub failed to start');

  const ctx = await browser.newContext({ viewport: { width: 375, height: 812 } });
  const page = await ctx.newPage();

  await page.goto(hub.mintOpenURL());
  await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();

  // Seed one connected agent token so the Sharing table renders an action row.
  const created = await page.evaluate(async () => {
    const csrf = sessionStorage.getItem('onno-csrf') ?? '';
    const res = await fetch('/api/v1/tokens', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Onno-CSRF': csrf },
      body: JSON.stringify({
        label: 'Mobile Test Agent',
        token_type: 'agent',
        actor_type: 'agent',
        actor_name: 'MobileTest',
        grants: [{ path_prefix: '/shared', mode: 'read' }],
      }),
    });
    return res.status;
  });
  expect(created).toBe(201);

  await page.getByRole('button', { name: /Turn on sharing & invite/i }).click();
  await expect(page.getByRole('heading', { name: /People, PCs & agents/i })).toBeVisible();

  const revokeBtn = page.getByRole('button', { name: /Revoke/i }).first();
  await expect(revokeBtn).toBeVisible();
  const box = await revokeBtn.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x + box!.width).toBeLessThanOrEqual(375);

  await ctx.close();
});

test('Sharing Revoke asks for confirmation before revoking access', async ({ browser }) => {
  if (!hub) throw new Error('Hub failed to start');

  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();

  await page.goto(hub.mintOpenURL());
  await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();

  const created = await page.evaluate(async () => {
    const csrf = sessionStorage.getItem('onno-csrf') ?? '';
    const res = await fetch('/api/v1/tokens', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Onno-CSRF': csrf },
      body: JSON.stringify({
        label: 'Revoke Confirm Agent',
        token_type: 'agent',
        actor_type: 'agent',
        actor_name: 'RevokeConfirm',
        grants: [{ path_prefix: '/', mode: 'read' }],
      }),
    });
    return res.status;
  });
  expect(created).toBe(201);

  await page.getByRole('button', { name: /Sharing/i }).first().click();
  const row = page.locator('tr', { hasText: 'Revoke Confirm Agent' });
  await expect(row).toBeVisible();

  // First click opens confirmation dialog and does NOT revoke immediately.
  await row.getByRole('button', { name: /^Revoke$/i }).click();
  const dialog = page.getByRole('dialog', { name: /Revoke access/i });
  await expect(dialog).toBeVisible();

  // Keyboard focus must stay trapped inside the dialog across Tab / Shift+Tab.
  for (let i = 0; i < 6; i++) {
    await page.keyboard.press('Tab');
    const inside = await page.evaluate(() => {
      const dlg = document.querySelector('[role="dialog"]');
      return Boolean(dlg && document.activeElement && dlg.contains(document.activeElement));
    });
    expect(inside).toBe(true);
  }
  await page.keyboard.press('Shift+Tab');
  const insideShift = await page.evaluate(() => {
    const dlg = document.querySelector('[role="dialog"]');
    return Boolean(dlg && document.activeElement && dlg.contains(document.activeElement));
  });
  expect(insideShift).toBe(true);

  // Accidental backdrop click must NOT close the dialog.
  await dialog.click({ position: { x: 8, y: 8 } });
  await expect(dialog).toBeVisible();

  // Pressing Escape closes the dialog without revoking.
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(row).toBeVisible();

  // Cancel button also closes without revoking.
  await row.getByRole('button', { name: /^Revoke$/i }).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: /Cancel/i }).click();
  await expect(dialog).toBeHidden();
  await expect(row).toBeVisible();

  // Confirming inside the dialog revokes access.
  await row.getByRole('button', { name: /^Revoke$/i }).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: /Revoke access/i }).click();
  await expect(page.getByText(/Access revoked immediately/i)).toBeVisible();
  await expect(row).toHaveCount(0);

  await ctx.close();
});

test('upload tray does not cover View all history button in file preview', async ({ browser }) => {
  if (!hub) throw new Error('Hub failed to start');

  const ctx = await browser.newContext({ viewport: { width: 1280, height: 760 } });
  const page = await ctx.newPage();

  await page.goto(hub.mintOpenURL());
  await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await page.getByRole('button', { name: /Open Files/i }).click();

  // Upload a file via the hidden file input so the upload tray stays visible.
  const buf = (globalThis as unknown as { Buffer: { from(s: string): never } }).Buffer.from('hello tray test');
  await page.setInputFiles('input[type="file"]', {
    name: 'tray-overlap-check.txt',
    mimeType: 'text/plain',
    buffer: buf,
  });

  const tray = page.getByRole('complementary', { name: /Upload progress/i });
  await expect(tray).toBeVisible();
  await expect(tray).toContainText('Synced to hub');

  // Open the uploaded file preview while the upload tray is still visible.
  await page.locator('main').getByText('tray-overlap-check.txt').first().click();
  const historyBtn = page.getByRole('button', { name: /View all history/i });
  await expect(historyBtn).toBeVisible();

  const trayBox = await tray.boundingBox();
  const btnBox = await historyBtn.boundingBox();
  expect(trayBox).not.toBeNull();
  expect(btnBox).not.toBeNull();

  // Upload tray must stay clear of the right-hand inspector column (View all history) at any scroll/viewport height.
  expect(trayBox!.x + trayBox!.width).toBeLessThanOrEqual(btnBox!.x);

  // Confirm View all history can be clicked directly without dismissing the tray.
  await historyBtn.click();
  await expect(page.getByText(/Rev 1/i).first()).toBeVisible();

  await ctx.close();

  // Phone 375x812: upload tray must NOT collapse to 0px width.
  const mobCtx = await browser.newContext({ viewport: { width: 375, height: 812 } });
  const mobPage = await mobCtx.newPage();
  await mobPage.goto(hub.mintOpenURL());
  await expect(mobPage.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await mobPage.getByRole('button', { name: /Open Files/i }).click();
  await mobPage.setInputFiles('input[type="file"]', {
    name: 'tray-mobile-check.txt',
    mimeType: 'text/plain',
    buffer: buf,
  });
  const mobTray = mobPage.getByRole('complementary', { name: /Upload progress/i });
  await expect(mobTray).toBeVisible();
  const mobTrayBox = await mobTray.boundingBox();
  expect(mobTrayBox).not.toBeNull();
  expect(mobTrayBox!.width).toBeGreaterThanOrEqual(300);
  await mobCtx.close();
});
