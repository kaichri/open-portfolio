import { useMemo, useState } from 'react';
import { ChevronDown, ChevronRight, RotateCcw, Search } from 'lucide-react';
import { dec, useActivities, type ActivityDTO, type PortfolioScope } from '@/lib/api';
import { useValuationDate } from '@/lib/valuationDate';
import { formatCurrency, formatDateAT, formatEUR, formatQuantity } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Panel, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';

const MONTH_NAMES = ['Jänner', 'Februar', 'März', 'April', 'Mai', 'Juni', 'Juli', 'August', 'September', 'Oktober', 'November', 'Dezember'];

function monthLabel(isoDate: string): { key: string; label: string } {
  const [y, m] = isoDate.split('-').map(Number);
  if (!y || !m) return { key: isoDate, label: isoDate };
  return { key: `${y}-${String(m).padStart(2, '0')}`, label: `${MONTH_NAMES[m - 1] ?? m} ${y}` };
}

function eventLabel(ev: ActivityDTO): string {
  switch (ev.eventType) {
    case 'BUY':
      return ev.revisionNumber > 1 ? 'KORREKTUR (KAUF)' : 'KAUF';
    case 'SELL':
      return 'VERKAUF';
    case 'DIVIDEND': {
      const isStaking = ev.legs.some((l) => l.subtype === 'STAKING_REWARD');
      return isStaking ? 'STAKING' : 'DIVIDENDE';
    }
    case 'CRYPTO_SWAP':
      return 'SWAP';
    case 'TRANSFER_IN':
    case 'TRANSFER_OUT':
    case 'TRANSFER':
      return 'TRANSFER';
    case 'CREDIT_DRAW':
    case 'CREDIT_REPAY':
      return 'KREDIT';
    case 'REVERSAL':
      return 'STORNO';
    case 'DEPOSIT':
      return 'EINZAHLUNG';
    case 'WITHDRAWAL':
      return 'AUSZAHLUNG';
    default:
      return ev.eventType;
  }
}

export function ActivityPage({ scope }: { scope: PortfolioScope }) {
  const { asOf, ready } = useValuationDate();
  const [offset, setOffset] = useState(0);
  const pageSize = 100;
  const actQ = useActivities(scope, { to: asOf, limit: pageSize, offset, enabled: ready });
  const [typeFilter, setTypeFilter] = useState<string>('ALL');
  const [search, setSearch] = useState('');
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});

  const filtered = useMemo(() => {
    const items = actQ.data?.items ?? [];
    const q = search.trim().toLowerCase();
    return items.filter((a) => {
      if (typeFilter !== 'ALL') {
        if (typeFilter === 'TRANSFER' && !a.eventType.startsWith('TRANSFER')) return false;
        else if (typeFilter === 'CREDIT' && !a.eventType.startsWith('CREDIT')) return false;
        else if (typeFilter !== 'TRANSFER' && typeFilter !== 'CREDIT' && a.eventType !== typeFilter) return false;
      }
      if (q) {
        const hay = `${a.instrumentName ?? ''} ${a.externalReference ?? ''} ${a.sourceType} ${a.eventType} ${a.accountName ?? ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [actQ.data, typeFilter, search]);

  const groups = useMemo(() => {
    const map = new Map<string, { label: string; items: ActivityDTO[]; netSum: number }>();
    for (const item of filtered) {
      const { key, label } = monthLabel(item.tradeDate);
      const g = map.get(key) ?? { label, items: [], netSum: 0 };
      g.items.push(item);
      const cashLeg = item.legs.find((l) => l.legRole === 'CASH');
      if (cashLeg && item.status === 'POSTED') {
        g.netSum += dec(cashLeg.amount) ?? 0;
      }
      map.set(key, g);
    }
    return Array.from(map.entries());
  }, [filtered]);

  if (actQ.isError) {
    return <QueryErrorPanel title="Aktivitäten konnten nicht geladen werden" error={actQ.error} onRetry={() => void actQ.refetch()} />;
  }
  if (actQ.isPending) {
    return <Skeleton className="h-[420px]" />;
  }

  const toggleRow = (id: string) => setExpanded((prev) => ({ ...prev, [id]: !prev[id] }));

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-2">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Aktivitäten &amp; Ledger</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            {filtered.length} von {actQ.data?.total ?? filtered.length} Buchungen bis {formatDateAT(asOf)} · Monatssummen beziehen sich auf die aktuelle Filterauswahl
          </p>
        </div>
        {(actQ.data?.total ?? 0) > pageSize && (
          <div className="flex items-center gap-2 text-[12.5px]">
            <button
              type="button"
              disabled={offset === 0}
              onClick={() => setOffset((v) => Math.max(0, v - pageSize))}
              className="rounded-[6px] border border-[var(--op-divider)] px-3 py-1.5 font-medium hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
            >
              Zurück
            </button>
            <button
              type="button"
              disabled={!actQ.data?.hasMore}
              onClick={() => setOffset((v) => v + pageSize)}
              className="rounded-[6px] border border-[var(--op-divider)] px-3 py-1.5 font-medium hover:bg-[var(--op-surface-subtle)] disabled:opacity-40"
            >
              Weiter
            </button>
          </div>
        )}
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
            <option value="BUY">Kauf</option>
            <option value="SELL">Verkauf</option>
            <option value="DIVIDEND">Dividende / Staking</option>
            <option value="CRYPTO_SWAP">Krypto-Swap</option>
            <option value="TRANSFER">Transfer</option>
            <option value="CREDIT">Kredit</option>
            <option value="REVERSAL">Storno</option>
            <option value="DEPOSIT">Einzahlung</option>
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
                  {g.items.length} {g.items.length === 1 ? 'Buchung' : 'Buchungen'} · Cash-Summe (aktiv):{' '}
                  <strong className="text-[var(--op-text)]">{formatEUR(g.netSum, { signed: true })}</strong>
                </span>
              </div>
              <div className="divide-y divide-[var(--op-divider)]/60">
                {g.items.map((a) => {
                  const isOpen = !!expanded[a.id];
                  const cashLeg = a.legs.find((l) => l.legRole === 'CASH');
                  const posLeg = a.legs.find((l) => l.legRole === 'POSITION');
                  const grossLeg = a.legs.find((l) => l.legRole === 'GROSS_INCOME') ?? posLeg;
                  const feeSum = a.legs.filter((l) => l.legRole === 'FEE').reduce((s, l) => s + (dec(l.amount) ?? 0), 0);
                  const taxSum = a.legs.filter((l) => l.legRole === 'TAX').reduce((s, l) => s + (dec(l.amount) ?? 0), 0);
                  const cashAmt = cashLeg ? dec(cashLeg.amount) ?? 0 : 0;
                  const title = a.instrumentName || `${eventLabel(a)} (${a.accountName || a.primaryAccountId})`;
                  return (
                    <div key={a.id} className="px-4 py-3">
                      <div className="flex items-start justify-between gap-3">
                        <div className="flex items-start gap-2.5 min-w-0">
                          <button
                            type="button"
                            onClick={() => toggleRow(a.id)}
                            aria-expanded={isOpen}
                            aria-label={`Buchungsdetails für ${title} ${isOpen ? 'schließen' : 'öffnen'}`}
                            className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-[6px] border border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]"
                          >
                            {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                          </button>
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <StatusBadge
                                variant={
                                  a.eventType === 'DIVIDEND' || a.eventType === 'SELL'
                                    ? 'positive'
                                    : a.eventType === 'REVERSAL' || a.revisionNumber > 1
                                      ? 'warning'
                                      : 'accent'
                                }
                              >
                                {eventLabel(a)}
                              </StatusBadge>
                              {a.status === 'REVERSED' && <StatusBadge variant="neutral">Storniert</StatusBadge>}
                              <span className="font-medium text-[var(--op-text)]">{title}</span>
                            </div>
                            <div className="mt-0.5 text-[12px] text-[var(--op-muted)]">
                              {formatDateAT(a.tradeDate)} · {a.accountName || a.provider} · {a.sourceType}
                            </div>
                          </div>
                        </div>

                        <div className="text-right shrink-0 tabular-nums">
                          <div className={cn('text-[14px] font-semibold', cashAmt > 0 ? 'text-[var(--op-positive)]' : cashAmt < 0 ? 'text-[var(--op-text)]' : 'text-[var(--op-muted)]')}>
                            {formatEUR(cashAmt, { signed: true })}
                          </div>
                          {posLeg?.quantity && (
                            <div className="text-[12px] text-[var(--op-muted)]">
                              {formatQuantity(posLeg.quantity, a.provider === 'COINBASE' ? 8 : 4)} {a.provider === 'COINBASE' ? 'Units' : 'Stk.'}
                            </div>
                          )}
                        </div>
                      </div>

                      {isOpen && (
                        <div className="mt-3 ml-10 rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 p-3 text-[12.5px]">
                          <dl className="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-4">
                            <div>
                              <dt className="text-[var(--op-muted)]">Brutto (EUR)</dt>
                              <dd className="font-medium tabular-nums">{grossLeg ? formatEUR(dec(grossLeg.amount)) : '—'}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Gebühren</dt>
                              <dd className="font-medium tabular-nums">{formatEUR(feeSum)}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Steuern (QSt/KESt)</dt>
                              <dd className="font-medium tabular-nums">{formatEUR(taxSum)}</dd>
                            </div>
                            <div>
                              <dt className="text-[var(--op-muted)]">Revision / Status</dt>
                              <dd className="font-medium tabular-nums">Rev. {a.revisionNumber} · {a.status}</dd>
                            </div>
                            {grossLeg?.originalCurrency && grossLeg?.originalAmount && (
                              <div>
                                <dt className="text-[var(--op-muted)]">Originalbetrag / FX</dt>
                                <dd className="font-medium tabular-nums">
                                  {formatCurrency(dec(grossLeg.originalAmount), grossLeg.originalCurrency)}
                                  {grossLeg.fxRate ? ` · FX ${grossLeg.fxRate}` : ''}
                                </dd>
                              </div>
                            )}
                            {a.externalReference && (
                              <div>
                                <dt className="text-[var(--op-muted)]">Belegreferenz</dt>
                                <dd className="font-mono-data">{a.externalReference}</dd>
                              </div>
                            )}
                          </dl>
                          {a.notes && (
                            <p className="mt-2 rounded bg-[var(--op-warning-soft)] px-2.5 py-1.5 text-[12px] text-[var(--op-warning)]">
                              Hinweis / Revisionsspur: {a.notes}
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
