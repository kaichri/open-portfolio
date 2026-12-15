import { expect, test } from './fixtures';
import AxeBuilder from '@axe-core/playwright';

test.describe('M4.1f Valuation Date (K09), CSP/404 Security (K32/K33) & Scoped Detail (K37)', () => {
  test('K09: Valuation date picker updates URL & backend queries across views, Back navigation and reset', async ({
    page,
    baseURL,
  }) => {
    const consoleErrors: string[] = [];
    const pageErrors: string[] = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => pageErrors.push(err.message));

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${baseURL}/overview?scope=all`, { waitUntil: 'networkidle' });

    // Synthetic default date is resolved via /healthz (2026-12-11) -> 110.000,00 €
    const dateInput = page.getByLabel('Bewertungsstichtag');
    await expect(dateInput).toHaveValue('2026-12-11');
    await expect(page.getByText(/110\.000,00/).first()).toBeVisible();

    // Change valuation date to historical 2026-06-30 -> URL & backend recalculate
    await dateInput.fill('2026-06-30');
    await expect(page).toHaveURL(/asOf=2026-06-30/);
    await expect(page.getByRole('button', { name: 'Aktuell' })).toBeVisible();

    // Navigate to Positions, Financing, Activity and verify asOf=2026-06-30 persists
    await page.getByRole('link', { name: 'Positionen' }).first().click();
    await expect(page).toHaveURL(/\/positions.*asOf=2026-06-30/);
    await expect(dateInput).toHaveValue('2026-06-30');

    await page.getByRole('link', { name: /Finanzierung/ }).first().click();
    await expect(page).toHaveURL(/\/financing.*asOf=2026-06-30/);
    await expect(dateInput).toHaveValue('2026-06-30');

    // Browser Back preserves asOf=2026-06-30
    await page.goBack();
    await expect(page).toHaveURL(/\/positions.*asOf=2026-06-30/);
    await expect(dateInput).toHaveValue('2026-06-30');

    // Reset to default date -> back to 2026-12-11
    await page.getByRole('button', { name: 'Aktuell' }).click();
    await expect(dateInput).toHaveValue('2026-12-11');
    await page.getByRole('link', { name: 'Übersicht' }).first().click();
    await expect(page.getByText(/110\.000,00/).first()).toBeVisible();

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });

  test('K32/K33/K37: Strict CSP without violations, missing static chunk 404, 405 Allow, scoped detail & a11y', async ({
    page,
    request,
    baseURL,
  }) => {
    const consoleErrors: string[] = [];
    const pageErrors: string[] = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => pageErrors.push(err.message));

    // K32: Missing static JS chunk MUST return 404 (not 200 text/html SPA fallback)
    const missingAsset = await request.get(`${baseURL}/assets/does-not-exist-m41f.js`);
    expect(missingAsset.status()).toBe(404);

    // K33: HTML route emits CSP & Permissions-Policy; API emits Cache-Control: no-store; wrong method returns 405 + Allow
    const htmlResp = await request.get(`${baseURL}/overview`);
    expect(htmlResp.status()).toBe(200);
    expect(htmlResp.headers()['content-security-policy']).toContain("default-src 'self'");
    expect(htmlResp.headers()['permissions-policy']).toContain('camera=()');

    const apiSummary = await request.get(`${baseURL}/api/v1/summary?scope=all&asOf=2026-12-11`);
    expect(apiSummary.status()).toBe(200);
    expect(apiSummary.headers()['cache-control']).toBe('no-store');

    const wrongMethod = await request.delete(`${baseURL}/api/v1/summary`);
    expect(wrongMethod.status()).toBe(405);
    expect(wrongMethod.headers()['allow']).toContain('GET');

    // K37: Flatex instrument requested under scope=coinbase MUST return 404 (no fallback to scope=all)
    const posRes = await request.get(`${baseURL}/api/v1/positions?scope=flatex&asOf=2026-12-11`);
    expect(posRes.status()).toBe(200);
    const posJson = (await posRes.json()) as { items: { instrumentId: string }[] };
    expect(posJson.items.length).toBeGreaterThan(0);
    const flatexInstId = posJson.items[0].instrumentId;

    const leakedRes = await request.get(
      `${baseURL}/api/v1/positions/${encodeURIComponent(flatexInstId)}?scope=coinbase&asOf=2026-12-11`,
    );
    expect(leakedRes.status()).toBe(404);

    // Visit key routes with active CSP and verify ZERO console/CSP/page errors + axe-core clean
    await page.setViewportSize({ width: 1440, height: 900 });
    for (const route of ['/overview', '/positions', '/activity', '/income', '/imports', '/integrations', '/financing']) {
      await page.goto(`${baseURL}${route}?scope=all`, { waitUntil: 'networkidle' });
      await expect(page.locator('main')).toBeVisible();
    }

    // Visit scoped position detail and run axe-core accessibility check
    await page.goto(`${baseURL}/positions/${encodeURIComponent(flatexInstId)}?scope=flatex`, {
      waitUntil: 'networkidle',
    });
    await expect(page.getByText('Zugehörige Buchungen')).toBeVisible();

    const axe = await new AxeBuilder({ page }).analyze();
    const severe = axe.violations.filter((v) => v.impact === 'critical' || v.impact === 'serious');
    expect(severe).toEqual([]);

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});
