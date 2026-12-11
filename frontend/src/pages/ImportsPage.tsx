import { useRef, useState } from 'react';
import { CheckCircle2, FileUp, ShieldCheck } from 'lucide-react';
import {
  dec,
  useAccounts,
  useCommitImportBatch,
  useImportBatches,
  useUploadImportBatch,
  type ImportBatchDTO,
  type PortfolioScope,
} from '@/lib/api';
import { formatDateAT, formatEUR } from '@/lib/format';
import { Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';

export function ImportsPage({ scope }: { scope: PortfolioScope }) {
  const batchesQ = useImportBatches();
  const accountsQ = useAccounts();
  const commitMut = useCommitImportBatch();
  const uploadMut = useUploadImportBatch();

  const [resolutions, setResolutions] = useState<Record<string, Record<string, string>>>({});
  const [sourceType, setSourceType] = useState<'FLATEX_PDF' | 'PARQET_HISTORICAL_SYNTHETIC'>('FLATEX_PDF');
  const [commitBanner, setCommitBanner] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  if (batchesQ.isError) {
    return <QueryErrorPanel title="Importläufe konnten nicht geladen werden" error={batchesQ.error} onRetry={() => void batchesQ.refetch()} />;
  }
  if (batchesQ.isPending) {
    return <Skeleton className="h-[420px]" />;
  }

  const batches = batchesQ.data?.items ?? [];
  const flatexDepot = accountsQ.data?.items.find((a) => a.provider === 'FLATEX' && a.accountType === 'DEPOT');
  const flatexCash = accountsQ.data?.items.find((a) => a.provider === 'FLATEX' && a.accountType === 'CASH');

  const handleFilesSelected = async (files: FileList | null) => {
    if (!files || files.length === 0 || !flatexDepot) return;
    setCommitBanner(null);
    await uploadMut.mutateAsync({
      sourceType,
      targetAccountId: flatexDepot.id,
      cashAccountId: flatexCash?.id ?? flatexDepot.id,
      files: Array.from(files),
    });
    if (fileInputRef.current) fileInputRef.current.value = '';
  };

  const handleCommit = async (batch: ImportBatchDTO) => {
    setCommitBanner(null);
    const batchRes = resolutions[batch.id] ?? {};
    const idemKey = `ui-commit-${batch.id}-v${batch.version}`;
    const result = await commitMut.mutateAsync({
      batchId: batch.id,
      expectedVersion: batch.version,
      resolutions: batchRes,
      idempotencyKey: idemKey,
    });
    setCommitBanner(
      `Batch ${result.batchId.slice(0, 8)} atomar übernommen: ${result.committedEventIds.length} neue Buchung(en), ${result.skippedItemIds.length} übersprungen (Idempotency-Key geschützt).`,
    );
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Importvorschau &amp; Dublettenprüfung</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            Zweistufiger Importvertrag (lokales Parsing → Vorschau → atomarer SQLite-Commit mit Idempotency-Key) · Kontext: {scope === 'all' ? 'Flatex AT' : scope}
          </p>
        </div>
        <StatusBadge variant="accent">Live Go-Import-Pipeline</StatusBadge>
      </div>

      {/* Real Multipart Upload Panel */}
      <Panel className="p-4 sm:p-5">
        <div className="flex flex-col items-center justify-center rounded-[8px] border border-dashed border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/40 px-4 py-5 text-center">
          <FileUp className="h-7 w-7 text-[var(--op-accent)]" aria-hidden="true" />
          <p className="mt-2 text-[14px] font-semibold">Flatex-AT-PDF oder historischen Export lokal prüfen</p>
          <p className="mt-1 max-w-xl text-[12.5px] text-[var(--op-muted)]">
            Dateien werden lokal per On-Demand <code>pdftotext -layout</code> extrahiert. Das tatsächliche Parqet-Exportformat ist noch nicht verifiziert (IN-02) und wird vor Nachweis abgewiesen.
          </p>
          <div className="mt-3 flex flex-wrap items-center justify-center gap-2">
            <select
              aria-label="Importquelle wählen"
              value={sourceType}
              onChange={(e) => setSourceType(e.target.value as 'FLATEX_PDF' | 'PARQET_HISTORICAL_SYNTHETIC')}
              className="h-[38px] leading-[36px] rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px]"
            >
              <option value="FLATEX_PDF">Flatex AT PDF (flatex-at-synthetic-v1)</option>
              <option value="PARQET_HISTORICAL_SYNTHETIC">Parqet Beispiel-CSV (unverifiziert)</option>
            </select>
            <input
              ref={fileInputRef}
              type="file"
              multiple
              accept=".pdf,.csv"
              aria-label="Importdateien auswählen"
              onChange={(e) => void handleFilesSelected(e.target.files)}
              className="hidden"
            />
            <button
              type="button"
              disabled={!flatexDepot || uploadMut.isPending}
              onClick={() => fileInputRef.current?.click()}
              className="inline-flex min-h-[38px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-4 text-[13px] font-medium hover:bg-[var(--op-surface-subtle)] disabled:opacity-50"
            >
              {uploadMut.isPending ? 'Wird geprüft…' : 'Dateien für Vorschau laden'}
            </button>
          </div>
          {uploadMut.isError && (
            <p className="mt-2 text-[12.5px] text-[var(--op-negative)]">{(uploadMut.error as Error).message}</p>
          )}
        </div>
      </Panel>

      {commitBanner && (
        <div role="status" className="flex items-center gap-2 rounded-[6px] bg-[var(--op-positive-soft)] px-3 py-2.5 text-[13px] text-[var(--op-positive)]">
          <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{commitBanner}</span>
        </div>
      )}
      {commitMut.isError && (
        <div role="alert" className="rounded-[6px] bg-[var(--op-negative-soft)] px-3 py-2.5 text-[13px] text-[var(--op-negative)]">
          Commit fehlgeschlagen: {(commitMut.error as Error).message}
        </div>
      )}

      {/* Real SQLite Import Batches */}
      <div className="space-y-4">
        {batches.map((batch) => {
          const batchRes = resolutions[batch.id] ?? {};
          const unresolvedConflicts = batch.items.filter(
            (it) => it.status === 'CONFLICT_REVIEW' && !batchRes[it.id],
          );
          const isCommitted = batch.status === 'COMMITTED';
          const canCommit = !isCommitted && unresolvedConflicts.length === 0 && !commitMut.isPending;

          return (
            <Panel key={batch.id}>
              <PanelHeader
                title={`Import-Batch · ${batch.sourceType === 'FLATEX_PDF' ? 'Flatex PDF' : 'Historischer Export (Beispiel)'}`}
                subtitle={`${batch.totals.readyCount} bereit · ${batch.totals.duplicateCount} Dublette(n) · ${batch.totals.conflictCount} Konflikt(e) · ${batch.totals.errorCount} Fehler · Status ${batch.status} (v${batch.version})`}
                action={
                  <button
                    type="button"
                    disabled={!canCommit}
                    onClick={() => void handleCommit(batch)}
                    className="inline-flex min-h-[40px] items-center gap-1.5 rounded-[6px] bg-[var(--op-accent)] px-4 text-[13px] font-medium text-white transition-opacity disabled:cursor-not-allowed disabled:opacity-45"
                  >
                    <ShieldCheck className="h-4 w-4" aria-hidden="true" />
                    {isCommitted ? 'Atomar übernommen' : 'Atomar übernehmen'}
                  </button>
                }
              />

              <div className="divide-y divide-[var(--op-divider)]/60">
                {batch.items.map((item) => {
                  const doc = batch.documents.find((d) => d.id === item.documentId);
                  return (
                    <div key={item.id} className="flex flex-col gap-2.5 p-4 sm:flex-row sm:items-start sm:justify-between">
                      <div className="min-w-0 space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <StatusBadge
                            showIcon
                            variant={
                              item.status === 'READY' || item.status === 'COMMITTED'
                                ? 'positive'
                                : item.status === 'DUPLICATE_EXACT' || item.status === 'SKIPPED'
                                  ? 'neutral'
                                  : item.status === 'CONFLICT_REVIEW'
                                    ? 'warning'
                                    : 'negative'
                            }
                          >
                            {item.status === 'READY'
                              ? 'Bereit'
                              : item.status === 'COMMITTED'
                                ? 'Gebucht'
                                : item.status === 'DUPLICATE_EXACT'
                                  ? 'Exakte Dublette'
                                  : item.status === 'SKIPPED'
                                    ? 'Übersprungen'
                                    : item.status === 'CONFLICT_REVIEW'
                                      ? 'Konflikt prüfen'
                                      : 'Format unbekannt'}
                          </StatusBadge>
                          <span className="font-mono-data text-[12.5px] font-medium">{item.preview?.sourceLocation ?? doc?.filename}</span>
                          {item.reasonCode && <span className="font-mono-data text-[11px] text-[var(--op-muted)]">{item.reasonCode}</span>}
                        </div>
                        {item.preview?.instrumentName && (
                          <div className="text-[13px] font-medium">
                            {item.preview.eventType} · {item.preview.instrumentName}
                            {item.preview.tradeDate ? ` · ${formatDateAT(item.preview.tradeDate)}` : ''}
                          </div>
                        )}
                        {item.reasonMessage && <p className="text-[12.5px] text-[var(--op-muted)]">{item.reasonMessage}</p>}
                      </div>

                      <div className="flex flex-col items-start gap-2 sm:items-end shrink-0">
                        {item.preview?.netCashEur && (
                          <span className="text-[14px] font-semibold tabular-nums">
                            {formatEUR(dec(item.preview.netCashEur), { signed: true })}
                          </span>
                        )}
                        {item.status === 'CONFLICT_REVIEW' && !isCommitted && (
                          <select
                            aria-label={`Konfliktentscheidung für ${item.preview?.sourceLocation ?? item.id}`}
                            value={batchRes[item.id] ?? ''}
                            onChange={(e) =>
                              setResolutions((prev) => ({
                                ...prev,
                                [batch.id]: {
                                  ...(prev[batch.id] ?? {}),
                                  [item.id]: e.target.value,
                                },
                              }))
                            }
                            className="h-[38px] rounded-[6px] border border-[var(--op-warning)] bg-[var(--op-bg)] px-2.5 py-0 text-[12.5px]"
                          >
                            <option value="">Entscheidung wählen…</option>
                            <option value="SKIP_AS_DUPLICATE">Als Dublette überspringen</option>
                            <option value="IMPORT_AS_DISTINCT">Getrennt übernehmen</option>
                          </select>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            </Panel>
          );
        })}
      </div>
    </div>
  );
}
