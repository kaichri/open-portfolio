import path from 'node:path';
import { test, expect } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';

const SCREENSHOT_DIR = process.env.OP_SCREENSHOT_DIR ?? '';

test.describe('M3 Coinbase Sync, Balance Reconciliation, Custom Views & Parqet Migration', () => {
  test('M3 Custom Portfolio Views CRUD, Scope Switching & Strict Flatex Collateral Isolation', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/overview?scope=all', { waitUntil: 'networkidle' });

    // Seeded custom saved views appear in sidebar
    await expect(page.getByRole('button', { name: 'Nur Wertpapiere (Flatex)', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Liquidität & Krypto', exact: true })).toBeVisible();

    // Switch to seeded custom view -> live SQLite valuation (Flatex Depot only = 100.000,00 €)
    await page.getByRole('button', { name: 'Nur Wertpapiere (Flatex)', exact: true }).click();
    await expect(page).toHaveURL(/scope=view%3A|scope=view:/);
    await expect(page.getByText('100.000,00').first()).toBeVisible();

    // Create a brand-new custom view via modal (Flatex Depot + Coinbase Krypto = 125.000,00 €)
    await page.getByRole('button', { name: 'Neu – Portfolioansicht erstellen' }).click();
    await expect(page.getByRole('dialog')).toBeVisible();
    await page.getByLabel('Name der Ansicht').fill('ETF & Krypto Test');
    await page.getByLabel('Flatex Depot AT').check();
    await page.getByLabel('Coinbase Krypto').check();
    await page.getByRole('button', { name: 'Ansicht speichern' }).click();

    await expect(page.getByText('125.000,00').first()).toBeVisible();

    // Delete the newly created custom view and verify fallback to Gesamt
    await page.getByRole('button', { name: 'Ansicht ETF & Krypto Test löschen' }).click();
    await expect(page).toHaveURL(/scope=all/);
    await expect(page.getByText('110.000,00').first()).toBeVisible();

    expect(errors, `Console/page errors: ${errors.join('; ')}`).toEqual([]);
  });

  test('M3 Integrations: Coinbase Read-Only Sync, Idempotency, Balance Reconciliation, Parqet Cutover & A11y', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/integrations?scope=all', { waitUntil: 'networkidle' });

    await expect(page.getByRole('heading', { name: /Integrationen & Synchronisierung/ })).toBeVisible();
    await expect(page.getByText('Coinbase Read-Only')).toBeVisible();
    await expect(page.getByText('IN-02 · Reales Parqet-Exportformat noch nicht verifiziert')).toBeVisible();
    await expect(page.getByText('PARQET_TO_FLATEX')).toBeVisible();
    await expect(page.getByText('PARQET_TO_COINBASE')).toBeVisible();

    // Initial seeded balance reconciliation shows BTC, ETH, EUR matched
    await expect(page.getByRole('table').first().getByRole('cell', { name: 'BTC', exact: true })).toBeVisible();
    await expect(page.getByRole('table').first().getByText('Abgestimmt').first()).toBeVisible();

    // Run Coinbase Read-Only Synthetic Sync -> 3 imported (Sparplan, Swap, Staking) + 1 pending SOL transfer
    await page.getByRole('button', { name: 'Coinbase Sync ausführen' }).click();
    await expect(page.getByRole('status')).toContainText('3 importiert');
    await expect(page.getByRole('status')).toContainText('1 offene(r) Transfer(s)');
    await expect(page.getByText('Offener Transfer').first()).toBeVisible();

    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm3-integrations-1440-dark.png'), fullPage: false });
    }

    // Run Sync a SECOND time -> strictly idempotent (0 newly imported!)
    await page.getByRole('button', { name: 'Coinbase Sync ausführen' }).click();
    await expect(page.getByRole('status')).toContainText('0 importiert');

    // Light Mode + Mobile 390px overflow checks on /integrations
    await page.emulateMedia({ colorScheme: 'light', reducedMotion: 'reduce' });
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm3-integrations-1440-light.png'), fullPage: false });
    }
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
    const mobileOverflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(mobileOverflow).toBeLessThanOrEqual(1);
    if (SCREENSHOT_DIR) {
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'm3-integrations-390-dark.png'), fullPage: false });
    }

    // Back to desktop: verify SWAP & STAKING badges appear in Activities and Flatex credit headroom stays 30.000,00 €!
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.getByRole('link', { name: 'Aktivitäten' }).click();
    await expect(page.getByText('SWAP', { exact: true }).first()).toBeVisible();
    await expect(page.getByText('STAKING', { exact: true }).first()).toBeVisible();

    await page.getByRole('link', { name: /Finanzierung/ }).first().click();
    await expect(page.getByText('30.000,00').first()).toBeVisible();

    // Axe accessibility check on /integrations (0 critical/serious violations)
    await page.goto('/integrations?scope=all', { waitUntil: 'networkidle' });
    const axe = await new AxeBuilder({ page }).analyze();
    const serious = axe.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
    expect(serious, `Axe violations on /integrations: ${JSON.stringify(serious, null, 2)}`).toEqual([]);

    expect(errors, `Console/page errors: ${errors.join('; ')}`).toEqual([]);
  });
});
