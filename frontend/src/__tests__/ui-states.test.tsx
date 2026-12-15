import test from 'node:test';
import assert from 'node:assert/strict';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  computeRangeStart,
  isValidISODate,
  subtractMonthsISO,
  todayInViennaISO,
} from '@/lib/valuationDate';
import { formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { ApiProblemError } from '@/lib/api';
import { ThemeProvider } from '@/lib/theme';
import { Panel, QueryErrorPanel, StatusBadge } from '@/components/ui/primitives';
import { FinancingPage } from '@/pages/FinancingPage';

test('K09: Europe/Vienna midnight across CET winter New Year and CEST spring DST', () => {
  // Winter CET (UTC+1): 22:30Z is still 31.12.2025; 23:30Z is already 01.01.2026 in Vienna!
  assert.equal(todayInViennaISO(new Date('2025-12-31T22:30:00Z')), '2025-12-31');
  assert.equal(todayInViennaISO(new Date('2025-12-31T23:30:00Z')), '2026-01-01');

  // Summer CEST (UTC+2, after March DST transition): 21:30Z is 29.03.2026; 22:30Z is already 30.03.2026 in Vienna!
  assert.equal(todayInViennaISO(new Date('2026-03-29T21:30:00Z')), '2026-03-29');
  assert.equal(todayInViennaISO(new Date('2026-03-29T22:30:00Z')), '2026-03-30');
});

test('K09: strict ISO calendar validation and relative range calculations (leap year & year boundary)', () => {
  assert.equal(isValidISODate('2024-02-29'), true);
  assert.equal(isValidISODate('2025-02-29'), false);
  assert.equal(isValidISODate('2025-02-31'), false);
  assert.equal(isValidISODate('2026-13-01'), false);

  // Leap year clamping: 2024-02-29 - 1J => 2023-02-28
  assert.equal(computeRangeStart('2024-02-29', '1J'), '2023-02-28');
  assert.equal(computeRangeStart('2024-02-29', '1M'), '2024-01-29');

  // End-of-month clamping: 2026-03-31 - 1M => 2026-02-28
  assert.equal(subtractMonthsISO('2026-03-31', 1), '2026-02-28');

  // Year boundary: 2026-01-15 - 1M => 2025-12-15, YTD => 2026-01-01, 1J => 2025-01-15, MAX => 2016-01-15
  assert.equal(computeRangeStart('2026-01-15', '1M'), '2025-12-15');
  assert.equal(computeRangeStart('2026-01-15', '3M'), '2025-10-15');
  assert.equal(computeRangeStart('2026-01-15', 'YTD'), '2026-01-01');
  assert.equal(computeRangeStart('2026-01-15', '1J'), '2025-01-15');
  assert.equal(computeRangeStart('2026-01-15', 'MAX'), '2016-01-15');
});

test('K35: Austrian formatting never renders misleading zero for null/missing metrics', () => {
  assert.equal(formatEUR(null), '—');
  assert.equal(formatEUR(undefined), '—');
  assert.equal(formatPercent(null), '—');
  assert.equal(formatPercent(undefined), '—');
  assert.equal(formatDateAT('2026-12-11'), '11.12.2026');
  assert.match(formatQuantity('0.12345678', 8), /0,12345678/);
});

test('K35: QueryErrorPanel renders RFC 7807 error code, detail, requestId and Retry button', () => {
  const err = new ApiProblemError(503, 'SQLITE_BUSY', 'Datenbank vorübergehend ausgelastet', 'req-m41f-123');
  const html = renderToStaticMarkup(
    <QueryErrorPanel title="Portfolio konnte nicht geladen werden" error={err} onRetry={() => {}} />,
  );
  assert.match(html, /Portfolio konnte nicht geladen werden/);
  assert.match(html, /SQLITE_BUSY/);
  assert.match(html, /Datenbank vorübergehend ausgelastet/);
  assert.match(html, /req-m41f-123/);
  assert.match(html, /Erneut versuchen|Erneut laden/);
});

test('K35: StatusBadge & Panel render explicit missing/unconfirmed rule provenance states', () => {
  const html = renderToStaticMarkup(
    <Panel>
      <StatusBadge variant="warning" showIcon>
        Fehlende Beleihungsregel (0 % Sicherheit)
      </StatusBadge>
      <StatusBadge variant="neutral">Nutzerkonfiguriert (IN-04)</StatusBadge>
      <StatusBadge variant="positive">Vertraglich bestätigt</StatusBadge>
    </Panel>,
  );
  assert.match(html, /Fehlende Beleihungsregel \(0 % Sicherheit\)/);
  assert.match(html, /Nutzerkonfiguriert \(IN-04\)/);
  assert.match(html, /Vertraglich bestätigt/);
});

test('K35/K36: FinancingPage renders clear empty-DB guidance on 404 NO_CREDIT_FACILITY without fake defaults', async () => {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, retryOnMount: false, staleTime: Infinity } },
  });
  const asOf = todayInViennaISO();
  await qc
    .fetchQuery({
      queryKey: ['credit-risk', asOf],
      queryFn: async () => {
        throw new ApiProblemError(404, 'NO_CREDIT_FACILITY', 'no credit facility configured');
      },
    })
    .catch(() => {});

  const html = renderToStaticMarkup(
    <ThemeProvider>
      <QueryClientProvider client={qc}>
        <FinancingPage scope="all" />
      </QueryClientProvider>
    </ThemeProvider>,
  );
  assert.match(html, /Noch keine Kreditfazilität konfiguriert/);
  assert.match(html, /IN-04/);
  assert.doesNotMatch(html, /60,00 %/);
});
