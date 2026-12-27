import { test, expect, Page } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import {
  cleanupDir,
  prepareTestEnv,
  startHub,
  t11ScreenshotPath,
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

async function navigateSection(
  page: Page,
  isPhone: boolean,
  section: 'Devices & Agents' | 'Ignored' | 'Tokens' | 'Settings',
) {
  if (!isPhone) {
    await page.getByRole('navigation', { name: 'Drive navigation' }).getByRole('button', { name: section }).click();
    return;
  }
  if (section === 'Devices & Agents') {
    await page.getByRole('navigation', { name: 'Mobile navigation' }).getByRole('button', { name: 'Devices' }).click();
    return;
  }
  await page.getByRole('navigation', { name: 'Mobile navigation' }).getByRole('button', { name: 'More' }).click();
  await page.getByRole('dialog', { name: 'More navigation' }).getByRole('button', { name: section }).click();
}

test.beforeAll(async () => {
  const env = prepareTestEnv();
  tempRootDir = env.tempRootDir;
  builtBinPath = env.binPath;
});

test.afterAll(async () => {
  cleanupDir(tempRootDir);
});

test('T-11 end-to-end: Devices & Agents, Selective Sync, Ignored opt-in, Tokens one-time reveal, Settings, and WCAG AA', async ({
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === 'phone';
  const hub = await startHub(builtBinPath, tempRootDir);

  const externalRequests: string[] = [];
  const consoleMessages: string[] = [];

  page.on('request', (req) => {
    const u = new URL(req.url());
    if (u.hostname !== '127.0.0.1' && u.hostname !== 'localhost') {
      externalRequests.push(req.url());
    }
  });
  page.on('console', (msg) => {
    consoleMessages.push(msg.text());
  });

  try {
    // 1. Setup admin account
    await page.goto(hub.url);
    await page.getByLabel('Setup code').fill(hub.setupCode);
    await page.getByLabel('Your name').fill('Avi');
    await page.getByLabel('Username').fill('avi');
    await page.getByLabel('Password', { exact: true }).fill('toast-and-ink-2026!');
    await page.getByRole('button', { name: 'Create admin account' }).click();
    await expect(page.getByRole('heading', { name: 'This folder is empty' })).toBeVisible();

    // Seed two real folders (/projects and /docs) via UI/API so selective sync & Ignored have real folders
    await page.evaluate(async () => {
      const csrf = sessionStorage.getItem('onno-csrf') || '';
      for (const path of ['/projects', '/docs']) {
        const res = await fetch('/api/v1/folders', {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json', 'X-Onno-CSRF': csrf },
          body: JSON.stringify({ path }),
        });
        if (!res.ok) throw new Error(`createFolder ${path} failed: ${res.status}`);
      }
    });

    // 2. Devices & Agents: Connect device (10m single-use code) + exchange code + Selective Sync + Connect MCP Agent
    await navigateSection(page, isPhone, 'Devices & Agents');
    await expect(page.getByRole('heading', { name: 'Devices & Agents' })).toBeVisible();

    // Open Connect device modal
    await page.getByRole('button', { name: 'Connect device' }).first().click();
    const connectDialog = page.getByRole('dialog', { name: 'Connect a device' });
    await expect(connectDialog).toBeVisible();
    const cmdText = await connectDialog.getByTestId('connect-command').textContent();
    expect(cmdText).toContain(`onno connect ${hub.url} --code `);
    await expect(connectDialog.getByText(/Expires in \d{2}:\d{2}/)).toBeVisible();

    const codeMatch = (cmdText || '').match(/--code\s+(\S+)/);
    expect(codeMatch).toBeTruthy();
    const connectCode = codeMatch![1];

    // Close modal via Escape key
    await page.keyboard.press('Escape');
    await expect(connectDialog).toBeHidden();

    // Exchange connect code via real backend endpoint so a real device appears in Your Devices
    const exchangeRes = await fetch(`${hub.url}/api/v1/connect-codes/exchange`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code: connectCode }),
    });
    expect(exchangeRes.status).toBe(200);

    // Reload view by switching or clicking Connect MCP agent after reload
    await page.reload();
    await navigateSection(page, isPhone, 'Devices & Agents');
    await expect(page.getByText('Workstation')).toBeVisible();

    // Selective Sync Folders modal on Workstation
    await page.getByRole('button', { name: 'Selective sync' }).first().click();
    const syncDialog = page.getByRole('dialog', { name: 'Selective Sync Folders' });
    await expect(syncDialog).toBeVisible();
    await expect(syncDialog.getByText('/projects')).toBeVisible();
    await expect(syncDialog.getByText('/docs')).toBeVisible();

    // Uncheck /docs and verify "Available via mount & web"
    const docsCheckbox = syncDialog.getByLabel('/docs');
    await docsCheckbox.uncheck();
    await expect(syncDialog.getByText('Available via mount & web', { exact: true })).toBeVisible();
    await syncDialog.getByRole('button', { name: 'Save sync folders' }).click();
    await expect(syncDialog).toBeHidden();

    // Reopen Selective Sync modal and verify /docs stayed unchecked
    await page.getByRole('button', { name: 'Selective sync' }).first().click();
    await expect(syncDialog.getByLabel('/docs')).not.toBeChecked();
    await expect(syncDialog.getByLabel('/projects')).toBeChecked();
    await page.keyboard.press('Escape');
    await expect(syncDialog).toBeHidden();

    // Connect MCP agent modal
    await page.getByRole('button', { name: 'Connect MCP agent' }).first().click();
    const agentDialog = page.getByRole('dialog', { name: 'Connect MCP agent' });
    await expect(agentDialog).toBeVisible();
    await agentDialog.getByLabel('Agent name').fill('Claude Code');
    await agentDialog.getByLabel('Folder scope').fill('/projects');
    await agentDialog.getByRole('button', { name: 'Generate agent config' }).click();

    const agentBearer = (await agentDialog.getByTestId('agent-token-reveal').textContent())?.trim() || '';
    expect(agentBearer.length).toBeGreaterThan(16);
    await expect(agentDialog.getByTestId('mcp-config-snippet')).toContainText('"command": "onno"');
    await agentDialog.getByRole('tab', { name: 'Streamable HTTP (/mcp)' }).click();
    await expect(agentDialog.getByTestId('mcp-config-snippet')).toContainText(`${hub.url}/mcp`);
    await agentDialog.getByRole('button', { name: 'Done' }).click();
    await expect(agentDialog).toBeHidden();

    await expect(page.getByText('Claude Code · MCP')).toBeVisible();

    if (!isPhone) {
      await assertZeroAxeViolations(page, 'Devices & Agents (Light Desktop)');
      await page.screenshot({ path: t11ScreenshotPath('devices-desktop-light.png'), fullPage: true });
    }

    // 3. Ignored Files View: opt in /projects/node_modules via Warning Modal
    await navigateSection(page, isPhone, 'Ignored');
    await expect(page.getByRole('heading', { name: 'Ignored Files' })).toBeVisible();
    await expect(page.getByText('Default rule: node_modules').first()).toBeVisible();

    const projectsRow = page.locator('tr', { hasText: '/projects' });
    await projectsRow.getByRole('button', { name: 'Opt in node_modules' }).click();
    const warnDialog = page.getByRole('dialog', { name: /Sync node_modules in \/projects\?/ });
    await expect(warnDialog).toBeVisible();
    await expect(warnDialog.getByText(/no POSIX file locking/i)).toBeVisible();
    await warnDialog.getByRole('button', { name: /Confirm opt-in/ }).click();
    await expect(warnDialog).toBeHidden();

    await expect(page.locator('#onnoignore-editor')).toHaveValue(/!projects\/node_modules/);

    // Verify /.onnoignore actually persisted on hub
    const ignoreFileText = await page.evaluate(async () => {
      const res = await fetch('/api/v1/files/content?path=%2F.onnoignore', {
        credentials: 'same-origin',
      });
      return await res.text();
    });
    expect(ignoreFileText).toContain('!projects/node_modules');

    if (!isPhone) {
      await assertZeroAxeViolations(page, 'Ignored Files (Light Desktop)');
      await page.screenshot({ path: t11ScreenshotPath('ignored-desktop-light.png'), fullPage: true });
    }

    // 4. Access Tokens: create folder-scoped token, verify one-time reveal disappears on reload & zero leaks, revoke
    await navigateSection(page, isPhone, 'Tokens');
    await expect(page.getByRole('heading', { name: 'Access Tokens' })).toBeVisible();

    await page.getByRole('button', { name: 'Create token' }).first().click();
    const tokenDialog = page.getByRole('dialog', { name: 'Create access token' });
    await expect(tokenDialog).toBeVisible();
    await tokenDialog.getByLabel('Label').fill('CI Read Bot');
    await tokenDialog.getByLabel('Folder scope').fill('/projects');
    await tokenDialog.getByRole('button', { name: 'Create token' }).click();
    await expect(tokenDialog).toBeHidden();

    const revealBanner = page.getByTestId('token-reveal-banner');
    await expect(revealBanner).toBeVisible();
    const revealedBearer = (await page.getByTestId('revealed-bearer-token').textContent())?.trim() || '';
    expect(revealedBearer.length).toBeGreaterThan(16);

    // Switch to Dark theme for dark-mode WCAG + screenshot checks
    await page.getByRole('button', { name: 'Switch to dark theme' }).click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
    // Allow 100ms CSS background-color transition on buttons to finish before sampling contrast
    await page.waitForTimeout(150);

    if (!isPhone) {
      await assertZeroAxeViolations(page, 'Tokens (Dark Desktop)');
      await page.screenshot({ path: t11ScreenshotPath('tokens-desktop-dark.png'), fullPage: true });
    }

    // Assert zero token leakage to Web Storage or console
    const storageDump = await page.evaluate(() => ({
      ls: JSON.stringify(window.localStorage),
      ss: JSON.stringify(window.sessionStorage),
    }));
    expect(storageDump.ls).not.toContain(revealedBearer);
    expect(storageDump.ss).not.toContain(revealedBearer);
    expect(storageDump.ls).not.toContain(agentBearer);
    expect(storageDump.ss).not.toContain(agentBearer);
    expect(consoleMessages.join('\n')).not.toContain(revealedBearer);
    expect(consoleMessages.join('\n')).not.toContain(agentBearer);

    // Reload page and confirm one-time reveal banner is GONE
    await page.reload();
    await navigateSection(page, isPhone, 'Tokens');
    await expect(page.getByTestId('token-reveal-banner')).toHaveCount(0);
    await expect(page.locator('body')).not.toContainText(revealedBearer);

    // Revoke "CI Read Bot"
    const botRow = page.locator('tr', { hasText: 'CI Read Bot' });
    await expect(botRow).toBeVisible();
    await botRow.getByRole('button', { name: 'Revoke' }).click();
    const revokeDialog = page.getByRole('dialog', { name: 'Revoke access token?' });
    await expect(revokeDialog).toBeVisible();
    await revokeDialog.getByRole('button', { name: 'Revoke token' }).click();
    await expect(revokeDialog).toBeHidden();
    await expect(page.locator('tr', { hasText: 'CI Read Bot' })).toHaveCount(0);

    // 5. Settings: Theme, Retention days, Member invite link, About & Limitations
    await navigateSection(page, isPhone, 'Settings');
    await expect(page.getByRole('heading', { name: 'Settings' })).toBeVisible();

    if (isPhone) {
      await assertZeroAxeViolations(page, 'Settings (Dark Phone)');
      await page.screenshot({ path: t11ScreenshotPath('settings-phone-dark.png'), fullPage: true });
    }

    // Update retention days in Hub Storage & Limits
    await page.getByRole('button', { name: 'Hub Storage & Limits' }).click();
    const retentionInput = page.getByLabel('Version & Trash retention (days)');
    await expect(retentionInput).toHaveValue('90');
    await retentionInput.fill('120');
    await page.getByRole('button', { name: 'Save hub settings' }).click();
    await expect(page.getByText('Hub storage and limit settings saved.')).toBeVisible();

    // Generate single-use member invite link in Members & Invites
    await page.getByRole('button', { name: 'Members & Invites' }).click();
    await page.getByLabel('Suggested username (optional)').fill('sam');
    await page.getByLabel('Initial folder scope').fill('/docs');
    await page.getByRole('button', { name: 'Create invite link' }).click();
    const inviteUrl = (await page.getByTestId('invite-link-url').textContent())?.trim() || '';
    expect(inviteUrl).toContain(`${hub.url}/?invite=`);

    // Check About & Limitations (FR-7 honest note)
    await page.getByRole('button', { name: 'About & Limitations' }).click();
    await expect(page.getByText(/Eventual file-level sync — no POSIX file locking/i)).toBeVisible();
    await expect(page.getByText('Apache-2.0')).toBeVisible();

    // Switch back to Light theme via Settings Appearance
    await page.getByRole('button', { name: 'Appearance & Account' }).click();
    await page.getByRole('radio', { name: 'Light' }).click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');

    if (!isPhone) {
      await assertZeroAxeViolations(page, 'Settings (Light Desktop)');
    }

    expect(externalRequests, 'Zero external CDN/runtime requests allowed').toEqual([]);
  } finally {
    await hub.stop();
  }
});
