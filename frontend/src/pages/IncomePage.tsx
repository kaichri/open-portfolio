import { useMemo, useState } from 'react';
import type { EChartsCoreOption } from 'echarts/core';
import { SYNTHETIC_DIVIDENDS, type PortfolioScope } from '@/data/syntheticPortfolio';
import { formatEUR } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { cn } from '@/lib/utils';
import { Panel, PanelHeader, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

const MONTHS = ['Jan', 'Feb', 'Mär', 'Apr', 'Mai', 'Jun', 'Jul', 'Aug', 'Sep', 'Okt', 'Nov', 'Dez'];

export function IncomePage({ scope }: { scope: PortfolioScope }) {
  const { resolved } = useTheme();
  const [interval, setInterval] = useState<'M' | 'Q'>('M');
  const [basis, setBasis] = useState<'net' | 'gross'>('net');
  const isDark = resolved === 'dark';

  const hasDividends = scope !== 'coinbase';
  const latest = SYNTHETIC_DIVIDENDS[0];
  const scale = basis === 'gross' ? latest.grossTotal / latest.netTotal : 1;

  const chartOption: EChartsCoreOption = useMemo(() => {
    const labels = interval === 'M' ? MONTHS : ['Q1', 'Q2', 'Q3', 'Q4'];
    const calcRow = (months: number[], factor: number) => {
      if (interval === 'M') return months.map((v) => Number((v * factor).toFixed(2)));
      return [0, 3, 6, 9].map((i) => Number(((months[i] + months[i + 1] + months[i + 2]) * factor).toFixed(2)));
    };

    return {
      backgroundColor: 'transparent',
      grid: { left: 12, right: 16, top: 24, bottom: 26, containLabel: true },
      tooltip: {
        trigger: 'axis',
        backgroundColor: isDark ? '#18222F' : '#FFFFFF',
        borderColor: isDark ? '#34475F' : '#D4DEEA',
        textStyle: { color: isDark ? '#E9EFF7' : '#172334', fontSize: 12 },
      },
      legend: {
        top: 0,
        textStyle: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11 },
      },
      xAxis: {
        type: 'category',
        data: labels,
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: isDark ? 'rgba(52,71,95,0.5)' : 'rgba(212,222,234,0.8)', type: 'dashed' } },
        axisLabel: { color: isDark ? '#A7B7C9' : '#4F6075', fontSize: 11, formatter: (v: number) => `${v} €` },
      },
      series: SYNTHETIC_DIVIDENDS.map((row, idx) => ({
        name: String(row.year),
        type: 'bar',
        barMaxWidth: 22,
        itemStyle: {
          borderRadius: [4, 4, 0, 0],
          color: idx === 0 ? (isDark ? '#75DBAB' : '#116344') : idx === 1 ? (isDark ? '#A2B8FF' : '#244DB3') : (isDark ? '#4F6075' : '#9BAAC0'),
        },
        data: calcRow(row.months, scale),
      })),
    };
  }, [interval, scale, isDark]);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Dividenden &amp; Erträge</h1>
          <p className="text-[13px] text-[var(--op-muted)]">Gebuchte Ausschüttungen mit Brutto-Steuer-Netto-Überleitung in EUR</p>
        </div>
        <div className="flex items-center gap-2">
          <div role="group" aria-label="Brutto oder Netto" className="inline-flex rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-0.5">
            {(['net', 'gross'] as const).map((b) => (
              <button
                key={b}
                type="button"
                onClick={() => setBasis(b)}
                aria-pressed={basis === b}
                className={cn(
                  'min-h-[32px] rounded-[5px] px-2.5 text-[12px] font-medium',
                  basis === b ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]' : 'text-[var(--op-muted)]',
                )}
              >
                {b === 'net' ? 'Netto' : 'Brutto'}
              </button>
            ))}
          </div>
          <div role="group" aria-label="Intervall" className="inline-flex rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-0.5">
            {(['M', 'Q'] as const).map((iv) => (
              <button
                key={iv}
                type="button"
                onClick={() => setInterval(iv)}
                aria-pressed={interval === iv}
                className={cn(
                  'min-h-[32px] rounded-[5px] px-2.5 text-[12px] font-medium',
                  interval === iv ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]' : 'text-[var(--op-muted)]',
                )}
              >
                {iv === 'M' ? 'Monate' : 'Quartale'}
              </button>
            ))}
          </div>
        </div>
      </div>

      {!hasDividends ? (
        <Panel className="p-6">
          <p className="text-[15px] font-semibold">Keine Dividenden im Kontext Coinbase</p>
          <p className="mt-1 text-[13px] text-[var(--op-muted)]">Ausschüttungen sind im Flatex-AT-Depot gebucht. Wechsle oben auf „Gesamt“ oder „Flatex AT“.</p>
        </Panel>
      ) : (
        <>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Panel className="p-4">
              <div className="text-[12px] text-[var(--op-muted)]">2026 Bruttoerträge</div>
              <div className="mt-1 text-[22px] font-bold tabular-nums">{formatEUR(latest.grossTotal)}</div>
            </Panel>
            <Panel className="p-4">
              <div className="text-[12px] text-[var(--op-muted)]">2026 Einbehaltene Steuern (QSt + KESt)</div>
              <div className="mt-1 text-[22px] font-bold tabular-nums text-[var(--op-negative)]">{formatEUR(-latest.taxTotal)}</div>
            </Panel>
            <Panel className="p-4">
              <div className="text-[12px] text-[var(--op-muted)]">2026 Netto-Ausschüttungen</div>
              <div className="mt-1 text-[22px] font-bold tabular-nums text-[var(--op-positive)]">{formatEUR(latest.netTotal, { signed: true })}</div>
            </Panel>
          </div>

          <Panel>
            <PanelHeader title={`Ausschüttungsverlauf (${basis === 'net' ? 'Netto' : 'Brutto'})`} subtitle="Jahresvergleich 2024–2026" />
            <div className="p-4">
              <EChartBox option={chartOption} height={260} ariaLabel="Dividendenverlauf nach Jahr" />
            </div>
          </Panel>

          <Panel>
            <PanelHeader
              title="Jahresmatrix (EUR)"
              subtitle="Scrollbarer Tabellenbereich auf kleinen Bildschirmen ohne Dokument-Überlauf"
              action={<StatusBadge variant="neutral">Gebucht · Realisiert</StatusBadge>}
            />
            <div className="op-scroll overflow-x-auto" aria-label="Dividenden-Jahresmatrix">
              <table className="w-full min-w-[760px] text-right text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--op-divider)] text-[var(--op-muted)]">
                    <th className="sticky left-0 bg-[var(--op-surface)] px-4 py-2.5 text-left font-medium">Jahr</th>
                    {MONTHS.map((m) => (
                      <th key={m} className="px-2 py-2.5 font-medium">{m}</th>
                    ))}
                    <th className="px-4 py-2.5 font-semibold text-[var(--op-text)]">Gesamt</th>
                  </tr>
                </thead>
                <tbody>
                  {SYNTHETIC_DIVIDENDS.map((row) => (
                    <tr key={row.year} className="border-b border-[var(--op-divider)]/60">
                      <td className="sticky left-0 bg-[var(--op-surface)] px-4 py-2.5 text-left font-semibold tabular-nums">{row.year}</td>
                      {row.months.map((v, i) => (
                        <td key={i} className={cn('px-2 py-2.5 tabular-nums', v === 0 ? 'text-[var(--op-muted)]/50' : 'text-[var(--op-text)]')}>
                          {v === 0 ? '—' : formatEUR(v * scale).replace('\u00A0€', '')}
                        </td>
                      ))}
                      <td className="px-4 py-2.5 font-bold tabular-nums text-[var(--op-positive)]">
                        {formatEUR(basis === 'net' ? row.netTotal : row.grossTotal)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Panel>
        </>
      )}
    </div>
  );
}
