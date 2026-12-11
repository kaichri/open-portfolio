import path from 'node:path';
import { test, expect } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';

const SCREENSHOT_DIR = process.env.OP_SCREENSHOT_DIR ?? '';

const VIEWPORTS = [
  { name: '2560', width: 2560, height: 1440 },
  { name: '1920', width: 1920, height: 1080 },
  { name: '1440', width: 1440, height: 900 },
  { name: '768', width: 768, height: 900 },
  { name: '390', width: 390, height: 844 },
] as const;

test.describe('M2a Premium UI Acceptance', () => {
  for (const vp of VIEWPORTS) {
    for (const theme of ['dark', 'light'] as const) {
      test(`UI01/UI02/UI03/UI12 Dashboard @ ${vp.name}px (${theme})`, async ({ page }) => {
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

        if (SCREENSHOT_DIR) {
          await page.screenshot({
            path: path.join(SCREENSHOT_DIR, `overview-${vp.name}-${theme}.png`),
            fullPage: false,
          });
        }

        expect(errors, `Console/page errors: ${errors.join('; ')}`).toEqual([]);
      });
    }
  }

  test('UI04/UI05/UI06/UI07/UI08/UI10/UI13 Core interactive flows and accessibility', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });

    // Switch scope: Gesamt -> Flatex AT -> Coinbase
    await page.getByRole('button', { name: 'Flatex AT' }).click();
    await expect(page).toHaveURL(/scope=flatex/);
    await expect(page.getByText('80.000,00').first()).toBeVisible();

    await page.getByRole('button', { name: 'Coinbase' }).click();
    await expect(page).toHaveURL(/scope=coinbase/);
    await expect(page.getByText('30.000,00').first()).toBeVisible();

    await page.getByRole('button', { name: 'Gesamt' }).click();
    await expect(page).toHaveURL(/scope=all/);

    // Chart table alternative toggle (UI08)
    await page.getByRole('button', { name: 'Tabellenalternative' }).click();
    await expect(page.getByText('Lücke', { exact: true })).toBeVisible();

    // Positions sorting + column visibility persistence (UI06)
    await page.getByRole('link', { name: 'Positionen', exact: true }).click();
    await expect(page.getByRole('heading', { name: /Positionen/ })).toBeVisible();
    const marketValHeader = page.locator('th', { hasText: 'Marktwert' });
    await expect(marketValHeader).toHaveAttribute('aria-sort', 'descending');
    await marketValHeader.getByRole('button').click();
    await expect(marketValHeader).toHaveAttribute('aria-sort', 'ascending');

    // Deep-link to Position Detail (UI07)
    await page.getByRole('link', { name: /Amundi MSCI All Country World/ }).click();
    await expect(page.getByText('IE00B4L5Y983')).toBeVisible();

    // Allocation & Treemap
    await page.getByRole('link', { name: /Allokation/ }).click();
    await expect(page.getByRole('heading', { name: /Allokation & Treemap/ })).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'allocation-1440-dark.png'), fullPage: false });
    }

    // Activities disclosure
    await page.getByRole('link', { name: 'Aktivitäten' }).click();
    await expect(page.getByRole('heading', { name: /Aktivitäten/ })).toBeVisible();
    const firstExpander = page.getByRole('button', { name: /Buchungsdetails für Synthetic North America/ });
    await firstExpander.click();
    await expect(firstExpander).toHaveAttribute('aria-expanded', 'true');

    // Dividends matrix
    await page.getByRole('link', { name: /Dividenden/ }).click();
    await expect(page.getByRole('heading', { name: /Dividenden/ })).toBeVisible();

    // Import preview conflict gate (UI13)
    await page.getByRole('link', { name: /Importvorschau/ }).click();
    const commitBtn = page.getByRole('button', { name: 'Atomar übernehmen' });
    await expect(commitBtn).toBeDisabled();
    await page.locator('select').first().selectOption('SKIP_AS_DUPLICATE');
    await expect(commitBtn).toBeEnabled();
    await commitBtn.click();
    await expect(page.getByText(/Vorschau-Commit bestätigt/)).toBeVisible();

    // Credit preview & stress reference case (-25% / 40% -> 0,00 €)
    await page.getByRole('link', { name: /Finanzierung/ }).first().click();
    await expect(page.getByText('Vorschau · M4')).toBeVisible();
    await page.getByRole('button', { name: /Referenzfall/ }).click();
    await expect(page.getByText('Grenzwert (0,00 €)')).toBeVisible();
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'financing-1440-dark.png'), fullPage: false });
    }

    // Accessibility check (axe-core, zero critical/serious violations)
    await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });
    const axe = await new AxeBuilder({ page }).analyze();
    const serious = axe.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
    expect(serious, `Axe violations: ${JSON.stringify(serious, null, 2)}`).toEqual([]);

    expect(errors).toEqual([]);
  });
});
