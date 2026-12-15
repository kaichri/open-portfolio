import { useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowLeft, ShieldCheck, ShieldOff } from 'lucide-react';
import type { EChartsCoreOption } from 'echarts/core';
import { dec, usePositionDetail, type PortfolioScope } from '@/lib/api';
import { useValuationDate } from '@/lib/valuationDate';
import { formatCurrency, formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { cn } from '@/lib/utils';
import { Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

export function PositionDetailPage({
  instrumentId,
  scope,
}: {
  instrumentId: string;
  scope: PortfolioScope;
}) {
  const { resolved } = useTheme();
  const { asOf, isHistorical, ready } = useValuationDate();
  const [offset, setOffset] = useState(0);
  const pageSize = 50;
  const detailQ = usePositionDetail(instrumentId, scope, asOf, { limit: pageSize, offset, enabled: ready });
  const isDark = resolved === 'dark';
  const backSearch = isHistorical ? { scope, asOf } : { scope };

  const quotes = useMemo(() => detailQ.data?.quotes ?? [], [detailQ.data]);

  const chartOption: EChartsCoreOption = useMemo(
    () => ({
      backgroundColor: 'transparent',
      grid: { left: 12, right: 16, top: 18, bottom: 24, containLabel: true },
      tooltip: { trigger: 'axis' },
      xAxis: {
        type: 'category',
        data: quotes.map((q) => formatDateAT(q.quoteDate)),
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        scale: true,
        splitLine: { lineStyle: { color: isDark ? 'rgba(52,71,95,0.5)' : 'rgba(212,222,234,0.8)', type: 'dashed' } },
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11 },
      },
      series: [
        {
          name: 'Historischer Kurs',
          type: 'line',
          data: quotes.map((q) => dec(q.price)),
          connectNulls: false,
          smooth: 0.15,
          lineStyle: { width: 2.25, color: isDark ? '#A2B8FF' : '#244DB3' },
          itemStyle: { color: isDark ? '#A2B8FF' : '#244DB3' },
        },
      ],
    }),
    [quotes, isDark],
  );

  if (detailQ.isError) {
    return <QueryErrorPanel title="Wertpapierdetail nicht verfügbar" error={detailQ.error} onRetry={() => void detailQ.refetch()} />;
  }
  if (detailQ.isPending || !detailQ.data) {
    return <Skeleton className="h-[400px]" />;
  }

  const holding = detailQ.data.position;
  const activities = detailQ.data.activities ?? [];
  const pnlNum = dec(holding.unrealizedPnlEur);
  const pnlPct = dec(holding.unrealizedPnlPct);
  const realizedPlusDiv = (dec(holding.realizedPnlEur) ?? 0) + (dec(holding.dividendsNetEur) ?? 0);
  const unit = holding.provider === 'COINBASE' ? holding.shortTicker : 'Stk.';

  return (
    <div className="space-y-4">
      <Link
        to="/positions"
        search={backSearch}
        className="inline-flex min-h-[36px] items-center gap-1.5 text-[13px] font-medium text-[var(--op-accent)] hover:underline"
      >
        <ArrowLeft className="h-4 w-4" aria-hidden="true" />
        Zurück zu Positionen
      </Link>

      <Panel className="p-4 sm:p-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-mono-data rounded bg-[var(--op-surface-subtle)] px-2 py-0.5 text-[12px] font-medium">
                {holding.isin ?? holding.cryptoId}
              </span>
              <StatusBadge variant="neutral">{holding.assetClass}</StatusBadge>
              <StatusBadge variant="neutral">{holding.accountName}</StatusBadge>
              {holding.collateralEligible ? (
                <StatusBadge variant="positive">
                  <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" />
                  Flatex-Sicherheit ({formatPercent(dec(holding.lendingRatioPct))})
                </StatusBadge>
              ) : (
                <StatusBadge variant="neutral">
                  <ShieldOff className="h-3.5 w-3.5" aria-hidden="true" />
                  Nicht beleihbar
                </StatusBadge>
              )}
            </div>
            <h1 className="mt-2 text-[22px] font-bold tracking-[-0.02em]">{holding.name}</h1>
            <p className="mt-0.5 text-[12.5px] text-[var(--op-muted)]">
              Kursquelle: {holding.quoteSource} · Stichtag: {holding.quoteDate ? formatDateAT(holding.quoteDate) : '—'}
            </p>
          </div>

          <div className="text-left sm:text-right">
            <div className="text-[12px] text-[var(--op-muted)]">Aktueller Positionswert</div>
            <div className="text-[28px] font-bold tabular-nums">
              {holding.marketValueEur === null ? <StatusBadge variant="warning" showIcon>Kein aktueller Kurs</StatusBadge> : formatEUR(dec(holding.marketValueEur))}
            </div>
            {pnlNum !== null && (
              <div className={cn('text-[13.5px] font-semibold tabular-nums', pnlNum >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                {formatEUR(pnlNum, { signed: true })} ({formatPercent(pnlPct, { signed: true })})
              </div>
            )}
          </div>
        </div>

        <dl className="mt-4 grid grid-cols-2 gap-4 border-t border-[var(--op-divider)] pt-4 sm:grid-cols-5">
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Bestand</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">
              {formatQuantity(holding.quantity, holding.quantityScale)} {unit}
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Stückkurs ({holding.priceCurrency})</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">
              {holding.priceOriginal === null ? '—' : formatCurrency(dec(holding.priceOriginal), holding.priceCurrency)}
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">FIFO-Einstand gesamt</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">{formatEUR(dec(holding.costBasisEur))}</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Ø Einstand / Stück</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">{formatEUR(dec(holding.averageUnitCostEur))}</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Realisiert + Erträge</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums text-[var(--op-positive)]">
              {formatEUR(realizedPlusDiv, { signed: true })}
            </dd>
          </div>
        </dl>
      </Panel>

      <Panel>
        <PanelHeader
          title="Kurshistorie"
          subtitle={quotes.length > 0 ? `${quotes.length} gespeicherte Kursbeobachtungen (${holding.venue || holding.priceCurrency})` : 'Keine Kursbeobachtungen in SQLite hinterlegt'}
        />
        <div className="p-4">
          {quotes.length === 0 ? (
            <div className="rounded-[6px] bg-[var(--op-warning-soft)] p-4 text-[13px] text-[var(--op-warning)]">
              Für dieses Instrument liegen keine Kursbeobachtungen vor — die Kurve bleibt bewusst leer ohne Ersatzwert.
            </div>
          ) : (
            <EChartBox option={chartOption} height={260} ariaLabel={`Kursverlauf für ${holding.name}`} />
          )}
        </div>
        {(detailQ.data.totalActivities ?? activities.length) > pageSize && (
          <div className="flex items-center justify-between border-t border-[var(--op-divider)] px-4 py-2.5 text-[12.5px] text-[var(--op-muted)]">
            <span className="tabular-nums">
              Zeige {offset + 1}–{Math.min(offset + activities.length, detailQ.data.totalActivities ?? activities.length)} von{' '}
              {detailQ.data.totalActivities ?? activities.length}
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={offset === 0}
                onClick={() => setOffset((v) => Math.max(0, v - pageSize))}
                className="rounded-[5px] border border-[var(--op-divider)] px-2.5 py-1 text-[12px] font-medium text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
              >
                Zurück
              </button>
              <button
                type="button"
                disabled={!detailQ.data.hasMore}
                onClick={() => setOffset((v) => v + pageSize)}
                className="rounded-[5px] border border-[var(--op-divider)] px-2.5 py-1 text-[12px] font-medium text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
              >
                Weiter
              </button>
            </div>
          </div>
        )}
      </Panel>

      <Panel>
        <PanelHeader
          title="Zugehörige Buchungen"
          subtitle="Direkte Verknüpfung zum unveränderlichen SQLite-Ledger"
          action={
            <Link to="/activity" search={backSearch} className="text-[12.5px] font-medium text-[var(--op-accent)] hover:underline">
              Alle Aktivitäten anzeigen
            </Link>
          }
        />
        <div className="divide-y divide-[var(--op-divider)]/60">
          {activities.length === 0 ? (
            <p className="p-4 text-[13px] text-[var(--op-muted)]">Keine Buchungen für dieses Instrument vorhanden.</p>
          ) : (
            activities.map((a) => {
              const cashLeg = a.legs.find((l) => l.legRole === 'CASH');
              const posLeg = a.legs.find((l) => l.legRole === 'POSITION');
              return (
                <div key={a.id} className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-[13px]">
                  <div>
                    <span className="font-semibold">{a.eventType}</span>
                    {a.status === 'REVERSED' && <StatusBadge variant="neutral" className="ml-2">Storniert</StatusBadge>}
                    {' · '}
                    {formatDateAT(a.tradeDate)}
                    <div className="text-[12px] text-[var(--op-muted)]">
                      {a.sourceType}
                      {a.externalReference && (
                        <>
                          {' · Ref '}
                          <span className="font-mono-data">{a.externalReference}</span>
                        </>
                      )}
                    </div>
                  </div>
                  <div className="text-right tabular-nums">
                    {cashLeg && <div className="font-semibold">{formatEUR(dec(cashLeg.amount), { signed: true })}</div>}
                    {posLeg?.quantity && <div className="text-[12px] text-[var(--op-muted)]">{formatQuantity(posLeg.quantity, holding.quantityScale)} {unit}</div>}
                  </div>
                </div>
              );
            })
          )}
        </div>
        {(detailQ.data.totalActivities ?? activities.length) > pageSize && (
          <div className="flex items-center justify-between border-t border-[var(--op-divider)] px-4 py-2.5 text-[12.5px] text-[var(--op-muted)]">
            <span className="tabular-nums">
              Zeige {offset + 1}–{Math.min(offset + activities.length, detailQ.data.totalActivities ?? activities.length)} von{' '}
              {detailQ.data.totalActivities ?? activities.length}
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={offset === 0}
                onClick={() => setOffset((v) => Math.max(0, v - pageSize))}
                className="rounded-[5px] border border-[var(--op-divider)] px-2.5 py-1 text-[12px] font-medium text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
              >
                Zurück
              </button>
              <button
                type="button"
                disabled={!detailQ.data.hasMore}
                onClick={() => setOffset((v) => v + pageSize)}
                className="rounded-[5px] border border-[var(--op-divider)] px-2.5 py-1 text-[12px] font-medium text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
              >
                Weiter
              </button>
            </div>
          </div>
        )}
      </Panel>
    </div>
  );
}
