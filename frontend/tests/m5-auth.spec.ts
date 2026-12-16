import { test as base, expect, type Page } from '@playwright/test';
import { startIsolatedServer, type IsolatedServer } from './fixtures';

const M5_TEST_PASSWORD = 'M5-Synthetic-Test-Passphrase-2026!';
const M5_TEST_OWNER_HASH =
  '$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s';

const authTest = base.extend<{ authServer: IsolatedServer }>({
  authServer: async ({}, use) => {
    const srv = await startIsolatedServer('m5auth', {
      OPENPORTFOLIO_OWNER_PASSWORD_HASH: M5_TEST_OWNER_HASH,
      // Local HTTP-only Playwright origin: explicit development override; production keeps Secure cookies.
      OPENPORTFOLIO_COOKIE_SECURE: 'false',
    });
    try {
      await use(srv);
    } finally {
      await srv.stop();
    }
  },
  baseURL: async ({ authServer }, use) => {
    await use(authServer.baseURL);
  },
});

async function loginViaUI(page: Page, password: string) {
  await page.getByLabel('Passwort').fill(password);
  await page.getByRole('button', { name: 'Anmelden' }).click();
}

authTest('M5: login redirect, generic error, original destination, logout and PWA cache boundary', async ({
  page,
  context,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto('/positions?scope=flatex&asOf=2026-12-11', { waitUntil: 'networkidle' });
  await expect(page).toHaveURL(/\/login\?/);
  await expect(page.getByRole('heading', { name: 'Anmeldung' })).toBeVisible();
  await expect(page.getByLabel('Benutzername')).toHaveValue('owner');

  await loginViaUI(page, 'definitely-wrong-password');
  const alert = page.getByRole('alert');
  await expect(alert).toBeVisible();
  await expect(alert).toContainText('Anmeldung fehlgeschlagen');
  await expect(alert).not.toContainText('Passwort falsch');
  await expect(page).toHaveURL(/\/login/);

  await loginViaUI(page, M5_TEST_PASSWORD);
  await expect(page).toHaveURL(/\/positions\?scope=flatex&asOf=2026-12-11/);
  await expect(page.getByRole('heading', { name: /Positionen/ })).toBeVisible();

  const cookies = await context.cookies();
  const sessionCookie = cookies.find((c) => c.name.includes('openportfolio_session'));
  expect(sessionCookie, 'session cookie must be set').toBeTruthy();
  expect(sessionCookie!.httpOnly).toBe(true);
  expect(sessionCookie!.sameSite).toBe('Strict');

  // Service Worker cache must contain only static app-shell assets, never API or health responses.
  const cachedUrls = await page.evaluate(async () => {
    if (!('caches' in window)) return [];
    const out: string[] = [];
    for (const cacheName of await caches.keys()) {
      const cache = await caches.open(cacheName);
      for (const req of await cache.keys()) out.push(req.url);
    }
    return out;
  });
  expect(cachedUrls.filter((url) => url.includes('/api/') || url.includes('/healthz'))).toEqual([]);

  await page.getByRole('button', { name: 'Abmelden' }).click();
  await expect(page).toHaveURL(/\/login/);
  const unauthStatus = await page.evaluate(async () => (await fetch('/api/v1/summary?scope=all')).status);
  expect(unauthStatus).toBe(401);

  await page.goto('/overview?scope=all');
  await expect(page).toHaveURL(/\/login\?/);
});

authTest('M5: lost session during use shows expired notice and returns to login', async ({ page, context }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto('/login?next=%2Foverview%3Fscope%3Dall', { waitUntil: 'networkidle' });
  await loginViaUI(page, M5_TEST_PASSWORD);
  await expect(page).toHaveURL(/\/overview\?scope=all/);
  await expect(page.getByText('Nettovermögen (Gesamtvermögen)')).toBeVisible();

  await context.clearCookies();
  await page.getByRole('link', { name: 'Importvorschau', exact: true }).click();
  await expect(page).toHaveURL(/\/login\?.*reason=expired/);
  await expect(page.getByText('Deine Sitzung ist abgelaufen. Bitte melde dich erneut an.')).toBeVisible();

  // Re-login returns to the originally requested protected page.
  await loginViaUI(page, M5_TEST_PASSWORD);
  await expect(page).toHaveURL(/\/imports/);
  await expect(page.getByRole('heading', { name: 'Importvorschau & Dublettenprüfung' })).toBeVisible();
});
