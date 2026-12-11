import { useMemo } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowLeft, ShieldCheck, ShieldOff } from 'lucide-react';
import type { EChartsCoreOption } from 'echarts/core';
import {
  SYNTHETIC_ACTIVITIES,
  SYNTHETIC_HOLDINGS,
  type PortfolioScope,
} from '@/data/syntheticPortfolio';
import { formatCurrency, formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { cn } from '@/lib/utils';
import { Panel, PanelHeader, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

export function PositionDetailPage({
  instrumentId,
  scope,
}: {
  instrumentId: string;
  scope: PortfolioScope;
}) {
  const { resolved } = useTheme();
  const holding = SYNTHETIC_HOLDINGS.find((h) => h.id === instrumentId);

  const activities = useMemo(
    () => SYNTHETIC_ACTIVITIES.filter((a) => a.instrumentId === instrumentId),
    [instrumentId],
  );

  const isDark = resolved === 'dark';
  const chartOption: EChartsCoreOption = useMemo(() => {
    const base = holding?.priceEUR ?? holding?.avgEntryEUR ?? 100;
    const pts = [0.89, 0.92, 0.91, 0.95, 0.98, 1.0].map((m) => Number((base * m).toFixed(2)));
    const dates = ['01.07.2026', '01.08.2026', '01.09.2026', '01.10.2026', '01.11.2026', '11.12.2026'];
    return {
      backgroundColor: 'transparent',
      grid: { left: 12, right: 16, top: 18, bottom: 24, containLabel: true },
      tooltip: { trigger: 'axis' },
      xAxis: {
        type: 'category',
        data: dates,
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: isDark ? 'rgba(52,71,95,0.5)' : 'rgba(212,222,234,0.8)', type: 'dashed' } },
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11, formatter: (v: number) => formatEUR(v) },
      },
      series: [
        {
          name: 'Stückkurs (EUR)',
          type: 'line',
          data: holding?.quoteQuality === 'MISSING' ? [base, base * 1.02, null, null, null, null] : pts,
          connectNulls: false,
          smooth: 0.15,
          lineStyle: { width: 2.25, color: isDark ? '#A2B8FF' : '#244DB3' },
          itemStyle: { color: isDark ? '#A2B8FF' : '#244DB3' },
        },
      ],
    };
  }, [holding, isDark]);

  if (!holding) {
    return (
      <Panel className="p-6">
        <p className="text-[16px] font-semibold">Instrument nicht gefunden</p>
        <Link to="/positions" search={{ scope }} className="mt-3 inline-flex items-center gap-1.5 text-[13px] font-medium text-[var(--op-accent)]">
          <ArrowLeft className="h-4 w-4" aria-hidden="true" />
          Zurück zur Positionsliste
        </Link>
      </Panel>
    );
  }

  return (
    <div className="space-y-4">
      <Link
        to="/positions"
        search={{ scope }}
        className="inline-flex min-h-[36px] items-center gap-1.5 text-[13px] font-medium text-[var(--op-accent)] hover:underline"
      >
        <ArrowLeft className="h-4 w-4" aria-hidden="true" />
        Zurück zu Positionen
      </Link>

      {/* Position Header (UI07 / R04) */}
      <Panel className="p-4 sm:p-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-mono-data rounded bg-[var(--op-surface-subtle)] px-2 py-0.5 text-[12px] font-medium">
                {holding.isin ?? holding.cryptoId}
              </span>
              <StatusBadge variant="neutral">{holding.assetClass}</StatusBadge>
              <StatusBadge variant="neutral">{holding.account}</StatusBadge>
              {holding.collateralEligible ? (
                <StatusBadge variant="positive">
                  <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" />
                  Flatex-Sicherheit ({holding.lendingRatioPct} %)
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
              Kursquelle: {holding.quoteSource} · Stand: {holding.quoteObservedAt}
            </p>
          </div>

          <div className="text-left sm:text-right">
            <div className="text-[12px] text-[var(--op-muted)]">Aktueller Positionswert</div>
            <div className="text-[28px] font-bold tabular-nums">
              {holding.marketValueEUR === null ? <StatusBadge variant="warning" showIcon>Kein aktueller Kurs</StatusBadge> : formatEUR(holding.marketValueEUR)}
            </div>
            {holding.unrealizedPnlEUR !== null && (
              <div className={cn('text-[13.5px] font-semibold tabular-nums', holding.unrealizedPnlEUR >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                {formatEUR(holding.unrealizedPnlEUR, { signed: true })} ({formatPercent(holding.unrealizedPnlPct, { signed: true })})
              </div>
            )}
          </div>
        </div>

        <dl className="mt-4 grid grid-cols-2 gap-4 border-t border-[var(--op-divider)] pt-4 sm:grid-cols-5">
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Bestand</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">
              {formatQuantity(holding.quantity, holding.quantityDecimals)} {holding.unitLabel}
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Stückkurs ({holding.priceCurrency})</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">
              {holding.priceOriginal === null ? '—' : formatCurrency(holding.priceOriginal, holding.priceCurrency)}
            </dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">FIFO-Einstand gesamt</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">{formatEUR(holding.costBasisEUR)}</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Ø Einstand / Stück</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums">{formatEUR(holding.avgEntryEUR)}</dd>
          </div>
          <div>
            <dt className="text-[12px] text-[var(--op-muted)]">Realisiert + Dividenden</dt>
            <dd className="mt-0.5 text-[15px] font-semibold tabular-nums text-[var(--op-positive)]">
              {formatEUR(holding.realizedPnlEUR + holding.dividendsEUR, { signed: true })}
            </dd>
          </div>
        </dl>
      </Panel>

      <Panel>
        <PanelHeader title="Kursverlauf (EUR)" subtitle="Synthetischer Verlauf · Datenlücken werden nicht interpoliert" />
        <div className="p-4">
          <EChartBox option={chartOption} height={260} ariaLabel={`Kursverlauf für ${holding.name}`} />
        </div>
      </Panel>

      <Panel>
        <PanelHeader
          title="Zugehörige Buchungen"
          subtitle="Direkte Verknüpfung zum unveränderlichen Ledger"
          action={
            <Link to="/activity" search={{ scope }} className="text-[12.5px] font-medium text-[var(--op-accent)] hover:underline">
              Alle Aktivitäten anzeigen
            </Link>
          }
        />
        <div className="divide-y divide-[var(--op-divider)]/60">
          {activities.length === 0 ? (
            <p className="p-4 text-[13px] text-[var(--op-muted)]">In der kompakten M2a-Beispielliste sind keine Einzelbuchungen für dieses Instrument hinterlegt.</p>
          ) : (
            activities.map((a) => (
              <div key={a.id} className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-[13px]">
                <div>
                  <span className="font-semibold">{a.type}</span> · {formatDateAT(a.tradeDate)}
                  <div className="text-[12px] text-[var(--op-muted)]">
                    {a.source} · Ref <span className="font-mono-data">{a.externalRef}</span>
                  </div>
                </div>
                <div className="text-right tabular-nums">
                  <div className="font-semibold">{formatEUR(a.netCashEUR, { signed: true })}</div>
                  {a.quantity && <div className="text-[12px] text-[var(--op-muted)]">{a.quantity}</div>}
                </div>
              </div>
            ))
          )}
        </div>
      </Panel>
    </div>
  );
}
