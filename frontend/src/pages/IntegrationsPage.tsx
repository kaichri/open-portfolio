import { useRef, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { motion } from 'motion/react';
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Clock,
  FileSpreadsheet,
  History,
  Lock,
  RefreshCw,
  ShieldCheck,
  Upload,
} from 'lucide-react';
import {
  useCoinbaseStatus,
  useImportCoinbaseCSV,
  useMigrationPlan,
  useTriggerCoinbaseSync,
  useUpsertCutoverPolicy,
  type CutoverPolicyDTO,
  type PortfolioScope,
  type ReconciliationRowDTO,
} from '@/lib/api';
import { formatDateAT, formatEUR, formatQuantity } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';

function formatTimestampAT(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return new Intl.DateTimeFormat('de-AT', {
    dateStyle: 'medium',
    timeStyle: 'short',
    timeZone: 'Europe/Vienna',
  }).format(d);
}

function formatReconQty(qtyStr: string, symbol: string): string {
  if (symbol === 'EUR') {
    const n = Number(qtyStr);
    return Number.isNaN(n) ? qtyStr : formatEUR(n);
  }
  return `${formatQuantity(qtyStr, 8)} ${symbol}`;
}

function reconBadge(status: ReconciliationRowDTO['status']) {
  switch (status) {
    case 'MATCHED':
      return <StatusBadge variant="positive">Abgestimmt</StatusBadge>;
    case 'PENDING_TRANSFER':
      return <StatusBadge variant="warning">Offener Transfer</StatusBadge>;
    case 'DISCREPANCY':
      return <StatusBadge variant="negative">Abweichung</StatusBadge>;
  }
}

export function IntegrationsPage({ scope }: { scope: PortfolioScope }) {
  const cbQ = useCoinbaseStatus();
  const migQ = useMigrationPlan();
  const syncMut = useTriggerCoinbaseSync();
  const csvMut = useImportCoinbaseCSV();
  const policyMut = useUpsertCutoverPolicy();

  const [syncMode, setSyncMode] = useState<'INCREMENTAL' | 'BACKFILL' | 'RECONCILE'>('INCREMENTAL');
  const [banner, setBanner] = useState<string | null>(null);
  const [cutoverDrafts, setCutoverDrafts] = useState<Record<string, string>>({});
  const csvInputRef = useRef<HTMLInputElement | null>(null);

  if (cbQ.isError) {
    return (
      <QueryErrorPanel
        title="Integrationsstatus konnte nicht geladen werden"
        error={cbQ.error}
        onRetry={() => void cbQ.refetch()}
      />
    );
  }
  if (migQ.isError) {
    return (
      <QueryErrorPanel
        title="Migrationsplan konnte nicht geladen werden"
        error={migQ.error}
        onRetry={() => void migQ.refetch()}
      />
    );
  }
  if (cbQ.isPending || migQ.isPending || !cbQ.data || !migQ.data) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-[110px]" />
        <Skeleton className="h-[260px]" />
        <Skeleton className="h-[260px]" />
      </div>
    );
  }

  const cb = cbQ.data;
  const mig = migQ.data;

  const matchedCount = cb.reconciliation.filter((r) => r.status === 'MATCHED').length;
  const pendingReconCount = cb.reconciliation.filter((r) => r.status === 'PENDING_TRANSFER').length;
  const discrepancyCount = cb.reconciliation.filter((r) => r.status === 'DISCREPANCY').length;

  const handleSync = async () => {
    setBanner(null);
    const res = await syncMut.mutateAsync(syncMode);
    setBanner(
      `Coinbase-Sync (${res.run.mode}) abgeschlossen: ${res.run.itemsImported} importiert · ${res.run.itemsDuplicate} Dublette(n) übersprungen · ${res.run.itemsPending} offene(r) Transfer(s).`,
    );
  };

  const handleCSVUpload = async (file: File | null) => {
    if (!file) return;
    setBanner(null);
    const res = await csvMut.mutateAsync(file);
    setBanner(
      `Coinbase CSV-Fallback (${file.name}): ${res.run.itemsImported} neue Buchung(en) übernommen · ${res.run.itemsDuplicate} Dublette(n) erkannt.`,
    );
    if (csvInputRef.current) csvInputRef.current.value = '';
  };

  const handleSavePolicy = async (p: CutoverPolicyDTO) => {
    const nextDate = cutoverDrafts[p.policyKey] ?? p.cutoverDate;
    setBanner(null);
    await policyMut.mutateAsync({
      policyKey: p.policyKey,
      historicalSource: p.historicalSource,
      primarySource: p.primarySource,
      targetAccountId: p.targetAccountId,
      cutoverDate: nextDate,
      notes: p.notes,
    });
    setBanner(`Cutover-Stichtag für ${p.policyKey} auf ${formatDateAT(nextDate)} gespeichert.`);
  };

  return (
    <motion.div
      initial={{ opacity: 0, y: 6 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: 0.2 }}
      className="space-y-5"
    >
      {/* Page Title */}
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Integrationen &amp; Synchronisierung</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            Lesender Coinbase-Adapter inkl. CSV-Fallback, Bestandsabgleich pro Asset &amp; historische Parqet-Migrationsvorbereitung
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge variant="accent">
            <Lock className="mr-1 h-3 w-3" aria-hidden="true" />
            Coinbase Read-Only
          </StatusBadge>
          {cb.syntheticMode && <StatusBadge variant="neutral">Synthetisches Fixture · M3</StatusBadge>}
        </div>
      </div>

      {/* Feedback banners */}
      {banner && (
        <div
          role="status"
          className="flex items-center gap-2 rounded-[8px] border border-[var(--op-positive)]/30 bg-[var(--op-positive-soft)] px-3.5 py-2.5 text-[13px] text-[var(--op-positive)]"
        >
          <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{banner}</span>
        </div>
      )}
      {(syncMut.isError || csvMut.isError || policyMut.isError) && (
        <div
          role="alert"
          className="flex items-center gap-2 rounded-[8px] border border-[var(--op-negative)]/30 bg-[var(--op-negative-soft)] px-3.5 py-2.5 text-[13px] text-[var(--op-negative)]"
        >
          <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>
            {((syncMut.error ?? csvMut.error ?? policyMut.error) as Error).message}
          </span>
        </div>
      )}

      {/* KPI Strip */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Coinbase-Adapter</div>
          <div className="mt-1 text-[17px] font-bold tracking-[-0.02em]">
            {cb.syntheticMode ? 'Synthetisch (Lokal)' : cb.apiConfigured ? 'API Read-Only' : 'CSV-Fallback'}
          </div>
          <div className="mt-1 text-[12px] text-[var(--op-muted)]">
            Nur lesende Zugriffe · 0 Schreibrechte
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Bestandsabgleich</div>
          <div className="mt-1 flex items-baseline gap-2">
            <span className="text-[20px] font-bold tabular-nums">
              {matchedCount} / {cb.reconciliation.length}
            </span>
            <span className="text-[12.5px] text-[var(--op-muted)]">abgestimmt</span>
          </div>
          <div className="mt-1 text-[12px] text-[var(--op-muted)]">
            {pendingReconCount > 0
              ? `${pendingReconCount} offener Transfer · `
              : ''}
            {discrepancyCount === 0 ? 'Keine ungeklärten Differenzen' : `${discrepancyCount} Abweichung(en)`}
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Letzter Sync-Lauf</div>
          <div className="mt-1 text-[15px] font-semibold tabular-nums">
            {cb.latestRun ? formatTimestampAT(cb.latestRun.startedAt) : 'Noch kein Sync'}
          </div>
          <div className="mt-1 text-[12px] text-[var(--op-muted)]">
            {cb.latestRun
              ? `${cb.latestRun.itemsImported} neu · ${cb.latestRun.itemsDuplicate} Dubl. · ${cb.latestRun.itemsPending} offen`
              : 'Bereit für idempotenten Start'}
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Flatex-Sicherheiten-Trennung</div>
          <div className="mt-1 flex items-center gap-1.5 text-[17px] font-bold text-[var(--op-positive)] tabular-nums">
            <ShieldCheck className="h-4.5 w-4.5" aria-hidden="true" />
            0,00 € Coinbase
          </div>
          <div className="mt-1 text-[12px] text-[var(--op-muted)]">
            Strikt per Domain &amp; SQLite-Trigger getrennt
          </div>
        </Panel>
      </div>

      {/* Section 1: Coinbase Read-Only Sync + CSV Fallback Controls */}
      <Panel>
        <PanelHeader
          title="Coinbase Synchronisierung &amp; CSV-Fallback"
          subtitle="Unterstützt Krypto-Käufe, Sparpläne, Verkäufe, Swaps (ohne TWR-Verzerrung), Staking-Rewards, Gebühren &amp; interne Transfers"
          action={
            <div className="flex flex-wrap items-center gap-2">
              <select
                aria-label="Synchronisationsmodus wählen"
                value={syncMode}
                onChange={(e) => setSyncMode(e.target.value as 'INCREMENTAL' | 'BACKFILL' | 'RECONCILE')}
                className="h-[38px] leading-[36px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px]"
              >
                <option value="INCREMENTAL">Inkrementell (Cursor)</option>
                <option value="BACKFILL">Vollständiger Backfill</option>
                <option value="RECONCILE">Nur Bestandsabgleich</option>
              </select>
              <button
                type="button"
                disabled={syncMut.isPending || !cb.apiConfigured}
                title={!cb.apiConfigured ? (cb.liveModeDisabledReason ?? 'Coinbase-Live-API ist derzeit gesperrt (IN-05)') : undefined}
                onClick={() => void handleSync()}
                className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] bg-[#2563EB] px-4 text-[13px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-50"
              >
                <RefreshCw className={cn('h-4 w-4', syncMut.isPending && 'animate-spin')} aria-hidden="true" />
                {syncMut.isPending ? 'Synchronisiere…' : !cb.apiConfigured ? 'Live-API gesperrt (IN-05)' : 'Coinbase Sync ausführen'}
              </button>
              <input
                ref={csvInputRef}
                type="file"
                accept=".csv"
                aria-label="Coinbase CSV-Fallback-Datei wählen"
                onChange={(e) => void handleCSVUpload(e.target.files?.[0] ?? null)}
                className="hidden"
              />
              <button
                type="button"
                disabled={csvMut.isPending}
                onClick={() => csvInputRef.current?.click()}
                className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-3.5 text-[13px] font-medium hover:bg-[var(--op-surface-subtle)] disabled:opacity-50"
              >
                <Upload className="h-4 w-4" aria-hidden="true" />
                {csvMut.isPending ? 'Importiere CSV…' : 'CSV-Fallback laden'}
              </button>
            </div>
          }
        />

        {/* Balance Reconciliation Table (Desktop) + Cards (Mobile) */}
        <div className="p-4">
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-[14px] font-semibold">Bestandsabgleich pro Asset (Ledger vs. Coinbase)</h3>
            <span className="text-[12px] text-[var(--op-muted)]">
              Exakte Dezimalarithmetik (<code>apd/v3</code>, bis 8 Nachkommastellen)
            </span>
          </div>

          {cb.reconciliation.length === 0 ? (
            <div className="rounded-[8px] border border-dashed border-[var(--op-divider)] p-6 text-center text-[13px] text-[var(--op-muted)]">
              Noch kein Bestandsabgleich vorhanden. Starte einen Sync oder Abgleich oben.
            </div>
          ) : (
            <>
              <div className="hidden overflow-x-auto md:block">
                <table className="w-full text-left text-[13px]">
                  <thead>
                    <tr className="border-b border-[var(--op-divider)] text-[11.5px] uppercase tracking-wider text-[var(--op-muted)]">
                      <th className="py-2 pr-3 font-medium">Asset</th>
                      <th className="py-2 px-3 text-right font-medium">Ledger-Bestand</th>
                      <th className="py-2 px-3 text-right font-medium">Coinbase-Bestand</th>
                      <th className="py-2 px-3 text-right font-medium">Offene Transfers</th>
                      <th className="py-2 px-3 text-right font-medium">Differenz (Δ)</th>
                      <th className="py-2 px-3 font-medium">Status</th>
                      <th className="py-2 pl-3 font-medium">Hinweis</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--op-divider)]/60">
                    {cb.reconciliation.map((r) => (
                      <tr key={r.id} className="hover:bg-[var(--op-surface-subtle)]/40">
                        <td className="py-2.5 pr-3 font-semibold">{r.assetSymbol}</td>
                        <td className="py-2.5 px-3 text-right tabular-nums">
                          {formatReconQty(r.ledgerQuantity, r.assetSymbol)}
                        </td>
                        <td className="py-2.5 px-3 text-right tabular-nums">
                          {formatReconQty(r.externalQuantity, r.assetSymbol)}
                        </td>
                        <td className="py-2.5 px-3 text-right tabular-nums text-[var(--op-muted)]">
                          {Number(r.pendingQuantity) === 0 ? '—' : formatReconQty(r.pendingQuantity, r.assetSymbol)}
                        </td>
                        <td
                          className={cn(
                            'py-2.5 px-3 text-right font-medium tabular-nums',
                            Number(r.deltaQuantity) === 0
                              ? 'text-[var(--op-positive)]'
                              : r.status === 'PENDING_TRANSFER'
                                ? 'text-[var(--op-warning)]'
                                : 'text-[var(--op-negative)]',
                          )}
                        >
                          {Number(r.deltaQuantity) === 0 ? '0' : formatReconQty(r.deltaQuantity, r.assetSymbol)}
                        </td>
                        <td className="py-2.5 px-3">{reconBadge(r.status)}</td>
                        <td className="py-2.5 pl-3 text-[12px] text-[var(--op-muted)]">{r.note}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>

              {/* Mobile cards */}
              <div className="space-y-2.5 md:hidden">
                {cb.reconciliation.map((r) => (
                  <div key={r.id} className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/40 p-3">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[14px] font-bold">{r.assetSymbol}</span>
                      {reconBadge(r.status)}
                    </div>
                    <dl className="mt-2 grid grid-cols-2 gap-2 text-[12.5px] tabular-nums">
                      <div>
                        <dt className="text-[var(--op-muted)]">Ledger</dt>
                        <dd className="font-medium">{formatReconQty(r.ledgerQuantity, r.assetSymbol)}</dd>
                      </div>
                      <div>
                        <dt className="text-[var(--op-muted)]">Coinbase</dt>
                        <dd className="font-medium">{formatReconQty(r.externalQuantity, r.assetSymbol)}</dd>
                      </div>
                    </dl>
                    {r.note && <p className="mt-1.5 text-[11.5px] text-[var(--op-muted)]">{r.note}</p>}
                  </div>
                ))}
              </div>
            </>
          )}

          {/* Open Pending Transfers */}
          {cb.pendingTransfers.length > 0 && (
            <div className="mt-4 rounded-[8px] border border-[var(--op-warning)]/35 bg-[var(--op-warning-soft)] p-3.5">
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--op-warning)]">
                <Clock className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span>{cb.pendingTransfers.length} offene(r) Transfer(s) warten auf Finalisierung</span>
              </div>
              <ul className="mt-2 space-y-1.5 text-[12.5px]">
                {cb.pendingTransfers.map((pt) => (
                  <li key={pt.id} className="flex flex-wrap items-center justify-between gap-2">
                    <span>
                      <strong>{pt.direction === 'IN' ? 'Eingang' : 'Ausgang'}</strong> ·{' '}
                      <span className="tabular-nums font-medium">{formatReconQty(pt.quantity, pt.assetSymbol)}</span>{' '}
                      <span className="text-[var(--op-muted)]">({pt.externalReference})</span>
                    </span>
                    <span className="text-[12px] text-[var(--op-muted)]">{formatTimestampAT(pt.observedAt)}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </Panel>

      {/* Section 2: Sync Run History */}
      <Panel>
        <PanelHeader
          title="Synchronisationsverlauf"
          subtitle="Idempotente Läufe von Coinbase-API und CSV-Fallback inkl. Dubletten- und Pending-Zähler"
          action={
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--op-muted)]">
              <History className="h-3.5 w-3.5" aria-hidden="true" />
              {cb.runs.length} {cb.runs.length === 1 ? 'Lauf' : 'Läufe'} protokolliert
            </span>
          }
        />
        <div className="p-4">
          {cb.runs.length === 0 ? (
            <p className="text-[13px] text-[var(--op-muted)]">
              Noch kein Coinbase-Sync ausgeführt. Ein Klick auf „Coinbase Sync ausführen“ importiert die synthetischen M3-Testbuchungen (Sparplan, ETH→SOL Swap, Staking-Reward &amp; offener SOL-Transfer) idempotent.
            </p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--op-divider)] text-[11px] uppercase tracking-wider text-[var(--op-muted)]">
                    <th className="py-2 pr-3 font-medium">Zeitpunkt</th>
                    <th className="py-2 px-3 font-medium">Quelle</th>
                    <th className="py-2 px-3 font-medium">Modus</th>
                    <th className="py-2 px-3 text-right font-medium">Neu</th>
                    <th className="py-2 px-3 text-right font-medium">Dubletten</th>
                    <th className="py-2 px-3 text-right font-medium">Offen</th>
                    <th className="py-2 pl-3 font-medium">Status</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--op-divider)]/60">
                  {cb.runs.map((run) => (
                    <tr key={run.id}>
                      <td className="py-2 pr-3 tabular-nums whitespace-nowrap">{formatTimestampAT(run.startedAt)}</td>
                      <td className="py-2 px-3 font-medium">{run.provider}</td>
                      <td className="py-2 px-3 text-[var(--op-muted)]">{run.mode}</td>
                      <td className="py-2 px-3 text-right font-semibold tabular-nums">{run.itemsImported}</td>
                      <td className="py-2 px-3 text-right tabular-nums text-[var(--op-muted)]">{run.itemsDuplicate}</td>
                      <td className="py-2 px-3 text-right tabular-nums">{run.itemsPending}</td>
                      <td className="py-2 pl-3">
                        <StatusBadge
                          variant={
                            run.status === 'COMPLETED'
                              ? 'positive'
                              : run.status === 'PARTIAL'
                                ? 'warning'
                                : 'negative'
                          }
                        >
                          {run.status}
                        </StatusBadge>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Panel>

      {/* Section 3: Historical Parqet Migration & Cutover Preparation */}
      <Panel>
        <PanelHeader
          title="Historische Parqet-Datenmigration &amp; Cutover-Strategie"
          subtitle="Vorbereitung der historischen Übernahme inklusive Cutover-Stichtagen und quellenübergreifender Dublettenerkennung"
          action={
            <Link
              to="/imports"
              search={(prev) => ({ ...prev, scope })}
              className="inline-flex min-h-[36px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-3 text-[12.5px] font-medium hover:bg-[var(--op-surface-subtle)]"
            >
              <FileSpreadsheet className="h-3.5 w-3.5" aria-hidden="true" />
              Zur Importvorschau
              <ArrowRight className="h-3.5 w-3.5" aria-hidden="true" />
            </Link>
          }
        />

        <div className="space-y-4 p-4">
          {/* Explicit IN-02 Notice */}
          <div className="rounded-[8px] border border-[var(--op-warning)]/35 bg-[var(--op-warning-soft)] p-3.5 text-[13px]">
            <div className="flex flex-wrap items-center gap-2 font-semibold text-[var(--op-warning)]">
              <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>IN-02 · Reales Parqet-Exportformat noch nicht verifiziert</span>
              <StatusBadge variant="warning">Profil: {mig.parqetParserProfile}</StatusBadge>
            </div>
            <p className="mt-1 text-[12.5px] text-[var(--op-text)]">
              Unbekannte oder unverifizierte CSV-Formate werden deterministisch mit <code>UNVERIFIED_PARQET_EXPORT_FORMAT</code> abgewiesen. Die komplette Cutover- und quellenübergreifende Dublettenmechanik ist vorab über den synthetischen Migrations-Adapter einsatzbereit und getestet.
            </p>
          </div>

          {/* Cutover Policies */}
          <div>
            <h3 className="mb-2.5 text-[14px] font-semibold">Konfigurierte Cutover-Stichtage je Primärquelle</h3>
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
              {mig.policies.map((p) => {
                const draft = cutoverDrafts[p.policyKey] ?? p.cutoverDate;
                const changed = draft !== p.cutoverDate;
                return (
                  <div
                    key={p.id}
                    className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/40 p-3.5"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[13.5px] font-semibold">{p.policyKey}</span>
                      <StatusBadge variant="neutral">
                        {p.historicalSource === 'PARQET_HISTORICAL_SYNTHETIC' ? 'Parqet Hist.' : p.historicalSource} → {p.primarySource}
                      </StatusBadge>
                    </div>
                    {p.notes && <p className="mt-1.5 text-[12px] text-[var(--op-muted)]">{p.notes}</p>}
                    <div className="mt-3 flex flex-wrap items-center gap-2">
                      <label className="text-[12px] font-medium text-[var(--op-muted)]" htmlFor={`cutover-${p.policyKey}`}>
                        Cutover-Datum:
                      </label>
                      <input
                        id={`cutover-${p.policyKey}`}
                        type="date"
                        value={draft}
                        onChange={(e) =>
                          setCutoverDrafts((prev) => ({ ...prev, [p.policyKey]: e.target.value }))
                        }
                        className="h-[34px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-2.5 text-[12.5px] tabular-nums"
                      />
                      <button
                        type="button"
                        disabled={!changed || policyMut.isPending}
                        onClick={() => void handleSavePolicy(p)}
                        className="inline-flex h-[34px] items-center rounded-[6px] bg-[#2563EB] px-3 text-[12.5px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-40"
                      >
                        Speichern
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          </div>

          {/* Checklist + Source Coverage */}
          <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
            <div>
              <h3 className="mb-2 text-[14px] font-semibold">Migrations-Checkliste</h3>
              <ul className="space-y-2">
                {mig.checklist.map((item) => (
                  <li
                    key={item.id}
                    className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-bg)]/60 p-3"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[13px] font-semibold">{item.title}</span>
                      <StatusBadge
                        variant={
                          item.status === 'READY'
                            ? 'positive'
                            : item.status === 'BLOCKED_EXTERNAL'
                              ? 'warning'
                              : 'accent'
                        }
                      >
                        {item.status === 'READY'
                          ? 'Bereit'
                          : item.status === 'BLOCKED_EXTERNAL'
                            ? 'Offener Nachweis'
                            : 'Prüfung offen'}
                      </StatusBadge>
                    </div>
                    <p className="mt-1 text-[12px] text-[var(--op-muted)]">{item.detail}</p>
                  </li>
                ))}
              </ul>
            </div>

            <div>
              <h3 className="mb-2 text-[14px] font-semibold">Aktive Quellenabdeckung im Ledger</h3>
              <div className="overflow-x-auto rounded-[8px] border border-[var(--op-divider)]">
                <table className="w-full text-left text-[12.5px]">
                  <thead>
                    <tr className="border-b border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 text-[11px] uppercase tracking-wider text-[var(--op-muted)]">
                      <th className="px-3 py-2 font-medium">Quelle</th>
                      <th className="px-3 py-2 text-right font-medium">Buchungen</th>
                      <th className="px-3 py-2 text-right font-medium">Zeitraum</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--op-divider)]/60">
                    {mig.sourceCoverage.map((sc) => (
                      <tr key={sc.sourceType}>
                        <td className="px-3 py-2 font-medium">{sc.sourceType}</td>
                        <td className="px-3 py-2 text-right font-semibold tabular-nums">{sc.eventCount}</td>
                        <td className="px-3 py-2 text-right text-[12px] text-[var(--op-muted)] tabular-nums whitespace-nowrap">
                          {sc.earliestDate ? formatDateAT(sc.earliestDate) : '—'} – {sc.latestDate ? formatDateAT(sc.latestDate) : '—'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        </div>
      </Panel>
    </motion.div>
  );
}
