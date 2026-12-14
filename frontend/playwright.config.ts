import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './tests',
  timeout: 45_000,
  retries: 0,
  // K38: Each mutating test spawns its own isolated OpenPortfolio server + fresh SQLite DB
  // via tests/fixtures.ts (never sharing mutable state across tests or workers).
  use: {
    locale: 'de-AT',
    timezoneId: 'Europe/Vienna',
    reducedMotion: 'reduce',
  },
  projects: [
    {
      name: 'chromium',
      use: { browserName: 'chromium' },
    },
  ],
});
