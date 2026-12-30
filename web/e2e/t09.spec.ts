import { test, expect, Page } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import {
  cleanupDir,
  prepareTestEnv,
  screenshotPath,
  startHub,
  writeFileInDir,
} from './hub-helper.mjs';

let builtBinPath = '';
let tempRootDir = '';

async function assertZeroAxeViolations(page: Page, contextLabel: string) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();

  if (results.violations.length > 0) {
    const summary = results.violations
      .map(
        (v) =>
          `[${v.impact}] ${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(' ')).join(', ')})`,
      )
      .join('\n');
    expect(results.violations, `WCAG 2.1 AA violations in ${contextLabel}:\n${summary}`).toEqual([]);
  }
}

test.beforeAll(async () => {
  const env = prepareTestEnv();
  tempRootDir = env.tempRootDir;
  builtBinPath = env.binPath;
});

test.afterAll(async () => {
  cleanupDir(tempRootDir);
});

test('T-09 end-to-end: setup, auth, files browser, upload, search, keyboard, themes, and WCAG AA', async ({
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === 'phone';
  const hub = await startHub(builtBinPath, tempRootDir);

  const externalRequests: string[] = [];
  page.on('request', (req) => {
    const u = new URL(req.url());
    if (u.hostname !== '127.0.0.1' && u.hostname !== 'localhost') {
      externalRequests.push(req.url());
    }
  });

  try {
    // 1. Passwordless Open Onno screen (unauthenticated)
    await page.goto(hub.url);
    await expect(page.getByRole('heading', { name: /Open/i })).toBeVisible();
    await expect(page.locator('input[type="password"]')).toHaveCount(0);
    await assertZeroAxeViolations(page, `${testInfo.project.name}-setup-light`);

    // Verify invalid login link code is rejected with plain-language error
    await page.getByLabel('Single-use link code').fill('invalid-code');
    await page.getByRole('button', { name: 'Open drive' }).click();
    await expect(page.getByRole('alert')).toContainText(/invalid|expired|already used/i);

    // Sign in cleanly via single-use login link and navigate to Files
    await page.goto(hub.mintOpenURL());
    await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
    await page.getByRole('button', { name: 'Open Files' }).click();

    // 2. Empty Files Browser state (must not render fake hardcoded "Synced locally" label)
    await expect(page.getByRole('heading', { name: 'This folder is empty' })).toBeVisible();
    await expect(page.getByText('Synced locally')).toHaveCount(0);

    // 3. Create folder via modal
    await page.getByRole('button', { name: 'New folder' }).first().click();
    await expect(page.getByRole('dialog')).toBeVisible();
    await page.getByLabel('Folder name').fill('research');
    await page.getByRole('button', { name: 'Create folder' }).click();
    await expect(page.getByText('research/')).toBeVisible();

    // Navigate into research/ and create a new file
    await page.getByText('research/').click();
    await expect(page.getByRole('heading', { name: /research/ })).toBeVisible();

    await page.getByRole('button', { name: 'New file' }).click();
    await page.getByLabel('File name').fill('launch-plan.md');
    await page
      .getByLabel('Initial text (optional)')
      .fill('# Q4 Launch Plan\nSelf-hosted shared drive with toastandink verification token.');
    await page.getByRole('button', { name: 'Create file' }).click();
    await expect(page.getByText('launch-plan.md')).toBeVisible();

    // 4. Chunked file upload via file input
    const uploadPath = writeFileInDir(
      tempRootDir,
      'architecture.svg',
      '<svg xmlns="http://www.w3.org/2000/svg"><text>Onno</text></svg>',
    );
    await page.locator('input[type="file"]').setInputFiles(uploadPath);
    await expect(page.getByText('architecture.svg')).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText('Source text preview only')).toBeVisible();
    await expect(page.getByText('Synced to hub')).toBeVisible({ timeout: 10_000 });

    // Dismiss upload tray if visible
    const dismissTray = page.getByRole('button', { name: 'Dismiss upload tray' });
    if (await dismissTray.isVisible()) {
      await dismissTray.click();
    }

    // Capture Light screenshot + WCAG AA check
    await assertZeroAxeViolations(page, `${testInfo.project.name}-files-light`);
    if (isPhone) {
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth > window.innerWidth,
      );
      expect(overflow, 'Zero horizontal overflow on 390x844 phone viewport').toBe(false);
    }
    await page.screenshot({
      path: screenshotPath(`${testInfo.project.name}-light.png`),
      fullPage: true,
    });

    // 5. Toggle Dark Theme & verify persistence + screenshot + WCAG AA check
    await page.getByRole('button', { name: 'Switch to dark theme' }).click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
    const savedTheme = await page.evaluate(() => localStorage.getItem('onno-theme'));
    expect(savedTheme).toBe('dark');

    await assertZeroAxeViolations(page, `${testInfo.project.name}-files-dark`);
    await page.screenshot({
      path: screenshotPath(`${testInfo.project.name}-dark.png`),
      fullPage: true,
    });

    // Switch back to light for remaining checks
    await page.getByRole('button', { name: 'Switch to light theme' }).click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');

    // 6. Search (filename + content)
    if (isPhone) {
      await page.getByRole('button', { name: 'Search' }).click();
      await page.getByLabel('Search files on mobile').fill('launch-plan');
    } else {
      await page.keyboard.press('/');
      await expect(page.getByLabel('Search files')).toBeFocused();
      await page.getByLabel('Search files').fill('launch-plan');
    }
    await expect(page.getByText('Filename matches')).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText('launch-plan.md')).toBeVisible();
    await page.getByRole('button', { name: 'Clear search' }).first().click();

    // 7. Keyboard navigation on desktop (Backspace to Home, ArrowDown + Enter back into research/)
    if (!isPhone) {
      await page.locator('body').click({ position: { x: 10, y: 10 } });
      await page.keyboard.press('Backspace');
      await expect(page.getByRole('heading', { name: /Home/ })).toBeVisible();
      await expect(page.getByText('research/')).toBeVisible();
      await page.keyboard.press('ArrowDown');
      await page.keyboard.press('Enter');
      await expect(page.getByRole('heading', { name: /research/ })).toBeVisible();
    } else {
      // Test Phone More drawer -> Settings
      await page.getByRole('button', { name: 'More' }).click();
      await page.getByRole('button', { name: 'Settings' }).click();
      await expect(page.getByRole('heading', { name: 'Settings', level: 1 })).toBeVisible();
      await page.getByRole('button', { name: 'Back to Files' }).click();
    }

    // 8. Sign out and Sign back in via fresh passwordless single-use link
    if (isPhone) {
      await page.getByRole('button', { name: 'More' }).click();
      await page.getByRole('button', { name: /Sign out/ }).click();
    } else {
      await page.getByRole('button', { name: 'Sign out' }).click();
    }
    await expect(page.getByRole('heading', { name: /Open/i })).toBeVisible();

    await page.goto(hub.mintOpenURL());
    await expect(page.getByRole('heading', { name: /Welcome to/i })).toBeVisible();
    await page.getByRole('button', { name: 'Open Files' }).click();
    await expect(page.getByText('research/')).toBeVisible();

    // 9. Zero external CDN requests
    expect(externalRequests, 'Zero external CDN runtime requests allowed').toEqual([]);
  } finally {
    await hub.stop();
  }
});
