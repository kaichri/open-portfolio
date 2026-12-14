import path from 'node:path';
import { test, readOnlyTest, expect } from './fixtures';
import AxeBuilder from '@axe-core/playwright';

const SCREENSHOT_DIR = process.env.OP_SCREENSHOT_DIR ?? '';

const VIEWPORTS = [
  { name: '2560', width: 2560, height: 1440 },
  { name: '1920', width: 1920, height: 1080 },
  { name: '1440', width: 1440, height: 900 },
  { name: '768', width: 768, height: 900 },
  { name: '390', width: 390, height: 844 },
  { name: '320', width: 320, height: 700 },
] as const;

test.describe('M2 Complete UI01-UI13 Acceptance (Live Go + SQLite Backend)', () => {
  for (const vp of VIEWPORTS) {
    const themes = vp.name === '320' ? (['dark'] as const) : (['dark', 'light'] as const);
    for (const theme of themes) {
      readOnlyTest(`UI01/UI02/UI03/UI12 Dashboard @ ${vp.name}px (${theme})`, async ({ page }) => {
        const errors: string[] = [];
        page.on('pageerror', (err) => errors.push(err.message));
        page.on('console', (msg) => {
          if (msg.type() === 'error') errors.push(msg.text());
        });

        await page.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' });
        await page.setViewportSize({ width: vp.width, height: vp.height });
        await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });

        await expect(page.getByText('Nettovermögen (Gesamtvermögen)')).toBeVisible();
        await expect(page.getByText('110.000,00').first()).toBeVisible();
        await expect(page.getByText('30.000,00').first()).toBeVisible();

        // Zero horizontal overflow on document level (UI02)
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        expect(overflow).toBeLessThanOrEqual(1);

        // Ultrawide content width cap <= 1728px (UI01)
        if (vp.width >= 1920) {
          const mainWidth = await page.locator('main').evaluate((el) => el.getBoundingClientRect().width);
          expect(mainWidth).toBeLessThanOrEqual(1729);
        }

        if (SCREENSHOT_DIR && vp.name !== '320') {
          await page.screenshot({
            path: path.join(SCREENSHOT_DIR, `m2c-overview-${vp.name}-${theme}.png`),
            fullPage: false,
          });
        }

        expect(errors, `Console/page errors: ${errors.join('; ')}`).toEqual([]);
      });
    }
  }

  test('UI04-UI11 & UI13 Live Backend Flows, 503 Retry, Column Persistence, Real SQLite Import Commit & A11y', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });

    // UI04 & UI05: Live scope switch backed by SQLite valuation engine
    await page.getByRole('button', { name: 'Flatex AT' }).click();
    await expect(page).toHaveURL(/scope=flatex/);
    await expect(page.getByText('80.000,00').first()).toBeVisible();

    await page.getByRole('button', { name: 'Coinbase' }).click();
    await expect(page).toHaveURL(/scope=coinbase/);
    await expect(page.getByText('30.000,00').first()).toBeVisible();

    await page.getByRole('button', { name: 'Gesamt' }).click();
    await expect(page).toHaveURL(/scope=all/);
    await expect(page.getByText('110.000,00').first()).toBeVisible();

    // UI08: Chart table alternative toggle
    await page.getByRole('button', { name: 'Tabellenalternative' }).click();
    await expect(page.getByText('11.12.2026').first()).toBeVisible();

    // UI06 & UI11: Holdings sorting + column visibility persistence + 8-decimal crypto & XSTU venue
    await page.getByRole('link', { name: 'Positionen', exact: true }).click();
    await expect(page.getByRole('heading', { name: /Positionen/ })).toBeVisible();
    await expect(page.getByRole('table').getByText('0,24501875 BTC')).toBeVisible();
    await expect(page.getByRole('table').getByText('XSTU').first()).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm2c-positions-1440-dark.png'), fullPage: false });
    }

    const marketValHeader = page.locator('th', { hasText: 'Marktwert' });
    await expect(marketValHeader).toHaveAttribute('aria-sort', 'descending');
    await marketValHeader.getByRole('button').click();
    await expect(marketValHeader).toHaveAttribute('aria-sort', 'ascending');

    // Toggle column visibility and verify persistence across reload
    await page.getByRole('button', { name: 'Spalten' }).click();
    await page.getByLabel('Konto').uncheck();
    await expect(page.locator('th', { hasText: 'Konto' })).toHaveCount(0);
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.locator('th', { hasText: 'Konto' })).toHaveCount(0);
    // Restore column
    await page.getByRole('button', { name: 'Spalten' }).click();
    await page.getByLabel('Konto').check();

    // UI07: Deep-link to Position Detail backed by SQLite quotes & bookings
    await page.getByRole('link', { name: /Amundi MSCI All Country World/ }).click();
    await expect(page.getByText('IE00B4L5Y983')).toBeVisible();
    await expect(page.getByText('XETRA').first()).toBeVisible();

    // Allocation & Treemap
    await page.getByRole('link', { name: /Allokation/ }).click();
    await expect(page.getByRole('heading', { name: /Allokation & Treemap/ })).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm2c-allocation-1440-dark.png'), fullPage: false });
    }

    // Activities disclosure backed by SQLite ledger
    await page.getByRole('link', { name: 'Aktivitäten' }).click();
    await expect(page.getByRole('heading', { name: /Aktivitäten/ })).toBeVisible();
    const firstExpander = page.locator('main button[aria-expanded="false"]').first();
    const firstLabel = await firstExpander.getAttribute('aria-label');
    await firstExpander.click();
    await expect(page.locator(`main button[aria-label="${firstLabel?.replace('öffnen', 'schließen')}"]`).first()).toHaveAttribute('aria-expanded', 'true');

    // Dividends matrix backed by SQLite dividends
    await page.getByRole('link', { name: /Dividenden/ }).click();
    await expect(page.getByRole('heading', { name: /Dividenden/ })).toBeVisible();
    await expect(page.getByText('1.428,40').first()).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm2c-income-1440-dark.png'), fullPage: false });
    }

    // UI05 & Credit preview: identical headroom + stress reference case
    await page.getByRole('link', { name: /Finanzierung/ }).first().click();
    await expect(page.getByText('30.000,00').first()).toBeVisible();
    await page.getByRole('button', { name: /Referenzfall/ }).click();
    await expect(page.getByText('Grenzwert (0,00 €)')).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm2c-financing-1440-dark.png'), fullPage: false });
    }

    // UI13: Real SQLite historical Parqet overlap conflict -> resolve SKIP_AS_DUPLICATE -> real atomic commit!
    await page.getByRole('link', { name: /Importvorschau/ }).click();
    await expect(page.getByText('CONFLICT_REVIEW').or(page.getByText('Konflikt prüfen')).first()).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm2c-imports-1440-dark.png'), fullPage: false });
    }
    const conflictSelect = page.locator('select[aria-label^="Konfliktentscheidung"]').first();
    await conflictSelect.selectOption('SKIP_AS_DUPLICATE');
    // Commit the Parqet conflict batch (enabled now)
    const parqetPanel = conflictSelect.locator('xpath=ancestor::section[1]');
    const parqetCommitBtn = parqetPanel.getByRole('button', { name: 'Atomar übernehmen' });
    await expect(parqetCommitBtn).toBeEnabled();
    await parqetCommitBtn.click();
    await expect(page.getByText(/atomar übernommen: 0 neue Buchung/)).toBeVisible();

    // UI10: Axe accessibility scan (zero critical/serious)
    await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });
    const axe = await new AxeBuilder({ page }).analyze();
    const serious = axe.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
    expect(serious, `Axe violations: ${JSON.stringify(serious, null, 2)}`).toEqual([]);

    expect(errors).toEqual([]);
  });

  test('UI09 Error resilience: simulated 503 shows Retry and recovers cleanly', async ({ page }) => {
    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1280, height: 800 });

    // TanStack Query retries once automatically (retry: 1), so fail initial + auto-retry (2 requests)
    let remainingFailures = 2;
    await page.route('**/api/v1/summary**', async (route) => {
      if (remainingFailures > 0) {
        remainingFailures -= 1;
        await route.fulfill({
          status: 503,
          contentType: 'application/problem+json',
          body: JSON.stringify({ status: 503, code: 'SERVICE_BUSY', detail: 'Simulierte 503-Störung für UI09' }),
        });
      } else {
        await route.continue();
      }
    });

    await page.goto('/overview?scope=all');
    await expect(page.getByRole('alert')).toBeVisible();
    await expect(page.getByText('Simulierte 503-Störung für UI09')).toBeVisible();
    await page.getByRole('button', { name: 'Erneut versuchen' }).click();
    await expect(page.getByText('110.000,00').first()).toBeVisible();
  });
});
