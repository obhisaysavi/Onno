import { test, expect, Page } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import {
  apiDeleteFile,
  apiUploadText,
  cleanupDir,
  prepareTestEnv,
  startHub,
  t10ScreenshotPath,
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

async function createAgentTokenFromPage(page: Page): Promise<string> {
  return await page.evaluate(async () => {
    const csrf = sessionStorage.getItem('onno-csrf') || '';
    const res = await fetch('/api/v1/tokens', {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/json',
        'X-Onno-CSRF': csrf,
      },
      body: JSON.stringify({
        label: 'Claude Code MCP',
        token_type: 'agent',
        actor_type: 'agent',
        actor_name: 'Claude Code',
        grants: [{ path_prefix: '/', mode: 'write' }],
        never_expires: true,
      }),
    });
    if (!res.ok) {
      throw new Error(`create token failed: ${res.status} ${await res.text()}`);
    }
    const data = (await res.json()) as { bearer_token: string };
    return data.bearer_token;
  });
}

test.beforeAll(async () => {
  const env = prepareTestEnv();
  tempRootDir = env.tempRootDir;
  builtBinPath = env.binPath;
});

test.afterAll(async () => {
  cleanupDir(tempRootDir);
});

test('T-10 end-to-end: Scenario 6 mobile quick edit, Scenario 5 history/trash restore, XSS isolation, 409 diff, and WCAG AA', async ({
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
    // 1. Setup admin account
    await page.goto(hub.url);
    await page.getByLabel('Setup code').fill(hub.setupCode);
    await page.getByLabel('Your name').fill('Avi');
    await page.getByLabel('Username').fill('avi');
    await page.getByLabel('Password', { exact: true }).fill('toast-and-ink-2026!');
    await page.getByRole('button', { name: 'Create admin account' }).click();
    await expect(page.getByRole('heading', { name: 'This folder is empty' })).toBeVisible();

    // Create real AI agent token so files carry genuine Agent Ink Stamps ("Claude Code · MCP")
    const agentToken = await createAgentTokenFromPage(page);

    // Seed agent-authored Markdown report (Scenario 6 & Scenario 5)
    await apiUploadText(
      hub.url,
      agentToken,
      '/agent-report.md',
      '# Weekly Research Report\n\nInitial findings by Claude Code.\n\n- [x] Collect benchmarks\n- [ ] Human review\n',
    );
    // Seed file for Trash restore & occupied-path 409 restore (Scenario 5)
    await apiUploadText(hub.url, agentToken, '/notes.txt', 'Important notes before deletion.\n');
    // Seed file for 409 Conflict stale save diff test
    await apiUploadText(hub.url, agentToken, '/conflict-doc.md', '# Spec\nLine A\nLine B\n');
    // Seed XSS test files (.md, .html, .svg)
    await apiUploadText(
      hub.url,
      agentToken,
      '/xss-test.md',
      '# Safe MD\n<script>window.__xss=1</script>\n<img src=x onerror="window.__xss=2">\n[Bad Link](javascript:window.__xss=3)\n',
    );
    await apiUploadText(
      hub.url,
      agentToken,
      '/xss-page.html',
      '<!doctype html><html><body><script>window.__xss=1</script><h1>Raw HTML</h1></body></html>',
    );
    await apiUploadText(
      hub.url,
      agentToken,
      '/xss-vector.svg',
      '<svg xmlns="http://www.w3.org/2000/svg" onload="window.__xss=1"><script>window.__xss=1</script><circle r="10"/></svg>',
    );

    await page.reload();
    await expect(page.getByText('agent-report.md')).toBeVisible({ timeout: 10_000 });

    // =========================================================================
    // 2. SCENARIO 6: Open agent-authored Markdown report, edit a line, save cleanly
    // =========================================================================
    await page.getByText('agent-report.md').click();
    await expect(page.getByRole('heading', { name: 'Weekly Research Report' })).toBeVisible();
    await expect(page.getByText('Claude Code · MCP').first()).toBeVisible();

    // Capture Light desktop preview screenshot + WCAG AA check
    await assertZeroAxeViolations(page, `${testInfo.project.name}-preview-light`);
    if (!isPhone) {
      await page.screenshot({ path: t10ScreenshotPath('preview-desktop-light.png'), fullPage: true });
    } else {
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth > window.innerWidth,
      );
      expect(overflow, 'Zero horizontal overflow on 390x844 phone preview').toBe(false);
    }

    // Toggle dark theme & capture dark preview screenshots + WCAG AA check
    await page.getByRole('button', { name: 'Switch to dark theme' }).click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
    await assertZeroAxeViolations(page, `${testInfo.project.name}-preview-dark`);
    if (isPhone) {
      await page.screenshot({ path: t10ScreenshotPath('preview-phone-dark.png'), fullPage: true });
    } else {
      await page.screenshot({ path: t10ScreenshotPath('preview-desktop-dark.png'), fullPage: true });
    }
    await page.getByRole('button', { name: 'Switch to light theme' }).click();

    // Quick edit on both desktop and phone (390x844)
    await page.getByRole('button', { name: 'Edit file' }).click();
    const editor = page.getByLabel('Edit agent-report.md');
    await expect(editor).toBeVisible();
    await editor.fill(
      '# Weekly Research Report\n\nHuman edited line from browser.\n\n- [x] Collect benchmarks\n- [x] Human review\n',
    );
    await expect(page.getByText('Unsaved changes')).toBeVisible();
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('Saved Rev 2.')).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText('Human edited line from browser.')).toBeVisible();

    // =========================================================================
    // 3. SCENARIO 5 (Part A): Agent overwrites file -> Human restores Rev 2 from History
    // =========================================================================
    await apiUploadText(
      hub.url,
      agentToken,
      '/agent-report.md',
      '# Overwritten by Agent\nOops, agent wiped human edits.\n',
      2,
    );

    await page.getByRole('button', { name: /^History \(\d+\)/ }).click();
    await expect(page.getByRole('heading', { name: /History · agent-report\.md/ })).toBeVisible();
    await expect(page.getByText('Never auto-pruned')).toBeVisible();
    await expect(page.getByText('Rev 3')).toBeVisible();
    await expect(page.getByText('Rev 2')).toBeVisible();

    // Click Compare with current on Rev 2 row -> opens Diff tab
    const rev2RowCompare = page.locator('tbody tr', { hasText: 'Rev 2' }).first();
    await rev2RowCompare.getByRole('button', { name: 'Compare with current' }).click();
    await expect(page.getByRole('region', { name: 'Text diff comparison' })).toBeVisible({
      timeout: 10_000,
    });
    await page.getByRole('button', { name: /^History \(\d+\)/ }).click();
    await expect(page.getByRole('heading', { name: /History · agent-report\.md/ })).toBeVisible();

    // Click Restore on Rev 2 row
    const rev2Row = page.locator('tbody tr', { hasText: 'Rev 2' }).first();
    await rev2Row.getByRole('button', { name: 'Restore' }).click();
    await expect(page.getByRole('dialog')).toBeVisible();
    await page.getByRole('button', { name: 'Restore Rev 2' }).click();

    await expect(page.getByText('Restored agent-report.md as Rev 4.')).toBeVisible({
      timeout: 10_000,
    });
    await expect(page.getByText('Human edited line from browser.')).toBeVisible();

    // =========================================================================
    // 4. SCENARIO 5 (Part B): Agent deletes file -> Restore from Trash + 409 occupied target_path
    // =========================================================================
    await apiDeleteFile(hub.url, agentToken, '/notes.txt');

    if (isPhone) {
      await page.getByRole('button', { name: 'More' }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Trash', exact: true }).click();
    } else {
      await page.locator('aside').getByRole('button', { name: /Trash/ }).click();
    }

    await expect(page.getByRole('heading', { name: 'Trash', exact: true })).toBeVisible();
    await expect(page.getByText('notes.txt', { exact: true })).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText(/in \d+ days/)).toBeVisible();

    if (!isPhone) {
      await assertZeroAxeViolations(page, 'desktop-trash-light');
      await page.screenshot({ path: t10ScreenshotPath('trash-desktop-light.png'), fullPage: true });
    }

    // Restore cleanly when path is free
    await page.locator('tbody tr', { hasText: 'notes.txt' }).getByRole('button', { name: 'Restore' }).click();
    await expect(page.getByText('Restored /notes.txt.')).toBeVisible({ timeout: 10_000 });

    // Delete again AND occupy /notes.txt so restore triggers 409 occupied-path prompt
    await apiDeleteFile(hub.url, agentToken, '/notes.txt');
    await apiUploadText(hub.url, agentToken, '/notes.txt', 'New file occupying original path.\n');

    // Reload Trash view
    if (isPhone) {
      await page.getByRole('button', { name: 'Files', exact: true }).click();
      await page.getByRole('button', { name: 'More' }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Trash', exact: true }).click();
    } else {
      await page.locator('aside').getByRole('button', { name: /Files/ }).click();
      await page.locator('aside').getByRole('button', { name: /Trash/ }).click();
    }

    await expect(page.getByText('notes.txt', { exact: true })).toBeVisible({ timeout: 10_000 });
    await page.locator('tbody tr', { hasText: 'notes.txt' }).getByRole('button', { name: 'Restore' }).click();
    await expect(page.getByRole('heading', { name: 'Original path is occupied' })).toBeVisible();
    await page.getByLabel('Restore to path').fill('/notes-restored.txt');
    await page.getByRole('button', { name: 'Restore to new path' }).click();
    await expect(page.getByText('Restored to /notes-restored.txt.')).toBeVisible({ timeout: 10_000 });

    // =========================================================================
    // 5. XSS ISOLATION (FR-12): .md, .html, .svg never execute scripts; HTML/SVG source-only
    // =========================================================================
    if (isPhone) {
      await page.getByRole('button', { name: 'Files', exact: true }).click();
    } else {
      await page.locator('aside').getByRole('button', { name: /Files/ }).click();
    }

    // Markdown XSS check
    await page.getByText('xss-test.md').click();
    await expect(page.getByRole('heading', { name: 'Safe MD' })).toBeVisible();
    expect(await page.evaluate(() => (window as unknown as { __xss?: unknown }).__xss)).toBeUndefined();

    // HTML source-only check
    await page.getByRole('button', { name: 'Back to folder' }).click();
    await page.getByText('xss-page.html').click();
    await expect(
      page.getByText('Shown as source text for safety — download to open locally'),
    ).toBeVisible();
    await expect(page.getByText('window.__xss=1')).toBeVisible();
    expect(await page.locator('iframe').count()).toBe(0);
    expect(await page.evaluate(() => (window as unknown as { __xss?: unknown }).__xss)).toBeUndefined();

    // SVG source-only check
    await page.getByRole('button', { name: 'Back to folder' }).click();
    await page.getByText('xss-vector.svg').click();
    await expect(
      page.getByText('Shown as source text for safety — download to open locally'),
    ).toBeVisible();
    await expect(page.getByText('onload="window.__xss=1"')).toBeVisible();
    expect(await page.locator('img[src*="xss-vector.svg"]').count()).toBe(0);
    expect(await page.evaluate(() => (window as unknown as { __xss?: unknown }).__xss)).toBeUndefined();

    // =========================================================================
    // 6. 409 CONFLICT STALE SAVE DIFF FLOW
    // =========================================================================
    await page.getByRole('button', { name: 'Back to folder' }).click();
    await page.getByText('conflict-doc.md').click();
    await page.getByRole('button', { name: 'Edit file' }).click();
    await page.getByLabel('Edit conflict-doc.md').fill('# Spec\nLine A (human edit)\nLine B\n');

    // Agent saves Rev 2 while human is editing Rev 1
    await apiUploadText(
      hub.url,
      agentToken,
      '/conflict-doc.md',
      '# Spec\nLine A (agent edit)\nLine B\n',
      1,
    );

    // Human clicks Save -> 409 Conflict diff view appears
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('File changed while you were editing')).toBeVisible({
      timeout: 10_000,
    });
    await expect(page.getByRole('region', { name: 'Text diff comparison' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Keep mine' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Use latest' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Save as separate copy' })).toBeVisible();

    // Resolve by saving as separate copy
    await page.getByRole('button', { name: 'Save as separate copy' }).click();
    await expect(page.getByText(/Saved separate copy as/)).toBeVisible({ timeout: 10_000 });

    // =========================================================================
    // 7. Binary/Office download-only card
    // =========================================================================
    await page.getByRole('button', { name: 'Back to folder' }).click();
    const pptxPath = writeFileInDir(tempRootDir, 'deck.pptx', 'PK\x03\x04fake-pptx-bytes');
    await page.locator('input[type="file"]').setInputFiles(pptxPath);
    const pptxRow = page.locator('tbody tr', { hasText: 'deck.pptx' });
    await expect(pptxRow).toBeVisible({ timeout: 10_000 });
    await pptxRow.click();
    await expect(page.getByText('Preview is not available for this file type')).toBeVisible();

    // 8. Zero external CDN runtime requests
    expect(externalRequests, 'Zero external CDN runtime requests allowed').toEqual([]);
  } finally {
    await hub.stop();
  }
});
