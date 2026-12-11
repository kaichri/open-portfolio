import { useMemo, useState } from 'react';
import { ChevronDown, ChevronRight, RotateCcw, Search } from 'lucide-react';
import {
  SYNTHETIC_ACTIVITIES,
  type ActivityEntry,
  type PortfolioScope,
} from '@/data/syntheticPortfolio';
import { formatCurrency, formatDateAT, formatEUR } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Panel, StatusBadge } from '@/components/ui/primitives';

export function ActivityPage({ scope }: { scope: PortfolioScope }) {
  const [typeFilter, setTypeFilter] = useState<string>('ALL');
  const [search, setSearch] = useState('');
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return SYNTHETIC_ACTIVITIES.filter((a) => {
      if (scope !== 'all' && a.scope !== scope) return false;
      if (typeFilter !== 'ALL' && a.type !== typeFilter) return false;
      if (q) {
        const hay = `${a.instrumentName} ${a.externalRef} ${a.source} ${a.type}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [scope, typeFilter, search]);

  const groups = useMemo(() => {
    const map = new Map<string, { label: string; items: ActivityEntry[]; netSum: number }>();
    for (const item of filtered) {
      const g = map.get(item.monthKey) ?? { label: item.monthLabel, items: [], netSum: 0 };
      g.items.push(item);
      g.netSum += item.netCashEUR;
      map.set(item.monthKey, g);
    }
    return Array.from(map.entries());
  }, [filtered]);

  const toggleRow = (id: string) => setExpanded((prev) => ({ ...prev, [id]: !prev[id] }));

  return (
    <div className="space-y-4">
      <div>
        <h1 className="text-[22px] font-bold tracking-[-0.02em]">Aktivitäten &amp; Ledger</h1>
        <p className="text-[13px] text-[var(--op-muted)]">
          {filtered.length} Buchungen · Monatssummen beziehen sich auf die aktuelle Filterauswahl
        </p>
      </div>

      <Panel className="p-3 sm:p-4">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="relative min-w-[200px] flex-1">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-[var(--op-muted)]" aria-hidden="true" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Instrument, Belegnummer oder Quelle suchen..."
              aria-label="Aktivitäten suchen"
              className="min-h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] pl-9 pr-3 text-[13.5px]"
            />
          </div>
          <select
            aria-label="Aktivitätstyp filtern"
            value={typeFilter}
            onChange={(e) => setTypeFilter(e.target.value)}
            className="h-[38px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px]"
          >
            <option value="ALL">Alle Typen</option>
            <option value="KAUF">Kauf</option>
            <option value="VERKAUF">Verkauf</option>
            <option value="DIVIDENDE">Dividende</option>
            <option value="TRANSFER">Transfer</option>
            <option value="KREDIT">Kredit</option>
            <option value="KORREKTUR">Korrektur (Storno/Ersatz)</option>
          </select>
          {(typeFilter !== 'ALL' || search !== '') && (
            <button
              type="button"
              onClick={() => {
                setTypeFilter('ALL');
                setSearch('');
              }}
              className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] px-3 text-[12.5px] font-medium text-[var(--op-accent)]"
            >
              <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
              Zurücksetzen
            </button>
          )}
        </div>
      </Panel>

      {groups.length === 0 ? (
        <Panel className="p-8 text-center">
          <p className="text-[15px] font-semibold">Keine Aktivitäten gefunden</p>
          <p className="mt-1 text-[13px] text-[var(--op-muted)]">Für diese Filterkombination liegen keine Buchungen vor.</p>
        </Panel>
      ) : (
        <div className="space-y-4">
          {groups.map(([key, g]) => (
            <Panel key={key}>
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 px-4 py-2.5">
                <h2 className="text-[14px] font-semibold">{g.label}</h2>
                <span className="text-[12.5px] text-[var(--op-muted)] tabular-nums">
                  {g.items.length} Buchungen · Cash-Summe (gefiltert):{' '}
                  <strong className="text-[var(--op-text)]">{formatEUR(g.netSum, { signed: true })}</strong>
                </span>
              </div>
              <div className="divide-y divide-[var(--op-divider)]/60">
                {g.items.map((a) => {
                  const isOpen = !!expanded[a.id];
                  return (
                    <div key={a.id} className="px-4 py-3">
                      <div className="flex items-start justify-between gap-3">
                        <div className="flex items-start gap-2.5 min-w-0">
                          <button
                            type="button"
                            onClick={() => toggleRow(a.id)}
                            aria-expanded={isOpen}
                            aria-label={`Buchungsdetails für ${a.instrumentName} ${isOpen ? 'schließen' : 'öffnen'}`}
                            className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-[6px] border border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]"
                          >
                            {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                          </button>
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <StatusBadge
                                variant={
                                  a.type === 'DIVIDENDE' || a.type === 'VERKAUF'
                                    ? 'positive'
                                    : a.type === 'KORREKTUR'
                                      ? 'warning'
                                      : 'accent'
                                }
                              >
                                {a.type}
                              </StatusBadge>
                              <span className="font-medium text-[var(--op-text)]">{a.instrumentName}</span>
                            </div>
                            <div className="mt-0.5 text-[12px] text-[var(--op-muted)]">
                              {formatDateAT(a.tradeDate)} · {a.account} · {a.source}
                            </div>
                          </div>
                        </div>

                        <div className="text-right shrink-0 tabular-nums">
                          <div className={cn('text-[14px] font-semibold', a.netCashEUR > 0 ? 'text-[var(--op-positive)]' : a.netCashEUR < 0 ? 'text-[var(--op-text)]' : 'text-[var(--op-muted)]')}>
                            {formatEUR(a.netCashEUR, { signed: true })}
                          </div>
                          {a.quantity && <div className="text-[12px] text-[var(--op-muted)]">{a.quantity}</div>}
                        </div>
                      </div>

                      {isOpen && (
                        <div className="mt-3 ml-10 rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 p-3 text-[12.5px]">
                          <dl className="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-4">
                            <div>
                              <dt className="text-[var(--op-muted)]">Brutto (EUR)</dt>
                              <dd className="font-medium tabular-nums">{formatEUR(a.grossEUR)}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Gebühren</dt>
                              <dd className="font-medium tabular-nums">{formatEUR(a.feeEUR)}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Steuern (QSt/KESt)</dt>
                              <dd className="font-medium tabular-nums">{formatEUR(a.taxEUR)}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Valutatag</dt>
                              <dd className="font-medium tabular-nums">{formatDateAT(a.valueDate)}</dd>
                            </div>
                            {a.originalCurrency && a.originalAmount !== undefined && (
                              <div>
                                <dt className="text-[var(--op-muted)]">Originalbetrag / FX</dt>
                                <dd className="font-medium tabular-nums">
                                  {formatCurrency(a.originalAmount, a.originalCurrency)} · {a.fxRate}
                                </dd>
                              </div>
                            )}
                            <div>
                              <dt className="text-[var(--op-muted)]">Belegreferenz</dt>
                              <dd className="font-mono-data">{a.externalRef}</dd>
                            </div>
                          </dl>
                          {a.revisionNote && (
                            <p className="mt-2 rounded bg-[var(--op-warning-soft)] px-2.5 py-1.5 text-[12px] text-[var(--op-warning)]">
                              Revisionsspur: {a.revisionNote}
                            </p>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            </Panel>
          ))}
        </div>
      )}
    </div>
  );
}
