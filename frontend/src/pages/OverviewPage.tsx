import { useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { motion } from 'motion/react';
import {
  AlertTriangle,
  ArrowUpRight,
  ChevronRight,
  Landmark,
  ShieldAlert,
  Table2,
  TrendingDown,
  TrendingUp,
} from 'lucide-react';
import type { EChartsCoreOption } from 'echarts/core';
import {
  getTimeSeries,
  SCOPE_SUMMARIES,
  SYNTHETIC_HOLDINGS,
  type PortfolioScope,
  type TimeRange,
} from '@/data/syntheticPortfolio';
import { formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { cn } from '@/lib/utils';
import { AnimatedValue, Panel, PanelHeader, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

const RANGES: TimeRange[] = ['1M', '3M', 'YTD', '1J', 'MAX'];

export function OverviewPage({ scope }: { scope: PortfolioScope }) {
  const { resolved } = useTheme();
  const summary = SCOPE_SUMMARIES[scope];
  const [range, setRange] = useState<TimeRange>('1J');
  const [showValueSeries, setShowValueSeries] = useState(true);
  const [showInvestedSeries, setShowInvestedSeries] = useState(true);
  const [perfTab, setPerfTab] = useState<'twr' | 'drawdown'>('twr');
  const [showTableAlt, setShowTableAlt] = useState(false);

  const series = useMemo(() => getTimeSeries(scope, range), [scope, range]);
  const holdings = useMemo(
    () => SYNTHETIC_HOLDINGS.filter((h) => h.status === 'OPEN' && (scope === 'all' || h.scope === scope)),
    [scope],
  );

  // Compute gross allocation by asset class (known valued positions + positive cash)
  const allocationGroups = useMemo(() => {
    const map = new Map<string, number>();
    for (const h of holdings) {
      if (h.marketValueEUR !== null) {
        map.set(h.assetClass, (map.get(h.assetClass) ?? 0) + h.marketValueEUR);
      }
    }
    if (summary.cashEUR > 0) {
      map.set('Cash', summary.cashEUR);
    }
    const denom = summary.grossEUR;
    return Array.from(map.entries())
      .map(([name, value]) => ({ name, value, pct: denom > 0 ? (value / denom) * 100 : 0 }))
      .sort((a, b) => b.value - a.value);
  }, [holdings, summary.cashEUR, summary.grossEUR]);

  const isDark = resolved === 'dark';
  const axisLabelColor = isDark ? '#A7B7C9' : '#4F6075';
  const splitLineColor = isDark ? 'rgba(52, 71, 95, 0.55)' : 'rgba(212, 222, 234, 0.85)';
  const chart1 = isDark ? '#A2B8FF' : '#244DB3';
  const chart2 = isDark ? '#75DBAB' : '#116344';
  const negColor = isDark ? '#FF9D9F' : '#A4313A';
  const tooltipBg = isDark ? '#18222F' : '#FFFFFF';
  const tooltipBorder = isDark ? '#34475F' : '#D4DEEA';
  const tooltipText = isDark ? '#E9EFF7' : '#172334';

  const valueChartOption: EChartsCoreOption = useMemo(
    () => ({
      backgroundColor: 'transparent',
      grid: { left: 12, right: 16, top: 18, bottom: 26, containLabel: true },
      tooltip: {
        trigger: 'axis',
        backgroundColor: tooltipBg,
        borderColor: tooltipBorder,
        textStyle: { color: tooltipText, fontSize: 12 },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : [];
          if (!list.length) return '';
          const idx = (list[0] as { dataIndex?: number }).dataIndex ?? 0;
          const pt = series[idx];
          if (!pt) return '';
          const lines = [`<strong>${formatDateAT(pt.date)}</strong>`];
          if (pt.status === 'GAP') {
            lines.push(`<span style="color:${isDark ? '#F7C368' : '#7D5000'}">Datenlücke — kein interpolierter Wert</span>`);
          }
          for (const item of list as { seriesName: string; value: number | null; color: string }[]) {
            const val = item.value === null || item.value === undefined ? 'Keine Bewertung' : formatEUR(item.value);
            lines.push(`<span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${item.color};margin-right:6px;"></span>${item.seriesName}: <strong>${val}</strong>`);
          }
          return lines.join('<br/>');
        },
      },
      xAxis: {
        type: 'category',
        data: series.map((p) => formatDateAT(p.date)),
        axisLine: { lineStyle: { color: splitLineColor } },
        axisLabel: { color: axisLabelColor, fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: splitLineColor, type: 'dashed' } },
        axisLabel: {
          color: axisLabelColor,
          fontSize: 11,
          formatter: (v: number) => `${Math.round(v / 1000)}k €`,
        },
      },
      series: [
        ...(showValueSeries
          ? [
              {
                name: 'Nettovermögen (EUR)',
                type: 'line',
                data: series.map((p) => p.portfolioValueEUR),
                connectNulls: false, // Never silently interpolate missing valuation points (UI08)!
                smooth: 0.18,
                symbol: 'circle',
                symbolSize: 5,
                lineStyle: { width: 2.5, color: chart1 },
                itemStyle: { color: chart1 },
                areaStyle: {
                  color: {
                    type: 'linear',
                    x: 0,
                    y: 0,
                    x2: 0,
                    y2: 1,
                    colorStops: [
                      { offset: 0, color: isDark ? 'rgba(162,184,255,0.22)' : 'rgba(36,77,179,0.16)' },
                      { offset: 1, color: 'rgba(36,77,179,0.0)' },
                    ],
                  },
                },
              },
            ]
          : []),
        ...(showInvestedSeries
          ? [
              {
                name: 'Investiertes Kapital (EUR)',
                type: 'line',
                data: series.map((p) => p.investedCapitalEUR),
                smooth: 0.1,
                symbol: 'none',
                lineStyle: { width: 1.75, type: 'dashed', color: chart2 },
                itemStyle: { color: chart2 },
              },
            ]
          : []),
      ],
    }),
    [series, showValueSeries, showInvestedSeries, axisLabelColor, splitLineColor, chart1, chart2, tooltipBg, tooltipBorder, tooltipText, isDark],
  );

  const perfChartOption: EChartsCoreOption = useMemo(
    () => ({
      backgroundColor: 'transparent',
      grid: { left: 12, right: 16, top: 18, bottom: 26, containLabel: true },
      tooltip: {
        trigger: 'axis',
        backgroundColor: tooltipBg,
        borderColor: tooltipBorder,
        textStyle: { color: tooltipText, fontSize: 12 },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : [];
          if (!list.length) return '';
          const idx = (list[0] as { dataIndex?: number }).dataIndex ?? 0;
          const pt = series[idx];
          if (!pt) return '';
          if (pt.status === 'GAP') {
            return `<strong>${formatDateAT(pt.date)}</strong><br/>Datenlücke (Reihe unterbrochen)`;
          }
          const item = list[0] as { seriesName: string; value: number | null };
          const formatted =
            perfTab === 'twr'
              ? item.value === null ? '—' : formatPercent(item.value - 100, { signed: true })
              : formatPercent(item.value, { signed: true });
          return `<strong>${formatDateAT(pt.date)}</strong><br/>${item.seriesName}: <strong>${formatted}</strong>`;
        },
      },
      xAxis: {
        type: 'category',
        data: series.map((p) => formatDateAT(p.date)),
        axisLine: { lineStyle: { color: splitLineColor } },
        axisLabel: { color: axisLabelColor, fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        scale: perfTab === 'twr',
        splitLine: { lineStyle: { color: splitLineColor, type: 'dashed' } },
        axisLabel: {
          color: axisLabelColor,
          fontSize: 11,
          formatter: (v: number) => (perfTab === 'twr' ? `${(v - 100).toFixed(0)} %` : `${v.toFixed(0)} %`),
        },
      },
      series: [
        {
          name: perfTab === 'twr' ? 'TWR-Verlauf (Basis 100)' : 'Drawdown vom Höchststand',
          type: 'line',
          data: series.map((p) => (perfTab === 'twr' ? p.twrIndex : p.drawdownPct)),
          connectNulls: false,
          smooth: 0.15,
          symbol: 'circle',
          symbolSize: 5,
          lineStyle: { width: 2.25, color: perfTab === 'twr' ? chart2 : negColor },
          itemStyle: { color: perfTab === 'twr' ? chart2 : negColor },
          areaStyle:
            perfTab === 'drawdown'
              ? { color: isDark ? 'rgba(255,157,159,0.18)' : 'rgba(164,49,58,0.14)' }
              : undefined,
        },
      ],
    }),
    [series, perfTab, axisLabelColor, splitLineColor, chart2, negColor, tooltipBg, tooltipBorder, tooltipText, isDark],
  );

  const toggleSeries = (which: 'value' | 'invested', solo: boolean) => {
    if (solo) {
      setShowValueSeries(which === 'value');
      setShowInvestedSeries(which === 'invested');
      return;
    }
    if (which === 'value') setShowValueSeries((v) => !v);
    else setShowInvestedSeries((v) => !v);
  };

  return (
    <motion.div
      key={scope}
      initial={{ opacity: 0.85, y: 4 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: 0.18 }}
      className="space-y-4 md:space-y-5"
    >
      {/* Signature Wealth & Credit Balance Strip */}
      <div className="grid grid-cols-1 gap-4 min-[1200px]:grid-cols-12">
        <Panel className="min-[1200px]:col-span-8">
          <div className="p-4 sm:p-5">
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div>
                <div className="text-[12px] font-medium uppercase tracking-wider text-[var(--op-muted)]">
                  Nettovermögen ({summary.label})
                </div>
                <div className="mt-1 flex flex-wrap items-baseline gap-3">
                  <AnimatedValue
                    value={summary.netEUR}
                    formatter={(n) => formatEUR(n)}
                    className="text-[30px] font-bold tracking-[-0.025em] text-[var(--op-text)] sm:text-[36px]"
                  />
                  <span className="inline-flex items-center gap-1 text-[14px] font-semibold tabular-nums text-[var(--op-positive)]">
                    <TrendingUp className="h-4 w-4" aria-hidden="true" />
                    {formatEUR(summary.unrealizedPnlEUR, { signed: true })} ({formatPercent(summary.unrealizedPnlPct, { signed: true })})
                  </span>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {summary.dataQuality === 'PARTIAL' ? (
                  <StatusBadge variant="warning" showIcon>
                    Teilbewertung · {summary.missingCount} Kurslücke
                  </StatusBadge>
                ) : (
                  <StatusBadge variant="positive" showIcon>
                    Vollständig bewertet
                  </StatusBadge>
                )}
              </div>
            </div>

            {/* Explicit Brutto - Schulden = Netto equation */}
            <div className="mt-4 grid grid-cols-2 gap-3 border-t border-[var(--op-divider)] pt-4 sm:grid-cols-4">
              <BalanceMetric label="Anlagen (bewertet)" value={formatEUR(summary.assetsEUR)} />
              <BalanceMetric label="Positives Cash" value={formatEUR(summary.cashEUR)} />
              <BalanceMetric label="Bruttovermögen" value={formatEUR(summary.grossEUR)} subtle />
              <BalanceMetric
                label="Verbindlichkeiten"
                value={summary.liabilitiesEUR > 0 ? formatEUR(-summary.liabilitiesEUR) : formatEUR(0)}
                tone={summary.liabilitiesEUR > 0 ? 'negative' : 'neutral'}
              />
            </div>

            {summary.missingCount > 0 && (
              <div className="mt-3 flex items-start gap-2 rounded-[6px] bg-[var(--op-warning-soft)] px-3 py-2 text-[12px] text-[var(--op-warning)]">
                <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <span>
                  1 Position ({' '}
                  <Link to="/positions/$instrumentId" params={{ instrumentId: 'inst-gold-missing' }} search={{ scope }} className="underline font-medium">
                    Synthetic Physical Gold ETC
                  </Link>{' '}
                  ) hat am Stichtag keinen aktuellen Kurs und wird nicht stillschweigend mit 0 € in die Gesamtsumme eingerechnet.
                </span>
              </div>
            )}
          </div>
        </Panel>

        {/* Credit Headroom Card (explicitly labeled Preview M4, strictly Flatex collateral only) */}
        <Panel className="flex flex-col justify-between min-[1200px]:col-span-4">
          <div className="p-4 sm:p-5">
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Landmark className="h-4 w-4 text-[var(--op-accent)]" aria-hidden="true" />
                <span className="text-[14px] font-semibold">Flatex Wertpapierkredit</span>
              </div>
              <StatusBadge variant="warning">Vorschau · M4</StatusBadge>
            </div>

            {summary.creditIncluded ? (
              <>
                <div className="mt-3 flex items-baseline justify-between gap-2">
                  <div>
                    <div className="text-[12px] text-[var(--op-muted)]">Verfügbarer Puffer</div>
                    <AnimatedValue
                      value={summary.creditHeadroomEUR}
                      formatter={(n) => formatEUR(n)}
                      className="text-[24px] font-bold tracking-[-0.02em] text-[var(--op-positive)]"
                    />
                  </div>
                  <div className="text-right">
                    <div className="text-[12px] text-[var(--op-muted)]">Auslastung</div>
                    <div className="text-[18px] font-semibold tabular-nums">{formatPercent(summary.creditUtilizationPct)}</div>
                  </div>
                </div>

                {/* Utilization progress bar */}
                <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-[var(--op-surface-subtle)]" aria-hidden="true">
                  <div
                    className="h-full rounded-full bg-[var(--op-accent)] transition-all"
                    style={{ width: `${Math.min(100, summary.creditUtilizationPct)}%` }}
                  />
                </div>

                <dl className="mt-3 grid grid-cols-2 gap-x-4 gap-y-1.5 text-[12px]">
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Genutzt</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(summary.creditUsedEUR)}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Deckung</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(summary.availableCoverageEUR)}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Limit</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(summary.creditLimitEUR)}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Beleihung</dt>
                    <dd className="font-medium tabular-nums">60,00 %</dd>
                  </div>
                </dl>

                <div className="mt-3 flex items-center gap-1.5 text-[11.5px] text-[var(--op-muted)]">
                  <ShieldAlert className="h-3.5 w-3.5 shrink-0 text-[var(--op-accent)]" aria-hidden="true" />
                  <span>Coinbase-Assets &amp; -Cash strikt aus Sicherheiten ausgeschlossen.</span>
                </div>
              </>
            ) : (
              <div className="mt-4 rounded-[6px] bg-[var(--op-surface-subtle)] p-3 text-[12.5px] text-[var(--op-muted)]">
                Im Kontext <strong>Coinbase</strong> bestehen keine Wertpapierkredite. Coinbase-Bestände und Coinbase-Cash sind vertraglich und datenbankseitig von Flatex-Sicherheiten ausgeschlossen.
              </div>
            )}
          </div>

          <div className="border-t border-[var(--op-divider)] px-4 py-2.5 sm:px-5">
            <Link
              to="/financing"
              search={{ scope }}
              className="inline-flex items-center gap-1 text-[13px] font-medium text-[var(--op-accent)] hover:underline"
            >
              Sicherheiten &amp; Stressvorschau öffnen
              <ChevronRight className="h-4 w-4" aria-hidden="true" />
            </Link>
          </div>
        </Panel>
      </div>

      {/* Time Range Bar + Dual Chart Panels (side-by-side on >= 1536px per R01) */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div role="group" aria-label="Zeitraum wählen" className="inline-flex items-center gap-1 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-1">
          {RANGES.map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => setRange(r)}
              aria-pressed={range === r}
              className={cn(
                'min-h-[32px] rounded-[5px] px-3 text-[12.5px] font-medium transition-colors',
                range === r
                  ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                  : 'text-[var(--op-muted)] hover:text-[var(--op-text)]',
              )}
            >
              {r}
            </button>
          ))}
        </div>

        <button
          type="button"
          onClick={() => setShowTableAlt((v) => !v)}
          aria-pressed={showTableAlt}
          className="inline-flex min-h-[36px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-3 text-[12.5px] font-medium text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)]"
        >
          <Table2 className="h-3.5 w-3.5" aria-hidden="true" />
          {showTableAlt ? 'Diagrammansicht' : 'Tabellenalternative'}
        </button>
      </div>

      <div className="grid grid-cols-1 gap-4 min-[1536px]:grid-cols-2">
        <Panel>
          <PanelHeader
            title="Vermögensentwicklung (EUR)"
            subtitle="Nettovermögen vs. investiertes Kapital · Lücken ohne Interpolation"
            action={
              <div className="flex items-center gap-1.5" role="group" aria-label="Diagrammreihen schalten">
                <button
                  type="button"
                  onClick={(e) => toggleSeries('value', e.shiftKey)}
                  aria-pressed={showValueSeries}
                  title="Klick: ein/aus · Umschalt+Klick: Solo"
                  className={cn(
                    'inline-flex items-center gap-1.5 rounded-[6px] border px-2 py-1 text-[12px] font-medium',
                    showValueSeries
                      ? 'border-[var(--op-accent)] bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                      : 'border-[var(--op-divider)] text-[var(--op-muted)] opacity-60',
                  )}
                >
                  <span className="h-2 w-2 rounded-full bg-[var(--op-chart-1)]" aria-hidden="true" />
                  Wert
                </button>
                <button
                  type="button"
                  onClick={(e) => toggleSeries('invested', e.shiftKey)}
                  aria-pressed={showInvestedSeries}
                  title="Klick: ein/aus · Umschalt+Klick: Solo"
                  className={cn(
                    'inline-flex items-center gap-1.5 rounded-[6px] border px-2 py-1 text-[12px] font-medium',
                    showInvestedSeries
                      ? 'border-[var(--op-positive)] bg-[var(--op-positive-soft)] text-[var(--op-positive)]'
                      : 'border-[var(--op-divider)] text-[var(--op-muted)] opacity-60',
                  )}
                >
                  <span className="h-2 w-2 rounded-full bg-[var(--op-chart-2)]" aria-hidden="true" />
                  Kapital
                </button>
              </div>
            }
          />
          <div className="p-3 sm:p-4">
            {showTableAlt ? (
              <div className="op-scroll max-h-[280px] overflow-auto">
                <table className="w-full text-left text-[12.5px]">
                  <thead>
                    <tr className="border-b border-[var(--op-divider)] text-[var(--op-muted)]">
                      <th className="py-1.5 pr-3 font-medium">Stichtag</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Nettovermögen</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Investiert</th>
                      <th className="py-1.5 text-right font-medium">Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {series.map((pt) => (
                      <tr key={pt.date} className="border-b border-[var(--op-divider)]/60">
                        <td className="py-1.5 pr-3 tabular-nums">{formatDateAT(pt.date)}</td>
                        <td className="py-1.5 pr-3 text-right tabular-nums font-medium">
                          {pt.portfolioValueEUR === null ? 'Keine Bewertung' : formatEUR(pt.portfolioValueEUR)}
                        </td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{formatEUR(pt.investedCapitalEUR)}</td>
                        <td className="py-1.5 text-right">
                          {pt.status === 'GAP' ? <StatusBadge variant="warning">Lücke</StatusBadge> : 'OK'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <EChartBox option={valueChartOption} height={272} ariaLabel="Vermögensentwicklung in EUR" />
            )}
          </div>
        </Panel>

        <Panel>
          <PanelHeader
            title="Performance & Drawdown"
            subtitle="Zeitgewichtete Rendite (TWR) und Rückgang vom Höchststand"
            action={
              <div role="tablist" aria-label="Performance-Modus" className="inline-flex rounded-[6px] bg-[var(--op-surface-subtle)] p-0.5">
                <button
                  role="tab"
                  type="button"
                  aria-selected={perfTab === 'twr'}
                  onClick={() => setPerfTab('twr')}
                  className={cn(
                    'rounded-[5px] px-2.5 py-1 text-[12px] font-medium',
                    perfTab === 'twr' ? 'bg-[var(--op-surface)] text-[var(--op-accent)]' : 'text-[var(--op-muted)]',
                  )}
                >
                  TWR
                </button>
                <button
                  role="tab"
                  type="button"
                  aria-selected={perfTab === 'drawdown'}
                  onClick={() => setPerfTab('drawdown')}
                  className={cn(
                    'rounded-[5px] px-2.5 py-1 text-[12px] font-medium',
                    perfTab === 'drawdown' ? 'bg-[var(--op-surface)] text-[var(--op-negative)]' : 'text-[var(--op-muted)]',
                  )}
                >
                  Drawdown
                </button>
              </div>
            }
          />
          <div className="p-3 sm:p-4">
            <EChartBox option={perfChartOption} height={272} ariaLabel="Performance und Drawdown Verlauf" />
          </div>
        </Panel>
      </div>

      {/* Rendite-Überleitung & Allokation (2-col on >= 768px per responsive-layout.md) */}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
        <Panel>
          <PanelHeader title="Rendite- & Kostenüberleitung" subtitle="Deterministische Kennzahlen (M2a synthetische Referenz)" />
          <div className="grid grid-cols-2 gap-x-6 gap-y-3 p-4 sm:grid-cols-3 sm:p-5">
            <KpiItem label="TWR (Zeitgewichtet)" value={formatPercent(summary.twrPct, { signed: true })} tone="positive" />
            <KpiItem label="IZF (Geldgewichtet p.a.)" value={formatPercent(summary.izfPct, { signed: true })} tone="positive" />
            <KpiItem label="Max. Drawdown" value={formatPercent(summary.maxDrawdownPct, { signed: true })} tone="negative" />
            <KpiItem label="Realisiert (FIFO)" value={formatEUR(summary.realizedPnlEUR, { signed: true })} tone="positive" />
            <KpiItem label="Dividenden netto" value={formatEUR(summary.dividendsNetEUR, { signed: true })} tone="positive" />
            <KpiItem label="Gebühren & Steuern" value={formatEUR(-(summary.feesEUR + summary.taxesEUR))} tone="negative" />
          </div>
        </Panel>

        <Panel>
          <PanelHeader
            title="Brutto-Allokation nach Anlageklasse"
            subtitle={`Nenner: Bruttovermögen ${formatEUR(summary.grossEUR)} (Schulden separat)`}
            action={
              <Link to="/allocation" search={{ scope }} className="inline-flex items-center gap-1 text-[12.5px] font-medium text-[var(--op-accent)] hover:underline">
                Treemap
                <ArrowUpRight className="h-3.5 w-3.5" aria-hidden="true" />
              </Link>
            }
          />
          <div className="space-y-3 p-4 sm:p-5">
            {allocationGroups.map((g, idx) => {
              const barColors = ['bg-[var(--op-chart-1)]', 'bg-[var(--op-chart-2)]', 'bg-[var(--op-chart-3)]', 'bg-[var(--op-chart-4)]'];
              return (
                <Link
                  key={g.name}
                  to="/positions"
                  search={{ scope, assetClass: g.name === 'Cash' ? undefined : g.name }}
                  className="block rounded-[6px] p-1.5 -mx-1.5 transition-colors hover:bg-[var(--op-surface-subtle)]"
                >
                  <div className="flex items-baseline justify-between gap-2 text-[13px]">
                    <span className="font-medium text-[var(--op-text)]">{g.name}</span>
                    <span className="tabular-nums text-[var(--op-muted)]">
                      <strong className="text-[var(--op-text)]">{formatEUR(g.value)}</strong> · {formatPercent(g.pct)}
                    </span>
                  </div>
                  <div className="mt-1.5 h-2 w-full overflow-hidden rounded-full bg-[var(--op-surface-subtle)]">
                    <div className={cn('h-full rounded-full', barColors[idx % barColors.length])} style={{ width: `${Math.min(100, g.pct)}%` }} />
                  </div>
                </Link>
              );
            })}
          </div>
        </Panel>
      </div>

      {/* Top Holdings Quick View */}
      <Panel>
        <PanelHeader
          title="Offene Positionen"
          subtitle={`${holdings.length} Positionen im aktiven Kontext`}
          action={
            <Link to="/positions" search={{ scope }} className="inline-flex items-center gap-1 text-[13px] font-medium text-[var(--op-accent)] hover:underline">
              Alle Positionen &amp; Spalten
              <ChevronRight className="h-4 w-4" aria-hidden="true" />
            </Link>
          }
        />
        <div className="op-scroll overflow-x-auto">
          <table className="w-full min-w-[680px] text-left text-[13.5px]">
            <thead>
              <tr className="border-b border-[var(--op-divider)] text-[12px] text-[var(--op-muted)]">
                <th className="px-4 py-2.5 font-medium">Instrument</th>
                <th className="px-3 py-2.5 font-medium">Konto</th>
                <th className="px-3 py-2.5 text-right font-medium">Bestand</th>
                <th className="px-3 py-2.5 text-right font-medium">Marktwert</th>
                <th className="px-3 py-2.5 text-right font-medium">Ergebnis</th>
                <th className="px-4 py-2.5 text-right font-medium">Gewicht</th>
              </tr>
            </thead>
            <tbody>
              {holdings.map((h) => (
                <tr key={h.id} className="border-b border-[var(--op-divider)]/60 transition-colors hover:bg-[var(--op-surface-subtle)]/60">
                  <td className="px-4 py-3">
                    <Link
                      to="/positions/$instrumentId"
                      params={{ instrumentId: h.id }}
                      search={{ scope }}
                      className="font-medium text-[var(--op-text)] hover:text-[var(--op-accent)] hover:underline"
                    >
                      {h.name}
                    </Link>
                    <div className="mt-0.5 flex items-center gap-2 text-[11.5px] text-[var(--op-muted)]">
                      <span className="font-mono-data">{h.isin ?? h.cryptoId}</span>
                      <span>·</span>
                      <span>{h.assetClass}</span>
                    </div>
                  </td>
                  <td className="px-3 py-3 text-[12.5px] text-[var(--op-muted)] whitespace-nowrap">{h.account}</td>
                  <td className="px-3 py-3 text-right tabular-nums whitespace-nowrap">
                    {formatQuantity(h.quantity, h.quantityDecimals)} {h.unitLabel}
                  </td>
                  <td className="px-3 py-3 text-right font-medium tabular-nums whitespace-nowrap">
                    {h.marketValueEUR === null ? <StatusBadge variant="warning">Kurs fehlt</StatusBadge> : formatEUR(h.marketValueEUR)}
                  </td>
                  <td className="px-3 py-3 text-right tabular-nums whitespace-nowrap">
                    {h.unrealizedPnlEUR === null ? (
                      <span className="text-[var(--op-muted)]">—</span>
                    ) : (
                      <span className={cn('inline-flex items-center gap-1 font-medium', h.unrealizedPnlEUR >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                        {h.unrealizedPnlEUR >= 0 ? <TrendingUp className="h-3.5 w-3.5" aria-hidden="true" /> : <TrendingDown className="h-3.5 w-3.5" aria-hidden="true" />}
                        {formatEUR(h.unrealizedPnlEUR, { signed: true })} ({formatPercent(h.unrealizedPnlPct, { signed: true })})
                      </span>
                    )}
                  </td>
                  <td className="px-4 py-3 text-right tabular-nums whitespace-nowrap text-[var(--op-muted)]">
                    {h.weightPct === null ? '—' : formatPercent(h.weightPct)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Panel>
    </motion.div>
  );
}

function BalanceMetric({
  label,
  value,
  tone = 'neutral',
  subtle = false,
}: {
  label: string;
  value: string;
  tone?: 'neutral' | 'negative';
  subtle?: boolean;
}) {
  return (
    <div>
      <div className="text-[12px] text-[var(--op-muted)]">{label}</div>
      <div
        className={cn(
          'mt-0.5 text-[16px] font-semibold tabular-nums sm:text-[18px]',
          tone === 'negative' ? 'text-[var(--op-negative)]' : subtle ? 'text-[var(--op-text)]' : 'text-[var(--op-text)]',
        )}
      >
        {value}
      </div>
    </div>
  );
}

function KpiItem({ label, value, tone }: { label: string; value: string; tone: 'positive' | 'negative' | 'neutral' }) {
  return (
    <div>
      <div className="text-[12px] text-[var(--op-muted)]">{label}</div>
      <div
        className={cn(
          'mt-0.5 text-[16px] font-semibold tabular-nums',
          tone === 'positive' && 'text-[var(--op-positive)]',
          tone === 'negative' && 'text-[var(--op-negative)]',
        )}
      >
        {value}
      </div>
    </div>
  );
}
