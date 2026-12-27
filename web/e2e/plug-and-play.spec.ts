import { expect, test } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import { execFileSync, spawn, ChildProcess } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import net from 'node:net';

async function getFreePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
    srv.on('error', reject);
  });
}

async function waitForHealth(url: string, timeoutMs = 15000): Promise<void> {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    try {
      const res = await fetch(`${url}/api/v1/health`);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error(`Hub did not become healthy at ${url}`);
}

const repoRoot = path.resolve(process.cwd(), '..');
const onnoBin = path.join(repoRoot, 'bin', process.platform === 'win32' ? 'onno.exe' : 'onno');
const shotDir = process.env.ONNO_SCREENSHOT_DIR || path.join(os.tmpdir(), 'onno-pnp-shots');

let hubProc: ChildProcess | null = null;
let tmpDir = '';
let hubURL = '';
let cfgPath = '';

test.beforeAll(async () => {
  fs.mkdirSync(shotDir, { recursive: true });
  tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'onno-pnp-e2e-'));
  const dataDir = path.join(tmpDir, 'data');
  cfgPath = path.join(tmpDir, 'client.json');
  const syncDir = path.join(tmpDir, 'sync');
  const port = await getFreePort();
  hubURL = `http://127.0.0.1:${port}`;

  execFileSync(onnoBin, [
    'setup',
    '--data-dir',
    dataDir,
    '--listen',
    `127.0.0.1:${port}`,
    '--config',
    cfgPath,
    '--sync-dir',
    syncDir,
    '--no-open',
    '--no-service',
    '--no-start',
  ]);

  hubProc = spawn(onnoBin, [
    'hub',
    '--listen',
    `127.0.0.1:${port}`,
    '--data-dir',
    dataDir,
    '--local-http',
  ]);
  await waitForHealth(hubURL);
});

test.afterAll(async () => {
  if (hubProc) {
    const exitPromise = new Promise<void>((resolve) => hubProc!.once('exit', () => resolve()));
    hubProc.kill();
    await Promise.race([exitPromise, new Promise((r) => setTimeout(r, 3000))]);
    hubProc = null;
  }
  if (tmpDir) {
    try {
      fs.rmSync(tmpDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
    } catch {
      // ignore Windows temp cleanup races
    }
  }
});

function mintOpenURL(): string {
  return execFileSync(onnoBin, ['open', '--config', cfgPath, '--no-browser'], {
    encoding: 'utf8',
  }).trim();
}

test('passwordless onboarding checklist, sharing, QR, tabs, desktop & phone WCAG AA', async ({ browser }) => {
  // Desktop 1440x900 Light
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();

  // Unauthenticated view shows passwordless onno open screen (no password input).
  await page.goto(hubURL);
  await expect(page.getByRole('heading', { name: /Open/i })).toBeVisible();
  await expect(page.locator('input[type="password"]')).toHaveCount(0);

  // Open via single-use link -> lands on Getting started checklist.
  const openURL = mintOpenURL();
  await page.goto(openURL);
  await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await expect(page.getByText('1. Connect your agent')).toBeVisible();
  await expect(page.getByText('2. Add your files')).toBeVisible();
  await expect(page.getByText('3. Share with another PC or phone')).toBeVisible();

  await page.screenshot({ path: path.join(shotDir, 'desktop-checklist-light.png'), fullPage: true });
  const axeLight = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axeLight.violations).toEqual([]);

  // Navigate to Sharing tab -> turn on LAN sharing, open Add a person or PC, open Phone QR.
  await page.getByRole('button', { name: /Sharing/i }).first().click();
  await expect(page.getByRole('heading', { name: /Share/i })).toBeVisible();

  await page.getByRole('button', { name: /Add a person or PC/i }).click();
  await page.getByLabel(/Name \(person or PC\)/i).fill('Second PC');
  await page.getByRole('button', { name: /Create invite command/i }).click();
  await expect(page.getByText(/Windows \(PowerShell\)/i)).toBeVisible();
  await expect(page.getByText(/macOS & Linux/i)).toBeVisible();
  await page.screenshot({ path: path.join(shotDir, 'desktop-invite-modal.png'), fullPage: true });
  await page.getByRole('button', { name: 'Done' }).click();

  await page.getByRole('button', { name: /Open on a phone/i }).click();
  await expect(page.getByRole('img', { name: /Single-use phone login QR code/i })).toBeVisible();
  await page.screenshot({ path: path.join(shotDir, 'desktop-phone-qr.png'), fullPage: true });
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
  await page.screenshot({ path: path.join(shotDir, 'desktop-checklist-dark.png'), fullPage: true });
  const axeDark = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axeDark.violations).toEqual([]);

  await ctx.close();

  // Phone 390x844 Light
  const phoneCtx = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const phonePage = await phoneCtx.newPage();
  await phonePage.goto(mintOpenURL());
  await expect(phonePage.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
  await phonePage.screenshot({ path: path.join(shotDir, 'phone-checklist-light.png'), fullPage: true });
  const axePhone = await new AxeBuilder({ page: phonePage }).withTags(['wcag2a', 'wcag2aa']).analyze();
  expect(axePhone.violations).toEqual([]);
  await phoneCtx.close();
});
