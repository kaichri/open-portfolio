import { useMemo } from 'react';
import { useNavigate } from '@tanstack/react-router';
import type { EChartsCoreOption } from 'echarts/core';
import { dec, useAllocation, type PortfolioScope } from '@/lib/api';
import { useValuationDate } from '@/lib/valuationDate';
import { formatEUR, formatPercent } from '@/lib/format';
import { useTheme } from '@/lib/theme';
import { Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';
import { EChartBox } from '@/components/charts/EChartBox';

export function AllocationPage({ scope }: { scope: PortfolioScope }) {
  const { resolved } = useTheme();
  const { asOf, ready } = useValuationDate();
  const navigate = useNavigate();
  const allocQ = useAllocation(scope, asOf, ready);
  const isDark = resolved === 'dark';

  const treemapOption: EChartsCoreOption = useMemo(() => {
    const dataResp = allocQ.data;
    if (!dataResp) return {};
    const palette: Record<string, string> = isDark
      ? { ETF: '#304D8C', Aktie: '#1E6B52', Krypto: '#8A5A19', Cash: '#3D4E66' }
      : { ETF: '#244DB3', Aktie: '#116344', Krypto: '#8A4F15', Cash: '#4F6075' };

    const grouped = new Map<string, { name: string; value: number; id?: string; assetClass: string }[]>();
    for (const h of dataResp.positions) {
      if (h.status !== 'OPEN' || h.marketValueEur === null) continue;
      const mv = dec(h.marketValueEur) ?? 0;
      const list = grouped.get(h.assetClass) ?? [];
      list.push({ name: h.shortTicker, value: mv, id: h.instrumentId, assetClass: h.assetClass });
      grouped.set(h.assetClass, list);
    }
    const cashVal = dec(dataResp.cashEur) ?? 0;
    if (cashVal > 0) {
      grouped.set('Cash', [{ name: 'EUR Cash', value: cashVal, assetClass: 'Cash' }]);
    }

    const grossVal = dec(dataResp.grossEur) ?? 0;
    const data = Array.from(grouped.entries()).map(([cls, children]) => ({
      name: cls,
      itemStyle: { color: palette[cls] ?? '#4F6075' },
      children: children.map((c) => ({
        name: c.name,
        value: c.value,
        instrumentId: c.id,
        itemStyle: { color: palette[cls] ?? '#4F6075', borderColor: isDark ? '#10161F' : '#F3F6FA', borderWidth: 2 },
      })),
    }));

    return {
      backgroundColor: 'transparent',
      tooltip: {
        backgroundColor: isDark ? '#18222F' : '#FFFFFF',
        borderColor: isDark ? '#34475F' : '#D4DEEA',
        textStyle: { color: isDark ? '#E9EFF7' : '#172334', fontSize: 12 },
        formatter: (info: unknown) => {
          const item = info as { name?: string; value?: number };
          const val = item.value ?? 0;
          const pct = grossVal > 0 ? (val / grossVal) * 100 : 0;
          return `<strong>${item.name ?? ''}</strong><br/>Wert: ${formatEUR(val)}<br/>Anteil Brutto: ${formatPercent(pct)}`;
        },
      },
      series: [
        {
          type: 'treemap',
          left: 4,
          right: 4,
          top: 4,
          bottom: 4,
          width: 'auto',
          height: 'auto',
          roam: false,
          nodeClick: false,
          breadcrumb: { show: false },
          label: {
            show: true,
            formatter: (params: { name: string; value: number }) =>
              `${params.name}\n${formatEUR(params.value)}`,
            color: '#FFFFFF',
            fontSize: 12,
            fontWeight: 600,
          },
          upperLabel: {
            show: true,
            height: 26,
            padding: [0, 6],
            color: isDark ? '#E9EFF7' : '#172334',
            fontSize: 12,
            fontWeight: 600,
          },
          levels: [
            {
              upperLabel: { show: false },
              itemStyle: { borderColor: isDark ? '#10161F' : '#F3F6FA', borderWidth: 3, gapWidth: 3 },
            },
            {
              itemStyle: { borderColor: isDark ? '#10161F' : '#F3F6FA', borderWidth: 2, gapWidth: 2 },
            },
          ],
          data,
        },
      ],
    };
  }, [allocQ.data, isDark]);

  if (allocQ.isError) {
    return <QueryErrorPanel title="Allokation konnte nicht geladen werden" error={allocQ.error} onRetry={() => void allocQ.refetch()} />;
  }
  if (allocQ.isPending || !allocQ.data) {
    return <Skeleton className="h-[460px]" />;
  }

  const data = allocQ.data;
  const liabNum = dec(data.liabilitiesEur) ?? 0;

  return (
    <div className="space-y-4">
      <div>
        <h1 className="text-[22px] font-bold tracking-[-0.02em]">Allokation &amp; Treemap</h1>
        <p className="text-[13px] text-[var(--op-muted)]">
          Brutto-Exposure auf Basis bekannter Bewertungen ({formatEUR(dec(data.grossEur))}) · Verbindlichkeiten separat ausgewiesen
        </p>
      </div>

      <Panel>
        <PanelHeader
          title="Vermögens-Treemap"
          subtitle="Klick auf ein Instrument öffnet das Wertpapierdetail · unbewertete Positionen ausgeschlossen"
          action={data.missingCount > 0 ? <StatusBadge variant="warning" showIcon>{data.missingCount} Position ohne Kurs</StatusBadge> : undefined}
        />
        <div className="p-3 sm:p-4">
          <EChartBox
            option={treemapOption}
            height={360}
            ariaLabel="Allokations-Treemap nach Anlageklasse und Instrument"
            onPointClick={(params) => {
              const p = params as { data?: { instrumentId?: string } };
              if (p.data?.instrumentId) {
                void navigate({
                  to: '/positions/$instrumentId',
                  params: { instrumentId: p.data.instrumentId },
                  search: { scope },
                });
              }
            }}
          />
        </div>
      </Panel>

      <Panel>
        <PanelHeader title="Überleitung Brutto → Netto" subtitle="Transparente Trennung von positiven Anlagen, Cash und Kreditverbindlichkeiten" />
        <div className="grid grid-cols-1 gap-3 p-4 sm:grid-cols-4 sm:p-5">
          <div>
            <div className="text-[12px] text-[var(--op-muted)]">Bewertete Anlagen</div>
            <div className="mt-0.5 text-[18px] font-semibold tabular-nums">{formatEUR(dec(data.assetsEur))}</div>
          </div>
          <div>
            <div className="text-[12px] text-[var(--op-muted)]">+ Positives Cash</div>
            <div className="mt-0.5 text-[18px] font-semibold tabular-nums">{formatEUR(dec(data.cashEur))}</div>
          </div>
          <div>
            <div className="text-[12px] text-[var(--op-muted)]">− Verbindlichkeiten</div>
            <div className="mt-0.5 text-[18px] font-semibold tabular-nums text-[var(--op-negative)]">
              {formatEUR(-liabNum)}
            </div>
          </div>
          <div>
            <div className="text-[12px] text-[var(--op-muted)]">= Nettovermögen</div>
            <div className="mt-0.5 text-[18px] font-bold tabular-nums">{formatEUR(dec(data.netEur))}</div>
          </div>
        </div>
      </Panel>
    </div>
  );
}
