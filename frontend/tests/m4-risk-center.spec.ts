import path from 'node:path';
import { test, expect } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';

const SCREENSHOT_DIR = process.env.OP_SCREENSHOT_DIR ?? '';

test.describe('M4 Risk Center: Credit Model, Stress Simulation, Trade Simulator & Collateral Isolation', () => {
  test('M4 Risk Center full interactive flows, scenario comparison, trade simulation, Light/Dark & A11y', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/financing?scope=all', { waitUntil: 'networkidle' });

    // 1. Header, Transparency Banner & 3-Layer Separation
    await expect(page.getByRole('heading', { name: /Finanzierung & Risk Center/ })).toBeVisible();
    await expect(page.getByText('IN-04 · Modellregeln unbestätigt')).toBeVisible();
    await expect(page.getByText('1 · Berechnetes Modell')).toBeVisible();
    await expect(page.getByText('2 · Flatex-Meldung (extern)')).toBeVisible();
    await expect(page.getByText('3 · Aktives Stressszenario')).toBeVisible();

    // Canonical baseline: 30.000,00 € calculated, 28.500,00 € broker reported, -50,00 % critical drop
    await expect(page.getByText('30.000,00').first()).toBeVisible();
    await expect(page.getByText('28.500,00').first()).toBeVisible();
    await expect(page.getByText('50,00 %').first()).toBeVisible();

    // Missing quote/factor transparency + Coinbase exclusion
    await expect(page.getByText('Kurs fehlt').first()).toBeVisible();
    await expect(page.getByText('Sicherheit: 0,00 €').first()).toBeVisible();

    // 2. Interactive Stress Presets: Referenzfall -> Grenzwert (0,00 €), Extremstress -> Unterdeckung!
    await page.getByRole('button', { name: /Referenzfall/ }).click();
    await expect(page.getByText('100,00 %').first()).toBeVisible();
    await expect(page.getByText('Grenzwert (0,00 €)').first()).toBeVisible();

    if (SCREENSHOT_DIR) {
      await page.evaluate(() => window.scrollTo(0, 0));
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm4-risk-center-1440-dark.png'), fullPage: false });
    }

    await page.getByRole('button', { name: /Extremstress/ }).click();
    await expect(page.getByRole('alert')).toContainText('Unterdeckung');

    // Toggle asset-class drops (Aktien / ETF / Gold)
    await page.getByLabel('Nach Anlageklasse (Aktien / ETF / Gold)').check();
    await expect(page.getByRole('slider', { name: 'Aktien' })).toBeVisible();
    await expect(page.getByRole('slider', { name: 'ETFs' })).toBeVisible();
    await expect(page.getByRole('slider', { name: 'Gold / ETC' })).toBeVisible();

    // Save custom scenario & delete it cleanly
    await page.getByLabel('Name für neues Stressszenario').fill('M4 Playwright Test-Crash');
    await page.getByRole('button', { name: 'Szenario speichern' }).click();
    await expect(page.getByRole('status')).toContainText('M4 Playwright Test-Crash');
    await page.getByRole('button', { name: 'Szenario M4 Playwright Test-Crash löschen' }).click();

    // 3. Trade & Financing Simulator (Read-Only)
    await page.getByRole('button', { name: 'Trade simulieren' }).click();
    await expect(page.getByText(/Ergebnis \(BUY · CREDIT\)/)).toBeVisible();
    await expect(page.getByText('Darstellbar')).toBeVisible();

    // 4. Historical Credit Chart Table Alternative
    await page.getByRole('button', { name: 'Tabellenalternative' }).click();
    await expect(page.getByText('11.12.2026').first()).toBeVisible();

    // 5. Light Mode & Mobile 390px overflow verification
    await page.getByRole('button', { name: /Basis \(0 %\)/ }).click();
    await expect(page.getByText('Verbleibender Kreditpuffer (Stress)')).toBeVisible();
    await page.getByRole('button', { name: 'Hell' }).click();
    await page.evaluate(() => window.scrollTo(0, 0));
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm4-risk-center-1440-light.png'), fullPage: false });
    }

    await page.getByRole('button', { name: 'Dunkel' }).click();
    await page.setViewportSize({ width: 390, height: 844 });
    const mobileOverflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(mobileOverflow).toBeLessThanOrEqual(1);
    if (SCREENSHOT_DIR) {
      await page.evaluate(() => window.scrollTo(0, 0));
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm4-risk-center-390-dark.png'), fullPage: false });
    }

    // 6. Axe-Core A11y scan on /financing (0 critical/serious)
    await page.setViewportSize({ width: 1440, height: 900 });
    const axe = await new AxeBuilder({ page }).analyze();
    const serious = axe.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
    expect(serious, `Axe violations on /financing: ${JSON.stringify(serious, null, 2)}`).toEqual([]);

    expect(errors, `Console/page errors: ${errors.join('; ')}`).toEqual([]);
  });
});
