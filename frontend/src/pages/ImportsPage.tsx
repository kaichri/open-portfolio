import { useState } from 'react';
import { CheckCircle2, FileUp, ShieldCheck } from 'lucide-react';
import { SYNTHETIC_IMPORT_PREVIEW, type PortfolioScope } from '@/data/syntheticPortfolio';
import { formatDateAT, formatEUR } from '@/lib/format';
import { Panel, PanelHeader, StatusBadge } from '@/components/ui/primitives';

export function ImportsPage({ scope }: { scope: PortfolioScope }) {
  const [resolutions, setResolutions] = useState<Record<string, 'SKIP_AS_DUPLICATE' | 'IMPORT_AS_DISTINCT' | ''>>({
    'imp-3': '',
  });
  const [committed, setCommitted] = useState(false);

  const unresolvedConflicts = SYNTHETIC_IMPORT_PREVIEW.filter(
    (it) => it.status === 'CONFLICT_REVIEW' && !resolutions[it.id],
  );
  const canCommit = unresolvedConflicts.length === 0 && !committed;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Importvorschau &amp; Dublettenprüfung</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            Zweistufiger Importvertrag (Vorschau → atomare Übernahme mit Idempotency-Key) · Aktiver Kontext: {scope === 'all' ? 'Flatex AT (Vorauswahl)' : scope}
          </p>
        </div>
        <StatusBadge variant="accent">M2a Vorschau · Backend-Anbindung in M2c</StatusBadge>
      </div>

      {/* Dropzone preview */}
      <Panel className="p-4 sm:p-5">
        <div className="flex flex-col items-center justify-center rounded-[8px] border border-dashed border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/40 px-4 py-6 text-center">
          <FileUp className="h-7 w-7 text-[var(--op-accent)]" aria-hidden="true" />
          <p className="mt-2 text-[14px] font-semibold">Flatex-AT-PDF oder historischen Export lokal prüfen</p>
          <p className="mt-1 max-w-xl text-[12.5px] text-[var(--op-muted)]">
            Dateien werden lokal per On-Demand <code>pdftotext -layout</code> extrahiert. Das tatsächliche Parqet-Exportformat ist noch nicht verifiziert (IN-02) und wird vor Nachweis abgewiesen.
          </p>
        </div>
      </Panel>

      {/* Batch Review Table */}
      <Panel>
        <PanelHeader
          title="Prüf-Batch · Synthetische Referenzdateien"
          subtitle="1 bereit · 1 exakte Dublette · 1 Überlappungskonflikt · 1 unbekanntes Layout"
          action={
            <button
              type="button"
              disabled={!canCommit}
              onClick={() => setCommitted(true)}
              className="inline-flex min-h-[40px] items-center gap-1.5 rounded-[6px] bg-[var(--op-accent)] px-4 text-[13px] font-medium text-white transition-opacity disabled:cursor-not-allowed disabled:opacity-45"
            >
              <ShieldCheck className="h-4 w-4" aria-hidden="true" />
              {committed ? 'Atomar übernommen' : 'Atomar übernehmen'}
            </button>
          }
        />

        {committed && (
          <div className="mx-4 mt-3 flex items-center gap-2 rounded-[6px] bg-[var(--op-positive-soft)] px-3 py-2 text-[13px] text-[var(--op-positive)]">
            <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
            <span>
              Vorschau-Commit bestätigt (Idempotency-Key geschützt): 1 neue Buchung übernommen, Dubletten und unbekannte Formate sauber übersprungen.
            </span>
          </div>
        )}

        <div className="divide-y divide-[var(--op-divider)]/60">
          {SYNTHETIC_IMPORT_PREVIEW.map((item) => (
            <div key={item.id} className="flex flex-col gap-2.5 p-4 sm:flex-row sm:items-start sm:justify-between">
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <StatusBadge
                    showIcon
                    variant={
                      item.status === 'READY'
                        ? 'positive'
                        : item.status === 'DUPLICATE_EXACT'
                          ? 'neutral'
                          : item.status === 'CONFLICT_REVIEW'
                            ? 'warning'
                            : 'negative'
                    }
                  >
                    {item.status === 'READY'
                      ? 'Bereit'
                      : item.status === 'DUPLICATE_EXACT'
                        ? 'Exakte Dublette'
                        : item.status === 'CONFLICT_REVIEW'
                          ? 'Konflikt prüfen'
                          : 'Format unbekannt'}
                  </StatusBadge>
                  <span className="font-mono-data text-[12.5px] font-medium">{item.filename}</span>
                  {item.reasonCode && <span className="font-mono-data text-[11px] text-[var(--op-muted)]">{item.reasonCode}</span>}
                </div>
                {item.instrument && (
                  <div className="text-[13px] font-medium">
                    {item.eventType} · {item.instrument} · {item.tradeDate ? formatDateAT(item.tradeDate) : ''}
                  </div>
                )}
                <p className="text-[12.5px] text-[var(--op-muted)]">{item.reasonText}</p>
              </div>

              <div className="flex flex-col items-start gap-2 sm:items-end shrink-0">
                {item.netCashEUR !== undefined && (
                  <span className="text-[14px] font-semibold tabular-nums">{formatEUR(item.netCashEUR, { signed: true })}</span>
                )}
                {item.status === 'CONFLICT_REVIEW' && (
                  <select
                    aria-label={`Konfliktentscheidung für ${item.filename}`}
                    disabled={committed}
                    value={resolutions[item.id] ?? ''}
                    onChange={(e) =>
                      setResolutions((prev) => ({
                        ...prev,
                        [item.id]: e.target.value as 'SKIP_AS_DUPLICATE' | 'IMPORT_AS_DISTINCT' | '',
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
          ))}
        </div>
      </Panel>
    </div>
  );
}
