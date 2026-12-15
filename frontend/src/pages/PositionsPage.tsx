import { useEffect, useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import {
  createColumnHelper,
  flexRender,
  getCoreRowModel,
  getSortedRowModel,
  type SortingState,
  type VisibilityState,
  useReactTable,
} from '@tanstack/react-table';
import { ArrowDown, ArrowUp, ArrowUpDown, Columns3, RotateCcw, Search } from 'lucide-react';
import { dec, usePositions, type PortfolioScope, type ValuedPositionDTO } from '@/lib/api';
import { useValuationDate } from '@/lib/valuationDate';
import { formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Panel, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';

const COL_STORAGE_KEY = 'openportfolio-holdings-cols-v1';
const colHelper = createColumnHelper<ValuedPositionDTO>();

function cmpNullableNum(a: string | null, b: string | null): number {
  const na = dec(a);
  const nb = dec(b);
  if (na === null && nb === null) return 0;
  if (na === null) return -1;
  if (nb === null) return 1;
  return na - nb;
}

export function PositionsPage({
  scope,
  initialAssetClass,
}: {
  scope: PortfolioScope;
  initialAssetClass?: string;
}) {
  const { asOf, ready } = useValuationDate();
  const posQ = usePositions(scope, asOf, ready);
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<'OPEN' | 'CLOSED' | 'ALL'>('OPEN');
  const [assetFilter, setAssetFilter] = useState<string>(initialAssetClass ?? 'ALL');
  const [sorting, setSorting] = useState<SortingState>([{ id: 'marketValueEur', desc: true }]);
  const [colMenuOpen, setColMenuOpen] = useState(false);

  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>(() => {
    try {
      const saved = window.localStorage.getItem(COL_STORAGE_KEY);
      if (saved) return JSON.parse(saved) as VisibilityState;
    } catch {
      // ignore
    }
    return {
      accountName: true,
      quantity: true,
      priceEur: true,
      marketValueEur: true,
      costBasisEur: true,
      unrealizedPnlEur: true,
      unrealizedPnlPct: true,
      weightPct: true,
    };
  });

  useEffect(() => {
    try {
      window.localStorage.setItem(COL_STORAGE_KEY, JSON.stringify(columnVisibility));
    } catch {
      // ignore
    }
  }, [columnVisibility]);

  useEffect(() => {
    if (initialAssetClass) setAssetFilter(initialAssetClass);
  }, [initialAssetClass]);

  const filtered = useMemo(() => {
    const items = posQ.data?.items ?? [];
    const q = searchText.trim().toLowerCase();
    return items.filter((h) => {
      if (statusFilter !== 'ALL' && h.status !== statusFilter) return false;
      if (assetFilter !== 'ALL' && h.assetClass !== assetFilter) return false;
      if (q) {
        const hay = `${h.name} ${h.isin ?? ''} ${h.cryptoId ?? ''} ${h.shortTicker}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [posQ.data, statusFilter, assetFilter, searchText]);

  const columns = useMemo(
    () => [
      colHelper.accessor('name', {
        header: 'Instrument',
        enableHiding: false,
        cell: (info) => {
          const h = info.row.original;
          return (
            <div className="min-w-[170px] max-w-[260px]">
              <Link
                to="/positions/$instrumentId"
                params={{ instrumentId: h.instrumentId }}
                search={(prev) => ({ ...prev, scope })}
                className="font-medium text-[var(--op-text)] hover:text-[var(--op-accent)] hover:underline"
              >
                {h.name}
              </Link>
              <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11.5px] text-[var(--op-muted)]">
                <span className="font-mono-data">{h.isin ?? h.cryptoId}</span>
                <span>·</span>
                <span>{h.assetClass}</span>
                {h.venue && (
                  <>
                    <span>·</span>
                    <span>{h.venue}</span>
                  </>
                )}
                {h.status === 'CLOSED' && <StatusBadge variant="neutral">Geschlossen</StatusBadge>}
              </div>
            </div>
          );
        },
      }),
      colHelper.accessor('accountName', {
        header: 'Konto',
        cell: (info) => <span className="text-[12.5px] text-[var(--op-muted)] whitespace-nowrap">{info.getValue()}</span>,
      }),
      colHelper.accessor('quantity', {
        header: 'Menge',
        sortingFn: (a, b) => (dec(a.original.quantity) ?? 0) - (dec(b.original.quantity) ?? 0),
        cell: (info) => {
          const h = info.row.original;
          const unit = h.provider === 'COINBASE' ? h.shortTicker : 'Stk.';
          return <span className="tabular-nums whitespace-nowrap">{formatQuantity(h.quantity, h.quantityScale)} {unit}</span>;
        },
      }),
      colHelper.accessor('priceEur', {
        header: 'Kurs (EUR)',
        sortingFn: (a, b) => cmpNullableNum(a.original.priceEur, b.original.priceEur),
        cell: (info) => {
          const h = info.row.original;
          return h.priceEur === null ? (
            <StatusBadge variant="warning">Fehlt</StatusBadge>
          ) : (
            <span className="tabular-nums whitespace-nowrap">{formatEUR(dec(h.priceEur))}</span>
          );
        },
      }),
      colHelper.accessor('marketValueEur', {
        header: 'Marktwert',
        sortingFn: (a, b) => cmpNullableNum(a.original.marketValueEur, b.original.marketValueEur),
        cell: (info) => {
          const v = info.getValue();
          return v === null ? (
            <StatusBadge variant="warning">Unbewertet</StatusBadge>
          ) : (
            <span className="font-semibold tabular-nums whitespace-nowrap">{formatEUR(dec(v))}</span>
          );
        },
      }),
      colHelper.accessor('costBasisEur', {
        header: 'Einstand (FIFO)',
        sortingFn: (a, b) => (dec(a.original.costBasisEur) ?? 0) - (dec(b.original.costBasisEur) ?? 0),
        cell: (info) => <span className="tabular-nums whitespace-nowrap">{formatEUR(dec(info.getValue()))}</span>,
      }),
      colHelper.accessor('unrealizedPnlEur', {
        header: 'Gewinn (€)',
        sortingFn: (a, b) => cmpNullableNum(a.original.unrealizedPnlEur, b.original.unrealizedPnlEur),
        cell: (info) => {
          const v = dec(info.getValue());
          if (v === null) return <span className="text-[var(--op-muted)]">—</span>;
          return (
            <span className={cn('font-medium tabular-nums whitespace-nowrap', v >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
              {formatEUR(v, { signed: true })}
            </span>
          );
        },
      }),
      colHelper.accessor('unrealizedPnlPct', {
        header: 'Gewinn (%)',
        sortingFn: (a, b) => cmpNullableNum(a.original.unrealizedPnlPct, b.original.unrealizedPnlPct),
        cell: (info) => {
          const v = dec(info.getValue());
          if (v === null) return <span className="text-[var(--op-muted)]">—</span>;
          return (
            <span className={cn('font-medium tabular-nums whitespace-nowrap', v >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
              {formatPercent(v, { signed: true })}
            </span>
          );
        },
      }),
      colHelper.accessor('weightPct', {
        header: 'Gewicht',
        sortingFn: (a, b) => cmpNullableNum(a.original.weightPct, b.original.weightPct),
        cell: (info) => {
          const v = dec(info.getValue());
          return <span className="tabular-nums whitespace-nowrap text-[var(--op-muted)]">{v === null ? '—' : formatPercent(v)}</span>;
        },
      }),
    ],
    [scope],
  );

  const table = useReactTable({
    data: filtered,
    columns,
    enableSortingRemoval: false,
    state: { sorting, columnVisibility },
    onSortingChange: setSorting,
    onColumnVisibilityChange: setColumnVisibility,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
  });

  if (posQ.isError) {
    return <QueryErrorPanel title="Positionen konnten nicht geladen werden" error={posQ.error} onRetry={() => void posQ.refetch()} />;
  }
  if (posQ.isPending) {
    return <Skeleton className="h-[420px]" />;
  }

  const resetFilters = () => {
    setSearchText('');
    setStatusFilter('OPEN');
    setAssetFilter('ALL');
  };
  const hasActiveFilter = searchText !== '' || statusFilter !== 'OPEN' || assetFilter !== 'ALL';

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Positionen &amp; Bestände</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            {filtered.length} Positionen angezeigt · FIFO-Einstand und Handelsplatz-Provenienz
          </p>
        </div>

        <div className="relative hidden md:block">
          <button
            type="button"
            onClick={() => setColMenuOpen((o) => !o)}
            aria-expanded={colMenuOpen}
            className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-3 text-[13px] font-medium hover:bg-[var(--op-surface-subtle)]"
          >
            <Columns3 className="h-4 w-4" aria-hidden="true" />
            Spalten
          </button>
          {colMenuOpen && (
            <div
              role="menu"
              aria-label="Spalten auswählen"
              className="absolute right-0 z-20 mt-1.5 w-52 rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-2 shadow-lg"
            >
              <div className="mb-1 px-2 text-[11px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
                Sichtbare Spalten
              </div>
              {table.getAllLeafColumns().map((col) => (
                <label
                  key={col.id}
                  className={cn(
                    'flex cursor-pointer items-center gap-2 rounded-[5px] px-2 py-1.5 text-[13px] hover:bg-[var(--op-surface-subtle)]',
                    !col.getCanHide() && 'opacity-60 cursor-not-allowed',
                  )}
                >
                  <input
                    type="checkbox"
                    checked={col.getIsVisible()}
                    disabled={!col.getCanHide()}
                    onChange={col.getToggleVisibilityHandler()}
                    className="h-4 w-4 accent-[var(--op-accent)]"
                  />
                  <span>{String(col.columnDef.header)}</span>
                </label>
              ))}
            </div>
          )}
        </div>
      </div>

      <Panel className="p-3 sm:p-4">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="relative min-w-[200px] flex-1">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-[var(--op-muted)]" aria-hidden="true" />
            <input
              type="search"
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder="Name, ISIN oder Ticker suchen..."
              aria-label="Positionen suchen"
              className="min-h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] pl-9 pr-3 text-[13.5px] text-[var(--op-text)] placeholder:text-[var(--op-muted)]"
            />
          </div>

          <select
            aria-label="Positionsstatus filtern"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value as 'OPEN' | 'CLOSED' | 'ALL')}
            className="h-[38px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px] text-[var(--op-text)]"
          >
            <option value="OPEN">Offene Positionen</option>
            <option value="CLOSED">Geschlossene Positionen</option>
            <option value="ALL">Alle Positionen</option>
          </select>

          <select
            aria-label="Anlageklasse filtern"
            value={assetFilter}
            onChange={(e) => setAssetFilter(e.target.value)}
            className="h-[38px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px] text-[var(--op-text)]"
          >
            <option value="ALL">Alle Klassen</option>
            <option value="ETF">ETF</option>
            <option value="Aktie">Aktie</option>
            <option value="Krypto">Krypto</option>
            <option value="Rohstoff">Rohstoff</option>
          </select>

          {hasActiveFilter && (
            <button
              type="button"
              onClick={resetFilters}
              className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] px-3 text-[12.5px] font-medium text-[var(--op-accent)] hover:bg-[var(--op-surface-subtle)]"
            >
              <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
              Filter zurücksetzen
            </button>
          )}
        </div>
      </Panel>

      {filtered.length === 0 ? (
        <Panel className="p-8 text-center">
          <p className="text-[15px] font-semibold">Keine Positionen für die aktuelle Filterauswahl</p>
          <p className="mt-1 text-[13px] text-[var(--op-muted)]">Passe Suche, Status oder Anlageklasse an oder setze die Filter zurück.</p>
          <button
            type="button"
            onClick={resetFilters}
            className="mt-4 inline-flex min-h-[40px] items-center gap-1.5 rounded-[6px] bg-[var(--op-accent)] px-4 text-[13px] font-medium text-white"
          >
            Alle Filter zurücksetzen
          </button>
        </Panel>
      ) : (
        <>
          <Panel className="hidden md:block">
            <div className="op-scroll overflow-x-auto">
              <table className="w-full text-left text-[13.5px]">
                <thead>
                  {table.getHeaderGroups().map((hg) => (
                    <tr key={hg.id} className="border-b border-[var(--op-divider)] text-[12px] text-[var(--op-muted)]">
                      {hg.headers.map((header) => {
                        const sorted = header.column.getIsSorted();
                        const ariaSort = sorted === 'asc' ? 'ascending' : sorted === 'desc' ? 'descending' : 'none';
                        const isNumeric = header.id !== 'name' && header.id !== 'accountName';
                        return (
                          <th
                            key={header.id}
                            aria-sort={ariaSort}
                            className={cn('px-2 py-2.5 first:pl-4 last:pr-4 font-medium whitespace-nowrap', isNumeric && 'text-right')}
                          >
                            <button
                              type="button"
                              onClick={header.column.getToggleSortingHandler()}
                              className={cn('inline-flex items-center gap-1 hover:text-[var(--op-text)]', isNumeric && 'flex-row-reverse')}
                            >
                              {flexRender(header.column.columnDef.header, header.getContext())}
                              {sorted === 'asc' ? (
                                <ArrowUp className="h-3.5 w-3.5 text-[var(--op-accent)]" aria-hidden="true" />
                              ) : sorted === 'desc' ? (
                                <ArrowDown className="h-3.5 w-3.5 text-[var(--op-accent)]" aria-hidden="true" />
                              ) : (
                                <ArrowUpDown className="h-3 w-3 opacity-40" aria-hidden="true" />
                              )}
                            </button>
                          </th>
                        );
                      })}
                    </tr>
                  ))}
                </thead>
                <tbody>
                  {table.getRowModel().rows.map((row) => (
                    <tr
                      key={row.id}
                      className="min-h-[48px] border-b border-[var(--op-divider)]/60 transition-colors hover:bg-[var(--op-surface-subtle)]/60"
                    >
                      {row.getVisibleCells().map((cell) => {
                        const isNumeric = cell.column.id !== 'name' && cell.column.id !== 'accountName';
                        return (
                          <td key={cell.id} className={cn('px-2 py-3 first:pl-4 last:pr-4', isNumeric && 'text-right')}>
                            {flexRender(cell.column.columnDef.cell, cell.getContext())}
                          </td>
                        );
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Panel>

          <div className="space-y-3 md:hidden">
            {table.getRowModel().rows.map((row) => {
              const h = row.original;
              const pnlNum = dec(h.unrealizedPnlEur);
              const pnlPct = dec(h.unrealizedPnlPct);
              const unit = h.provider === 'COINBASE' ? h.shortTicker : 'Stk.';
              return (
                <Panel key={`${h.accountId}-${h.instrumentId}`} className="p-3.5">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <Link
                        to="/positions/$instrumentId"
                        params={{ instrumentId: h.instrumentId }}
                        search={(prev) => ({ ...prev, scope })}
                        className="block text-[14.5px] font-semibold text-[var(--op-text)] hover:text-[var(--op-accent)]"
                      >
                        {h.name}
                      </Link>
                      <div className="mt-0.5 text-[11.5px] text-[var(--op-muted)]">
                        <span className="font-mono-data">{h.isin ?? h.cryptoId}</span> · {h.accountName}
                      </div>
                    </div>
                    <div className="text-right shrink-0">
                      <div className="text-[15px] font-bold tabular-nums">
                        {h.marketValueEur === null ? <StatusBadge variant="warning">Kurs fehlt</StatusBadge> : formatEUR(dec(h.marketValueEur))}
                      </div>
                      {pnlNum !== null && (
                        <div className={cn('text-[12px] font-medium tabular-nums', pnlNum >= 0 ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                          {formatEUR(pnlNum, { signed: true })} ({formatPercent(pnlPct, { signed: true })})
                        </div>
                      )}
                    </div>
                  </div>
                  <div className="mt-2.5 flex items-center justify-between border-t border-[var(--op-divider)] pt-2 text-[12px] text-[var(--op-muted)]">
                    <span className="tabular-nums">{formatQuantity(h.quantity, h.quantityScale)} {unit}</span>
                    <span className="tabular-nums">Einstand {formatEUR(dec(h.costBasisEur))}</span>
                  </div>
                </Panel>
              );
            })}
          </div>
        </>
      )}
    </div>
  );
}
