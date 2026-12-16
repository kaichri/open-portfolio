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
  dec,
  useAllocation,
  useCreditFacilities,
  usePerformance,
  usePositions,
  useSummary,
  type PortfolioScope,
  type TimeRange,
} from '@/lib/api';
import { formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { useValuationDate } from '@/lib/valuationDate';
import { cn } from '@/lib/utils';
import { AnimatedValue, Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

const RANGES: TimeRange[] = ['1M', '3M', 'YTD', '1J', 'MAX'];

export function OverviewPage({
  scope,
  facilityId,
  onFacilityChange,
}: {
  scope: PortfolioScope;
  facilityId?: string;
  onFacilityChange?: (id?: string) => void;
}) {
  const { resolved } = useTheme();
  const { asOf, ready } = useValuationDate();
  const [range, setRange] = useState<TimeRange>('1J');
  const [showValueSeries, setShowValueSeries] = useState(true);
  const [showInvestedSeries, setShowInvestedSeries] = useState(true);
  const [perfTab, setPerfTab] = useState<'twr' | 'drawdown'>('twr');
  const [showTableAlt, setShowTableAlt] = useState(false);

  const summaryQ = useSummary(scope, asOf, ready, facilityId);
  const facilitiesQ = useCreditFacilities(ready);
  const perfQ = usePerformance(scope, range, asOf, ready);
  const allocQ = useAllocation(scope, asOf, ready);
  const posQ = usePositions(scope, asOf, ready);
  const flatexFacilities = useMemo(
    () => (facilitiesQ.data?.items ?? []).filter((f) => f.provider === 'FLATEX'),
    [facilitiesQ.data],
  );

  const isDark = resolved === 'dark';
  const axisLabelColor = isDark ? '#A7B7C9' : '#4F6075';
  const splitLineColor = isDark ? 'rgba(52, 71, 95, 0.55)' : 'rgba(212, 222, 234, 0.85)';
  const chart1 = isDark ? '#A2B8FF' : '#244DB3';
  const chart2 = isDark ? '#75DBAB' : '#116344';
  const negColor = isDark ? '#FF9D9F' : '#A4313A';
  const tooltipBg = isDark ? '#18222F' : '#FFFFFF';
  const tooltipBorder = isDark ? '#34475F' : '#D4DEEA';
  const tooltipText = isDark ? '#E9EFF7' : '#172334';

  const series = useMemo(() => perfQ.data?.series ?? [], [perfQ.data]);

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
                data: series.map((p) => dec(p.portfolioValueEur)),
                connectNulls: false,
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
                data: series.map((p) => dec(p.investedCapitalEur)),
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
          data: series.map((p) => (perfTab === 'twr' ? dec(p.twrIndex) : dec(p.drawdownPct))),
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

  if (summaryQ.isError) {
    return (
      <QueryErrorPanel
        title="Vermögensübersicht konnte nicht geladen werden"
        error={summaryQ.error}
        onRetry={() => {
          void summaryQ.refetch();
          void perfQ.refetch();
          void allocQ.refetch();
          void posQ.refetch();
        }}
      />
    );
  }

  if (summaryQ.isPending || !summaryQ.data) {
    return (
      <div className="space-y-4" aria-busy="true" aria-label="Übersicht wird geladen">
        <div className="grid grid-cols-1 gap-4 min-[1200px]:grid-cols-12">
          <Skeleton className="h-[220px] min-[1200px]:col-span-8" />
          <Skeleton className="h-[220px] min-[1200px]:col-span-4" />
        </div>
        <div className="grid grid-cols-1 gap-4 min-[1536px]:grid-cols-2">
          <Skeleton className="h-[340px]" />
          <Skeleton className="h-[340px]" />
        </div>
      </div>
    );
  }

  const summary = summaryQ.data;
  const openHoldings = (posQ.data?.items ?? []).filter((h) => h.status === 'OPEN');
  const missingHolding = openHoldings.find((h) => h.quoteQuality === 'MISSING');
  const allocationGroups = allocQ.data?.byAssetClass ?? [];
  const netNum = dec(summary.netEur) ?? 0;
  const unrealNum = dec(summary.unrealizedPnlEur) ?? 0;
  const unrealPct = dec(summary.unrealizedPnlPct);
  const liabNum = dec(summary.liabilitiesEur) ?? 0;
  const creditHeadroomNum = dec(summary.credit.creditHeadroomEur) ?? 0;
  const creditUtilNum = dec(summary.credit.creditUtilizationPct) ?? 0;
  const feesAndTaxes = (dec(summary.feesEur) ?? 0) + (dec(summary.taxesEur) ?? 0);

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
                    value={netNum}
                    formatter={(n) => formatEUR(n)}
                    className="text-[30px] font-bold tracking-[-0.025em] text-[var(--op-text)] sm:text-[36px]"
                  />
                  <span
                    className={cn(
                      'inline-flex items-center gap-1 text-[14px] font-semibold tabular-nums',
                      unrealNum >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]',
                    )}
                  >
                    {unrealNum >= 0 ? <TrendingUp className="h-4 w-4" aria-hidden="true" /> : <TrendingDown className="h-4 w-4" aria-hidden="true" />}
                    {formatEUR(unrealNum, { signed: true })}
                    {unrealPct !== null ? ` (${formatPercent(unrealPct, { signed: true })})` : ''}
                  </span>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {summary.status === 'PARTIAL' || summary.status === 'MISSING' ? (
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

            <div className="mt-4 grid grid-cols-2 gap-3 border-t border-[var(--op-divider)] pt-4 sm:grid-cols-4">
              <BalanceMetric label="Anlagen (bewertet)" value={formatEUR(dec(summary.assetsEur))} />
              <BalanceMetric label="Positives Cash" value={formatEUR(dec(summary.cashEur))} />
              <BalanceMetric label="Bruttovermögen" value={formatEUR(dec(summary.grossEur))} subtle />
              <BalanceMetric
                label="Verbindlichkeiten"
                value={liabNum > 0 ? formatEUR(-liabNum) : formatEUR(0)}
                tone={liabNum > 0 ? 'negative' : 'neutral'}
              />
            </div>

            {summary.missingCount > 0 && (
              <div className="mt-3 flex items-start gap-2 rounded-[6px] bg-[var(--op-warning-soft)] px-3 py-2 text-[12px] text-[var(--op-warning)]">
                <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <span>
                  {summary.missingCount} Position{summary.missingCount > 1 ? 'en' : ''}{' '}
                  {missingHolding && (
                    <>
                      (
                      <Link
                        to="/positions/$instrumentId"
                        params={{ instrumentId: missingHolding.instrumentId }}
                        search={(prev) => ({ ...prev, scope })}
                        className="underline font-medium"
                      >
                        {missingHolding.name}
                      </Link>
                      ){' '}
                    </>
                  )}
                  hat am Stichtag keinen aktuellen Kurs und wird nicht stillschweigend mit 0 € in die Gesamtsumme eingerechnet.
                </span>
              </div>
            )}
          </div>
        </Panel>

        {/* Credit Headroom Card */}
        <Panel className="flex flex-col justify-between min-[1200px]:col-span-4">
          <div className="p-4 sm:p-5">
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Landmark className="h-4 w-4 text-[var(--op-accent)]" aria-hidden="true" />
                <span className="text-[14px] font-semibold">Flatex Wertpapierkredit</span>
              </div>
              <StatusBadge variant="accent">Risk Center</StatusBadge>
            </div>

            {summary.credit.creditIncluded ? (
              <>
                {flatexFacilities.length > 1 && onFacilityChange && (
                  <div className="mt-2.5">
                    <label htmlFor="overview-facility-select" className="sr-only">
                      Kreditfazilität wählen
                    </label>
                    <select
                      id="overview-facility-select"
                      aria-label="Kreditfazilität wählen"
                      value={summary.credit.facilityId ?? facilityId ?? ''}
                      onChange={(e) => onFacilityChange(e.target.value || undefined)}
                      className="w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)] px-2.5 py-1.5 text-[12px] font-medium text-[var(--op-text)]"
                    >
                      {flatexFacilities.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name} · Limit {formatEUR(dec(f.creditLimit))}
                        </option>
                      ))}
                    </select>
                  </div>
                )}
                <div className="mt-3 flex items-baseline justify-between gap-2">
                  <div>
                    <div className="text-[12px] text-[var(--op-muted)]">Verfügbarer Puffer</div>
                    <AnimatedValue
                      value={creditHeadroomNum}
                      formatter={(n) => formatEUR(n)}
                      className="text-[24px] font-bold tracking-[-0.02em] text-[var(--op-positive)]"
                    />
                  </div>
                  <div className="text-right">
                    <div className="text-[12px] text-[var(--op-muted)]">Auslastung</div>
                    <div className="text-[18px] font-semibold tabular-nums">{formatPercent(creditUtilNum)}</div>
                  </div>
                </div>

                <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-[var(--op-surface-subtle)]" aria-hidden="true">
                  <div
                    className="h-full rounded-full bg-[var(--op-accent)] transition-all"
                    style={{ width: `${Math.min(100, creditUtilNum)}%` }}
                  />
                </div>

                <dl className="mt-3 grid grid-cols-2 gap-x-4 gap-y-1.5 text-[12px]">
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Genutzt</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(dec(summary.credit.creditUsedEur))}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Deckung</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(dec(summary.credit.availableCoverageEur))}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Limit</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(dec(summary.credit.creditLimitEur))}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[var(--op-muted)]">Beleihungswert</dt>
                    <dd className="font-medium tabular-nums">{formatEUR(dec(summary.credit.eligibleCollateralEur))}</dd>
                  </div>
                </dl>

                <div className="mt-3 flex items-center gap-1.5 text-[11.5px] text-[var(--op-muted)]">
                  <ShieldAlert className="h-3.5 w-3.5 shrink-0 text-[var(--op-accent)]" aria-hidden="true" />
                  <span>Coinbase-Assets &amp; -Cash strikt aus Sicherheiten ausgeschlossen.</span>
                </div>
              </>
            ) : summary.credit.ambiguousFacility || summary.credit.creditStatus === 'AMBIGUOUS_CREDIT_FACILITY' ? (
              <div className="mt-4 space-y-2.5 rounded-[6px] border border-[var(--op-warning)]/35 bg-[var(--op-warning-soft)] p-3 text-[12.5px]">
                <div className="flex items-start gap-2 text-[var(--op-warning)]">
                  <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                  <span>
                    Es bestehen <strong>{summary.credit.facilityCount ?? flatexFacilities.length} Flatex-Kreditfazilitäten</strong>. Um irreführende Gesamtwerte zu vermeiden, wird keine Fazilität stillschweigend vorausgewählt.
                  </span>
                </div>
                {flatexFacilities.length > 0 && onFacilityChange && (
                  <div>
                    <label htmlFor="overview-facility-pick" className="mb-1 block text-[11.5px] font-medium text-[var(--op-text)]">
                      Kreditfazilität eindeutig auswählen
                    </label>
                    <select
                      id="overview-facility-pick"
                      aria-label="Kreditfazilität eindeutig auswählen"
                      value=""
                      onChange={(e) => onFacilityChange(e.target.value || undefined)}
                      className="w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-2.5 py-1.5 text-[12px] font-medium text-[var(--op-text)]"
                    >
                      <option value="">Bitte Fazilität wählen…</option>
                      {flatexFacilities.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name} · Limit {formatEUR(dec(f.creditLimit))}
                        </option>
                      ))}
                    </select>
                  </div>
                )}
              </div>
            ) : summary.credit.creditStatus === 'NO_FACILITY' ? (
              <div className="mt-4 rounded-[6px] bg-[var(--op-surface-subtle)] p-3 text-[12.5px] text-[var(--op-muted)]">
                Es ist noch keine Flatex-Kreditfazilität konfiguriert. Sobald eine Fazilität angelegt ist, erscheinen hier Rahmen, Beleihungswert und Puffer.
              </div>
            ) : (
              <div className="mt-4 rounded-[6px] bg-[var(--op-surface-subtle)] p-3 text-[12.5px] text-[var(--op-muted)]">
                {scope === 'coinbase' ? (
                  <>
                    Im Kontext <strong>Coinbase</strong> bestehen keine Wertpapierkredite. Coinbase-Bestände und Coinbase-Cash sind vertraglich und datenbankseitig von Flatex-Sicherheiten ausgeschlossen.
                  </>
                ) : (
                  <>
                    In dieser benutzerdefinierten Ansicht ist kein Flatex-Wertpapierkreditkonto enthalten. Flatex-Sicherheiten und Kreditpuffer bleiben im Kontext <strong>Gesamt</strong> oder <strong>Flatex AT</strong> sichtbar.
                  </>
                )}
              </div>
            )}
          </div>

          <div className="border-t border-[var(--op-divider)] px-4 py-2.5 sm:px-5">
            <Link
              to="/financing"
              search={(prev) => ({ ...prev, scope, facilityId: summary.credit.facilityId ?? facilityId })}
              className="inline-flex items-center gap-1 text-[13px] font-medium text-[var(--op-accent)] hover:underline"
            >
              Risk Center &amp; Stresssimulation öffnen
              <ChevronRight className="h-4 w-4" aria-hidden="true" />
            </Link>
          </div>
        </Panel>
      </div>

      {/* Time Range Bar + Dual Chart Panels */}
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
            subtitle="Deterministische Go-Bewertung · Lücken ohne Interpolation"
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
                          {pt.portfolioValueEur === null ? 'Keine Bewertung' : formatEUR(dec(pt.portfolioValueEur))}
                        </td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{formatEUR(dec(pt.investedCapitalEur))}</td>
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

      {/* Rendite-Überleitung & Allokation */}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
        <Panel>
          <PanelHeader
            title="Rendite- & Kostenüberleitung"
            subtitle={`Serverseitig berechnet · Revision ${summary.valuationRevision}`}
            action={
              perfQ.data && perfQ.data.status !== 'COMPUTED' ? (
                <StatusBadge variant="warning">
                  {perfQ.data.status === 'PARTIAL_GAPS' ? 'Lückenhaft (keine Gesamtperiode)' : perfQ.data.status}
                </StatusBadge>
              ) : undefined
            }
          />
          <div className="grid grid-cols-2 gap-x-6 gap-y-3 p-4 sm:grid-cols-3 sm:p-5">
            <KpiItem
              label="TWR (Zeitgewichtet)"
              value={perfQ.data?.twrPct != null ? formatPercent(dec(perfQ.data.twrPct), { signed: true }) : '— (Lücke)'}
              tone={perfQ.data?.twrPct != null ? 'positive' : 'neutral'}
            />
            <KpiItem
              label="IZF (p.a.)"
              value={perfQ.data?.izfPct != null ? formatPercent(dec(perfQ.data.izfPct), { signed: true }) : `— (${perfQ.data?.izfStatus ?? 'offen'})`}
              tone={perfQ.data?.izfPct != null ? 'positive' : 'neutral'}
            />
            <KpiItem
              label="Max. Drawdown"
              value={perfQ.data?.maxDrawdownPct != null ? formatPercent(dec(perfQ.data.maxDrawdownPct), { signed: true }) : '— (Lücke)'}
              tone={perfQ.data?.maxDrawdownPct != null ? 'negative' : 'neutral'}
            />
            <KpiItem label="Realisiert (FIFO)" value={formatEUR(dec(summary.realizedPnlEur), { signed: true })} tone="positive" />
            <KpiItem label="Dividenden netto" value={formatEUR(dec(summary.dividendsNetEur), { signed: true })} tone="positive" />
            <KpiItem label="Gebühren & Steuern" value={formatEUR(-feesAndTaxes)} tone="negative" />
          </div>
          {perfQ.data && (perfQ.data.reasonCode || perfQ.data.izfReasonCode) && perfQ.data.status !== 'COMPUTED' && (
            <div className="border-t border-[var(--op-divider)] px-4 py-2 text-[11.5px] text-[var(--op-muted)] sm:px-5">
              Hinweis: Periodenkennzahlen wegen unvollständiger Kurs-/FX-Abdeckung ausgesetzt ({perfQ.data.reasonCode ?? perfQ.data.izfReasonCode}).
            </div>
          )}
          {perfQ.data && perfQ.data.status === 'COMPUTED' && perfQ.data.izfStatus !== 'COMPUTED' && perfQ.data.izfReasonCode && (
            <div className="border-t border-[var(--op-divider)] px-4 py-2 text-[11.5px] text-[var(--op-muted)] sm:px-5">
              Hinweis IZF: Keine eindeutige interne Zinsfuß-Lösung für diesen Zahlungsstrom ({perfQ.data.izfStatus} · {perfQ.data.izfReasonCode}); TWR bleibt als primäre Renditekennzahl gültig.
            </div>
          )}
        </Panel>

        <Panel>
          <PanelHeader
            title="Brutto-Allokation nach Anlageklasse"
            subtitle={`Nenner: Bruttovermögen ${formatEUR(dec(summary.grossEur))} (Schulden separat)`}
            action={
              <Link to="/allocation" search={(prev) => ({ ...prev, scope })} className="inline-flex items-center gap-1 text-[12.5px] font-medium text-[var(--op-accent)] hover:underline">
                Treemap
                <ArrowUpRight className="h-3.5 w-3.5" aria-hidden="true" />
              </Link>
            }
          />
          <div className="space-y-3 p-4 sm:p-5">
            {allocationGroups.map((g, idx) => {
              const barColors = ['bg-[var(--op-chart-1)]', 'bg-[var(--op-chart-2)]', 'bg-[var(--op-chart-3)]', 'bg-[var(--op-chart-4)]'];
              const pct = dec(g.weightPct) ?? 0;
              return (
                <Link
                  key={g.name}
                  to="/positions"
                  search={(prev) => ({ ...prev, scope, assetClass: g.name === 'Cash' ? undefined : g.name })}
                  className="block rounded-[6px] p-1.5 -mx-1.5 transition-colors hover:bg-[var(--op-surface-subtle)]"
                >
                  <div className="flex items-baseline justify-between gap-2 text-[13px]">
                    <span className="font-medium text-[var(--op-text)]">{g.name}</span>
                    <span className="tabular-nums text-[var(--op-muted)]">
                      <strong className="text-[var(--op-text)]">{formatEUR(dec(g.valueEur))}</strong> · {formatPercent(pct)}
                    </span>
                  </div>
                  <div className="mt-1.5 h-2 w-full overflow-hidden rounded-full bg-[var(--op-surface-subtle)]">
                    <div className={cn('h-full rounded-full', barColors[idx % barColors.length])} style={{ width: `${Math.min(100, pct)}%` }} />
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
          subtitle={`${openHoldings.length} Positionen im aktiven Kontext`}
          action={
            <Link to="/positions" search={(prev) => ({ ...prev, scope })} className="inline-flex items-center gap-1 text-[13px] font-medium text-[var(--op-accent)] hover:underline">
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
              {openHoldings.map((h) => {
                const pnlNum = dec(h.unrealizedPnlEur);
                const pnlPct = dec(h.unrealizedPnlPct);
                return (
                  <tr key={`${h.accountId}-${h.instrumentId}`} className="border-b border-[var(--op-divider)]/60 transition-colors hover:bg-[var(--op-surface-subtle)]/60">
                    <td className="px-4 py-3">
                      <Link
                        to="/positions/$instrumentId"
                        params={{ instrumentId: h.instrumentId }}
                        search={(prev) => ({ ...prev, scope })}
                        className="font-medium text-[var(--op-text)] hover:text-[var(--op-accent)] hover:underline"
                      >
                        {h.name}
                      </Link>
                      <div className="mt-0.5 flex items-center gap-2 text-[11.5px] text-[var(--op-muted)]">
                        <span className="font-mono-data">{h.isin ?? h.cryptoId}</span>
                        <span>·</span>
                        <span>{h.assetClass}</span>
                        {h.venue && (
                          <>
                            <span>·</span>
                            <span>{h.venue}</span>
                          </>
                        )}
                      </div>
                    </td>
                    <td className="px-3 py-3 text-[12.5px] text-[var(--op-muted)] whitespace-nowrap">{h.accountName}</td>
                    <td className="px-3 py-3 text-right tabular-nums whitespace-nowrap">
                      {formatQuantity(h.quantity, h.quantityScale)} {h.provider === 'COINBASE' ? h.shortTicker : 'Stk.'}
                    </td>
                    <td className="px-3 py-3 text-right font-medium tabular-nums whitespace-nowrap">
                      {h.marketValueEur === null ? <StatusBadge variant="warning">Kurs fehlt</StatusBadge> : formatEUR(dec(h.marketValueEur))}
                    </td>
                    <td className="px-3 py-3 text-right tabular-nums whitespace-nowrap">
                      {pnlNum === null ? (
                        <span className="text-[var(--op-muted)]">—</span>
                      ) : (
                        <span className={cn('inline-flex items-center gap-1 font-medium', pnlNum >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                          {pnlNum >= 0 ? <TrendingUp className="h-3.5 w-3.5" aria-hidden="true" /> : <TrendingDown className="h-3.5 w-3.5" aria-hidden="true" />}
                          {formatEUR(pnlNum, { signed: true })} ({formatPercent(pnlPct, { signed: true })})
                        </span>
                      )}
                    </td>
                    <td className="px-4 py-3 text-right tabular-nums whitespace-nowrap text-[var(--op-muted)]">
                      {h.weightPct === null ? '—' : formatPercent(dec(h.weightPct))}
                    </td>
                  </tr>
                );
              })}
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
