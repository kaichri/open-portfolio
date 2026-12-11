import { useState } from 'react';
import { AlertTriangle, Landmark, ShieldAlert, ShieldCheck, ShieldOff } from 'lucide-react';
import { SCOPE_SUMMARIES, SYNTHETIC_HOLDINGS, type PortfolioScope } from '@/data/syntheticPortfolio';
import { formatEUR, formatPercent } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Panel, PanelHeader, StatusBadge } from '@/components/ui/primitives';

export function FinancingPage({ scope }: { scope: PortfolioScope }) {
  const flatex = SCOPE_SUMMARIES.flatex;
  const [priceShockPct, setPriceShockPct] = useState(0); // 0 to -40
  const [lendingRatioPct, setLendingRatioPct] = useState(60); // 60 down to 30

  const flatexCollateralHoldings = SYNTHETIC_HOLDINGS.filter(
    (h) => h.scope === 'flatex' && h.status === 'OPEN' && h.collateralEligible && h.marketValueEUR !== null,
  );
  const excludedCoinbase = SYNTHETIC_HOLDINGS.filter((h) => h.scope === 'coinbase' && h.status === 'OPEN');

  const stressedAssets = flatex.assetsEUR * (1 + priceShockPct / 100);
  const stressedCollateral = stressedAssets * (lendingRatioPct / 100);
  const stressedCoverage = Math.min(flatex.creditLimitEUR, stressedCollateral);
  const stressedHeadroom = stressedCoverage - flatex.creditUsedEUR;
  const stressedUtil = stressedCoverage > 0 ? (flatex.creditUsedEUR / stressedCoverage) * 100 : 100;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-[22px] font-bold tracking-[-0.02em]">Kredit &amp; Sicherheiten</h1>
            <StatusBadge variant="warning" showIcon>Vorschau · M4</StatusBadge>
          </div>
          <p className="mt-0.5 text-[13px] text-[var(--op-muted)]">
            Flatex-Wertpapierkredit mit synthetischem Regelstand · Vertragsgrenzen, Kappungen und Zinsregeln werden in M4 verifiziert
          </p>
        </div>
        {scope === 'coinbase' && (
          <StatusBadge variant="neutral">Kontext Coinbase hat keinen Kredit · Flatex-Vertrag angezeigt</StatusBadge>
        )}
      </div>

      {/* Explicit Coinbase Exclusion Banner */}
      <div className="flex items-start gap-2.5 rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-4 py-3 text-[13px]">
        <ShieldAlert className="mt-0.5 h-4.5 w-4.5 shrink-0 text-[var(--op-accent)]" aria-hidden="true" />
        <div>
          <strong className="text-[var(--op-text)]">Strikte Sicherheiten-Isolation:</strong>{' '}
          <span className="text-[var(--op-muted)]">
            Coinbase-Kryptobestände ({formatEUR(25000)}) und Coinbase-EUR-Cash ({formatEUR(5000)}) zählen zum konsolidierten Gesamtvermögen, bleiben aber sowohl fachlich als auch per SQLite-Constraint/Trigger vollständig außerhalb der Flatex-Kreditsicherheiten.
          </span>
        </div>
      </div>

      {/* Base Credit KPIs (identical to Dashboard UI05!) */}
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <Panel className="p-4">
          <div className="text-[12px] text-[var(--op-muted)]">Verfügbarer Puffer (Basis)</div>
          <div className="mt-1 text-[22px] font-bold tabular-nums text-[var(--op-positive)]">{formatEUR(flatex.creditHeadroomEUR)}</div>
        </Panel>
        <Panel className="p-4">
          <div className="text-[12px] text-[var(--op-muted)]">Genutzter Kredit</div>
          <div className="mt-1 text-[22px] font-bold tabular-nums text-[var(--op-negative)]">{formatEUR(flatex.creditUsedEUR)}</div>
        </Panel>
        <Panel className="p-4">
          <div className="text-[12px] text-[var(--op-muted)]">Verfügbare Deckung</div>
          <div className="mt-1 text-[22px] font-bold tabular-nums">{formatEUR(flatex.availableCoverageEUR)}</div>
        </Panel>
        <Panel className="p-4">
          <div className="text-[12px] text-[var(--op-muted)]">Kreditlimit / Auslastung</div>
          <div className="mt-1 text-[22px] font-bold tabular-nums">
            {formatEUR(flatex.creditLimitEUR).replace(',00', '')} · {formatPercent(flatex.creditUtilizationPct)}
          </div>
        </Panel>
      </div>

      {/* Interactive Stress Preview (matches domain-model.md golden example: -25% price + 40% lending -> 0 EUR headroom!) */}
      <Panel>
        <PanelHeader
          title="Stress-Vorschau (ohne Ledger-Änderung)"
          subtitle="Simuliert Kursrückgang und Beleihungsabschlag auf den verpfändeten Flatex-Beständen"
          action={
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => {
                  setPriceShockPct(-25);
                  setLendingRatioPct(40);
                }}
                className="min-h-[34px] rounded-[6px] border border-[var(--op-divider)] px-2.5 text-[12px] font-medium text-[var(--op-accent)] hover:bg-[var(--op-surface-subtle)]"
              >
                Referenzfall (−25 % / 40 %)
              </button>
              <button
                type="button"
                onClick={() => {
                  setPriceShockPct(0);
                  setLendingRatioPct(60);
                }}
                className="min-h-[34px] rounded-[6px] border border-[var(--op-divider)] px-2.5 text-[12px] font-medium text-[var(--op-muted)] hover:bg-[var(--op-surface-subtle)]"
              >
                Basis
              </button>
            </div>
          }
        />
        <div className="grid grid-cols-1 gap-5 p-4 md:grid-cols-2 sm:p-5">
          <div className="space-y-4">
            <div>
              <div className="flex justify-between text-[13px]">
                <label htmlFor="price-shock" className="font-medium">Preisschock (Flatex-Sicherheiten)</label>
                <span className="font-semibold tabular-nums">{formatPercent(priceShockPct, { signed: true })}</span>
              </div>
              <input
                id="price-shock"
                type="range"
                min={-40}
                max={0}
                step={5}
                value={priceShockPct}
                onChange={(e) => setPriceShockPct(Number(e.target.value))}
                className="mt-2 w-full accent-[var(--op-accent)]"
              />
            </div>

            <div>
              <div className="flex justify-between text-[13px]">
                <label htmlFor="lending-ratio" className="font-medium">Effektiver Beleihungssatz</label>
                <span className="font-semibold tabular-nums">{formatPercent(lendingRatioPct)}</span>
              </div>
              <input
                id="lending-ratio"
                type="range"
                min={30}
                max={60}
                step={5}
                value={lendingRatioPct}
                onChange={(e) => setLendingRatioPct(Number(e.target.value))}
                className="mt-2 w-full accent-[var(--op-accent)]"
              />
            </div>
          </div>

          <div className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 p-4">
            <div className="flex items-center justify-between">
              <span className="text-[13px] font-semibold">Simulierter Kreditpuffer</span>
              {stressedHeadroom < 0 ? (
                <StatusBadge variant="negative" showIcon>Modellierte Unterdeckung</StatusBadge>
              ) : stressedHeadroom === 0 ? (
                <StatusBadge variant="warning" showIcon>Grenzwert (0,00 €)</StatusBadge>
              ) : (
                <StatusBadge variant="positive" showIcon>Gedeckt</StatusBadge>
              )}
            </div>
            <div
              className={cn(
                'mt-2 text-[28px] font-bold tabular-nums',
                stressedHeadroom < 0
                  ? 'text-[var(--op-negative)]'
                  : stressedHeadroom === 0
                    ? 'text-[var(--op-warning)]'
                    : 'text-[var(--op-positive)]',
              )}
            >
              {formatEUR(stressedHeadroom)}
            </div>
            <dl className="mt-3 grid grid-cols-2 gap-2 text-[12.5px]">
              <div>
                <dt className="text-[var(--op-muted)]">Sicherheiten (Stress)</dt>
                <dd className="font-semibold tabular-nums">{formatEUR(stressedAssets)}</dd>
              </div>
              <div>
                <dt className="text-[var(--op-muted)]">Deckung / Auslastung</dt>
                <dd className="font-semibold tabular-nums">
                  {formatEUR(stressedCoverage)} ({formatPercent(stressedUtil)})
                </dd>
              </div>
            </dl>
            {stressedHeadroom <= 0 && (
              <p className="mt-2 flex items-center gap-1.5 text-[12px] text-[var(--op-warning)]">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                Vertraglicher Margin-Call-Status wird erst nach Hinterlegung dokumentierter Vertragsregeln (M4) ausgegeben.
              </p>
            )}
          </div>
        </div>
      </Panel>

      {/* Eligible Flatex vs. Excluded Coinbase Collateral */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <Panel>
          <PanelHeader
            title="Anrechenbare Flatex-Sicherheiten"
            subtitle="Verpfändetes Flatex-AT-Depot"
            action={<Landmark className="h-4 w-4 text-[var(--op-positive)]" aria-hidden="true" />}
          />
          <div className="divide-y divide-[var(--op-divider)]/60">
            {flatexCollateralHoldings.map((h) => (
              <div key={h.id} className="flex items-center justify-between gap-2 px-4 py-3 text-[13px]">
                <div className="min-w-0">
                  <div className="truncate font-medium">{h.name}</div>
                  <div className="text-[11.5px] text-[var(--op-muted)]">
                    <ShieldCheck className="mr-1 inline h-3.5 w-3.5 text-[var(--op-positive)]" aria-hidden="true" />
                    Beleihung {h.lendingRatioPct} %
                  </div>
                </div>
                <div className="text-right tabular-nums shrink-0">
                  <div className="font-semibold">{formatEUR((h.marketValueEUR ?? 0) * (h.lendingRatioPct / 100))}</div>
                  <div className="text-[11.5px] text-[var(--op-muted)]">von {formatEUR(h.marketValueEUR)}</div>
                </div>
              </div>
            ))}
          </div>
        </Panel>

        <Panel>
          <PanelHeader
            title="Ausgeschlossene Konten (Coinbase)"
            subtitle="0,00 € Anrechnung für Flatex-Kredit"
            action={<ShieldOff className="h-4 w-4 text-[var(--op-muted)]" aria-hidden="true" />}
          />
          <div className="divide-y divide-[var(--op-divider)]/60">
            {excludedCoinbase.map((h) => (
              <div key={h.id} className="flex items-center justify-between gap-2 px-4 py-3 text-[13px]">
                <div>
                  <div className="font-medium">{h.name}</div>
                  <div className="text-[11.5px] text-[var(--op-muted)]">Coinbase · Nicht beleihbar</div>
                </div>
                <div className="text-right tabular-nums">
                  <div className="font-semibold text-[var(--op-muted)]">0,00 €</div>
                  <div className="text-[11.5px] text-[var(--op-muted)]">Marktwert {formatEUR(h.marketValueEUR)}</div>
                </div>
              </div>
            ))}
            <div className="flex items-center justify-between gap-2 px-4 py-3 text-[13px]">
              <div>
                <div className="font-medium">Coinbase EUR Cash</div>
                <div className="text-[11.5px] text-[var(--op-muted)]">Coinbase · Nicht beleihbar</div>
              </div>
              <div className="text-right tabular-nums">
                <div className="font-semibold text-[var(--op-muted)]">0,00 €</div>
                <div className="text-[11.5px] text-[var(--op-muted)]">Saldo {formatEUR(5000)}</div>
              </div>
            </div>
          </div>
        </Panel>
      </div>
    </div>
  );
}
