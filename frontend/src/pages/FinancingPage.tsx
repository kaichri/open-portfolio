import { useEffect, useMemo, useState } from 'react';
import { motion } from 'motion/react';
import type { EChartsCoreOption } from 'echarts/core';
import {
  AlertTriangle,
  ArrowRightLeft,
  BookmarkPlus,
  CheckCircle2,
  Info,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Sliders,
  Table as TableIcon,
  Trash2,
} from 'lucide-react';
import {
  ApiProblemError,
  apiFetch,
  dec,
  useCreditCollateral,
  useCreditFacilities,
  useCreditHistory,
  useCreditRisk,
  useDeleteStressScenario,
  useRunStressTest,
  useSaveStressScenario,
  useSimulateTrade,
  useStressScenarios,
  type PortfolioScope,
  type SavedStressScenarioDTO,
  type StressRequestDTO,
  type StressResponseDTO,
} from '@/lib/api';
import { computeRangeStart, useValuationDate } from '@/lib/valuationDate';
import { useTheme } from '@/lib/theme';
import { formatDateAT, formatEUR, formatPercent, formatQuantity } from '@/lib/format';
import { cn } from '@/lib/utils';
import { EChartBox } from '@/components/charts/EChartBox';
import { AnimatedValue, Panel, PanelHeader, QueryErrorPanel, Skeleton, StatusBadge } from '@/components/ui/primitives';

function riskBadge(status: string, availableEur: string) {
  const av = dec(availableEur) ?? 0;
  if (status === 'SHORTFALL' || av < 0) {
    return <StatusBadge variant="negative">Unterdeckung</StatusBadge>;
  }
  if (av === 0) {
    return <StatusBadge variant="warning">Grenzwert (0,00 €)</StatusBadge>;
  }
  if (status === 'CRITICAL') {
    return <StatusBadge variant="warning">Kritisch</StatusBadge>;
  }
  if (status === 'WARNING') {
    return <StatusBadge variant="warning">Erhöht</StatusBadge>;
  }
  return <StatusBadge variant="positive">Sicher</StatusBadge>;
}

function limitingLabel(factor: string): string {
  switch (factor) {
    case 'CONTRACT_LIMIT_BOUND':
      return 'Kreditlinien-begrenzt';
    case 'COLLATERAL_BOUND':
      return 'Beleihungswert-begrenzt';
    default:
      return 'Gleichstand Rahmen/Limit';
  }
}

export function FinancingPage({
  scope: _scope,
  facilityId,
  onFacilityChange,
}: {
  scope: PortfolioScope;
  facilityId?: string;
  onFacilityChange?: (id?: string) => void;
}) {
  const { resolved } = useTheme();
  const { asOf, ready } = useValuationDate();
  const isDark = resolved === 'dark';

  const facilitiesQ = useCreditFacilities(ready);
  const flatexFacilities = useMemo(
    () => (facilitiesQ.data?.items ?? []).filter((f) => f.provider === 'FLATEX'),
    [facilitiesQ.data],
  );
  const needsFacilitySelection = flatexFacilities.length > 1 && !facilityId;
  const canLoadFacility = ready && !needsFacilitySelection;

  const historyFrom = useMemo(() => computeRangeStart(asOf, '1J'), [asOf]);
  const riskQ = useCreditRisk(asOf, canLoadFacility, facilityId);
  const colQ = useCreditCollateral(asOf, canLoadFacility, facilityId);
  const histQ = useCreditHistory(historyFrom, asOf, canLoadFacility, facilityId);
  const scenQ = useStressScenarios();
  const saveScenMut = useSaveStressScenario();
  const delScenMut = useDeleteStressScenario();
  const tradeMut = useSimulateTrade();

  // Interactive stress parameters (all calculations happen strictly in the deterministic Go backend!)
  const [globalDrop, setGlobalDrop] = useState(0);
  const [useClassDrops, setUseClassDrops] = useState(false);
  const [equityDrop, setEquityDrop] = useState(0);
  const [etfDrop, setEtfDrop] = useState(0);
  const [etcDrop, setEtcDrop] = useState(0);
  const [lendingReduction, setLendingReduction] = useState(0);
  const [creditDelta, setCreditDelta] = useState(0);
  const [rateDelta, setRateDelta] = useState(0);
  const [instDrops, setInstDrops] = useState<Record<string, string>>({});
  const [instFactors, setInstFactors] = useState<Record<string, string>>({});
  const [activePresetName, setActivePresetName] = useState<string>('Basis');

  // Save custom scenario form
  const [saveName, setSaveName] = useState('');
  const [saveBanner, setSaveBanner] = useState<string | null>(null);

  // Side-by-side scenario comparison results (evaluated deterministically via backend POST /api/v1/credit/stress)
  const [comparisonResults, setComparisonResults] = useState<Record<string, StressResponseDTO>>({});

  // History chart table alternative toggle
  const [showHistTable, setShowHistTable] = useState(false);

  // Trade simulator form state
  const [tradeSide, setTradeSide] = useState<'BUY' | 'SELL'>('BUY');
  const [tradeInstId, setTradeInstId] = useState('');
  const [tradeGross, setTradeGross] = useState('10000.00');
  const [tradeFee, setTradeFee] = useState('5.90');
  const [tradeFunding, setTradeFunding] = useState<'CREDIT' | 'CASH'>('CREDIT');

  const effectiveFacilityId = facilityId || riskQ.data?.facilityId || undefined;

  const stressReq: StressRequestDTO = useMemo(() => {
    const req: StressRequestDTO = {
      facilityId: effectiveFacilityId,
      asOf,
      scenarioName: activePresetName,
      globalDropPct: globalDrop.toFixed(2),
      globalLendingReductionPct: lendingReduction.toFixed(2),
      creditDeltaEur: creditDelta.toFixed(2),
      interestRateDeltaPct: rateDelta.toFixed(2),
    };
    if (useClassDrops) {
      req.assetClassDrops = {
        EQUITY: equityDrop.toFixed(2),
        ETF: etfDrop.toFixed(2),
        ETC: etcDrop.toFixed(2),
      };
    }
    const cleanInstDrops: Record<string, string> = {};
    for (const [k, v] of Object.entries(instDrops)) {
      if (v.trim() !== '') cleanInstDrops[k] = v.trim();
    }
    if (Object.keys(cleanInstDrops).length > 0) req.instrumentDrops = cleanInstDrops;

    const cleanInstFactors: Record<string, string> = {};
    for (const [k, v] of Object.entries(instFactors)) {
      if (v.trim() !== '') cleanInstFactors[k] = v.trim();
    }
    if (Object.keys(cleanInstFactors).length > 0) req.instrumentLendingFactorsPct = cleanInstFactors;
    return req;
  }, [effectiveFacilityId, asOf, activePresetName, globalDrop, useClassDrops, equityDrop, etfDrop, etcDrop, lendingReduction, creditDelta, rateDelta, instDrops, instFactors]);

  const stressQ = useRunStressTest(stressReq, !!riskQ.data);

  // Default trade instrument selection once collateral positions load (and reset if switching facility)
  useEffect(() => {
    const eligible = colQ.data?.eligiblePositions ?? [];
    if (eligible.length === 0) {
      if (tradeInstId) setTradeInstId('');
      return;
    }
    if (!tradeInstId || !eligible.some((p) => p.instrumentId === tradeInstId)) {
      setTradeInstId(eligible[0].instrumentId);
    }
  }, [tradeInstId, colQ.data]);

  // Evaluate saved scenarios side-by-side via backend read-only stress endpoint
  const scenarios = scenQ.data?.items ?? [];
  useEffect(() => {
    if (!scenarios.length || !ready || !riskQ.data) return;
    let cancelled = false;
    void (async () => {
      const entries = await Promise.all(
        scenarios.map(async (sc) => {
          try {
            const res = await apiFetch<StressResponseDTO>('/api/v1/credit/stress', {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ ...sc.config, facilityId: effectiveFacilityId, asOf, scenarioName: sc.name }),
            });
            return [sc.id, res] as const;
          } catch {
            return null;
          }
        }),
      );
      if (cancelled) return;
      const next: Record<string, StressResponseDTO> = {};
      for (const e of entries) {
        if (e) next[e[0]] = e[1];
      }
      setComparisonResults(next);
    })();
    return () => {
      cancelled = true;
    };
  }, [scenarios, effectiveFacilityId, asOf, ready, riskQ.data]);

  const applyScenarioConfig = (name: string, cfg: StressRequestDTO) => {
    setActivePresetName(name);
    setGlobalDrop(Number(cfg.globalDropPct ?? 0));
    if (cfg.assetClassDrops && Object.keys(cfg.assetClassDrops).length > 0) {
      setUseClassDrops(true);
      setEquityDrop(Number(cfg.assetClassDrops.EQUITY ?? cfg.globalDropPct ?? 0));
      setEtfDrop(Number(cfg.assetClassDrops.ETF ?? cfg.globalDropPct ?? 0));
      setEtcDrop(Number(cfg.assetClassDrops.ETC ?? cfg.globalDropPct ?? 0));
    } else {
      setUseClassDrops(false);
      setEquityDrop(0);
      setEtfDrop(0);
      setEtcDrop(0);
    }
    setLendingReduction(Number(cfg.globalLendingReductionPct ?? 0));
    setCreditDelta(Number(cfg.creditDeltaEur ?? 0));
    setRateDelta(Number(cfg.interestRateDeltaPct ?? 0));
    setInstDrops(cfg.instrumentDrops ?? {});
    setInstFactors(cfg.instrumentLendingFactorsPct ?? {});
  };

  const resetStress = () => {
    applyScenarioConfig('Basis', {});
  };

  const handleSaveScenario = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!saveName.trim()) return;
    setSaveBanner(null);
    await saveScenMut.mutateAsync({
      name: saveName.trim(),
      description: `Benutzerdefiniertes Stressszenario (${globalDrop} % Schock, −${lendingReduction} pp Beleihung)`,
      config: stressReq,
    });
    setSaveBanner(`Szenario „${saveName.trim()}“ gespeichert und in den Szenariovergleich aufgenommen.`);
    setSaveName('');
  };

  const handleRunTrade = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!tradeInstId) return;
    await tradeMut.mutateAsync({
      facilityId: effectiveFacilityId,
      asOf,
      side: tradeSide,
      instrumentId: tradeInstId,
      grossAmountEur: tradeGross,
      feeEur: tradeFee,
      fundingSource: tradeFunding,
    });
  };

  const historyChartOption: EChartsCoreOption | null = useMemo(() => {
    const series = histQ.data?.series ?? [];
    if (!series.length) return null;
    const axisLabelColor = isDark ? '#98A8BD' : '#586B82';
    const splitLineColor = isDark ? '#243144' : '#DCE4EE';

    return {
      backgroundColor: 'transparent',
      animationDuration: 360,
      tooltip: {
        trigger: 'axis',
        backgroundColor: isDark ? '#151E2B' : '#FFFFFF',
        borderColor: splitLineColor,
        textStyle: { color: isDark ? '#E9EFF7' : '#172334', fontSize: 12 },
      },
      legend: {
        bottom: 0,
        textStyle: { color: axisLabelColor, fontSize: 11.5 },
      },
      grid: { left: 16, right: 16, top: 18, bottom: 38, containLabel: true },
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
          formatter: (v: number) => `${(v / 1000).toFixed(0)}k €`,
        },
      },
      series: [
        {
          name: 'Beleihungswert',
          type: 'line',
          smooth: 0.15,
          data: series.map((p) => dec(p.totalCollateralValueEur)),
          lineStyle: { width: 2.2, color: '#3B82F6' },
          itemStyle: { color: '#3B82F6' },
          areaStyle: { color: isDark ? 'rgba(59,130,246,0.12)' : 'rgba(59,130,246,0.08)' },
        },
        {
          name: 'Effektiver Rahmen',
          type: 'line',
          smooth: 0.15,
          data: series.map((p) => dec(p.effectiveCreditLineEur)),
          lineStyle: { width: 1.8, type: 'dashed', color: '#10B981' },
          itemStyle: { color: '#10B981' },
        },
        {
          name: 'Kreditsaldo',
          type: 'line',
          step: 'end',
          data: series.map((p) => dec(p.bookedCreditEur)),
          lineStyle: { width: 2.2, color: '#F59E0B' },
          itemStyle: { color: '#F59E0B' },
        },
        {
          name: 'Verfügbarer Puffer',
          type: 'line',
          smooth: 0.15,
          data: series.map((p) => dec(p.availableCreditEur)),
          lineStyle: { width: 2, color: '#8B5CF6' },
          itemStyle: { color: '#8B5CF6' },
        },
      ],
    };
  }, [histQ.data, isDark]);

  const isAmbiguousError =
    needsFacilitySelection ||
    (riskQ.isError &&
      riskQ.error instanceof ApiProblemError &&
      (riskQ.error.status === 409 || riskQ.error.code === 'AMBIGUOUS_CREDIT_FACILITY')) ||
    (colQ.isError &&
      colQ.error instanceof ApiProblemError &&
      (colQ.error.status === 409 || colQ.error.code === 'AMBIGUOUS_CREDIT_FACILITY'));

  if (isAmbiguousError) {
    return (
      <Panel className="p-6">
        <div className="flex items-start gap-3">
          <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0 text-[var(--op-warning)]" aria-hidden="true" />
          <div className="w-full space-y-3">
            <div className="space-y-1">
              <h1 className="text-[18px] font-bold">Kreditfazilität eindeutig auswählen</h1>
              <p className="text-[13px] text-[var(--op-muted)]">
                Es sind mehrere Flatex-Kreditfazilitäten konfiguriert ({flatexFacilities.length || 'mehrere'}). Um keine Fazilitäten zu vermischen oder irreführende Gesamtwerte anzuzeigen, wählen Sie bitte eine Fazilität für Risk Center, Beleihungswerte und Stresssimulation aus.
              </p>
            </div>
            {flatexFacilities.length > 0 && (
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                {flatexFacilities.map((f) => (
                  <button
                    key={f.id}
                    type="button"
                    onClick={() => onFacilityChange?.(f.id)}
                    className="flex flex-col items-start rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)] p-3.5 text-left transition-colors hover:border-[var(--op-accent)] hover:bg-[var(--op-accent-soft)]/30"
                  >
                    <span className="text-[14px] font-semibold text-[var(--op-text)]">{f.name}</span>
                    <span className="mt-1 text-[12px] text-[var(--op-muted)] tabular-nums">
                      Kreditlimit: {formatEUR(dec(f.creditLimit))} · {f.collateralAccountIds.length} Sicherheitenkonto/-konten
                    </span>
                  </button>
                ))}
              </div>
            )}
          </div>
        </div>
      </Panel>
    );
  }

  if (riskQ.isError) {
    if (riskQ.error instanceof ApiProblemError && riskQ.error.status === 404) {
      if (facilityId && flatexFacilities.length > 0) {
        return (
          <Panel className="p-6">
            <div className="flex items-start gap-3">
              <Info className="mt-0.5 h-5 w-5 shrink-0 text-[var(--op-accent)]" aria-hidden="true" />
              <div className="space-y-2.5">
                <h1 className="text-[18px] font-bold">Ausgewählte Kreditfazilität nicht gefunden</h1>
                <p className="text-[13px] text-[var(--op-muted)]">
                  Die angegebene Fazilitäts-ID ist nicht mehr vorhanden. Wählen Sie eine der verfügbaren Flatex-Kreditfazilitäten aus.
                </p>
                <div className="flex flex-wrap gap-2">
                  {flatexFacilities.map((f) => (
                    <button
                      key={f.id}
                      type="button"
                      onClick={() => onFacilityChange?.(f.id)}
                      className="rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)] px-3 py-1.5 text-[12.5px] font-medium hover:border-[var(--op-accent)]"
                    >
                      {f.name}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </Panel>
        );
      }
      return (
        <Panel className="p-6">
          <div className="flex items-start gap-3">
            <Info className="mt-0.5 h-5 w-5 shrink-0 text-[var(--op-accent)]" aria-hidden="true" />
            <div className="space-y-1.5">
              <h1 className="text-[18px] font-bold">Noch keine Kreditfazilität konfiguriert</h1>
              <p className="text-[13px] text-[var(--op-muted)]">
                In dieser Datenbank wurde noch kein Flatex-Wertpapierkredit angelegt. Sobald eine Kreditfazilität samt qualifizierter Flatex-Konten und Beleihungsfaktoren erfasst ist, berechnet das Risk Center Kreditrahmen, Puffer und Stressszenarien deterministisch im Backend.
              </p>
              <p className="text-[12px] text-[var(--op-muted)]">
                Hinweis (IN-04): Es werden niemals stillschweigend Standard-Beleihungssätze oder Coinbase-Bestände als Sicherheit angesetzt.
              </p>
            </div>
          </div>
        </Panel>
      );
    }
    return (
      <QueryErrorPanel
        title="Kredit- und Risikomodell konnte nicht geladen werden"
        error={riskQ.error}
        onRetry={() => void riskQ.refetch()}
      />
    );
  }
  if (colQ.isError) {
    return (
      <QueryErrorPanel
        title="Sicherheiten konnten nicht geladen werden"
        error={colQ.error}
        onRetry={() => void colQ.refetch()}
      />
    );
  }
  if (riskQ.isPending || colQ.isPending || !riskQ.data || !colQ.data) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-[110px]" />
        <Skeleton className="h-[340px]" />
        <Skeleton className="h-[260px]" />
      </div>
    );
  }

  const risk = riskQ.data;
  const col = colQ.data;
  const cm = risk.calculatedModel;
  const br = risk.brokerReported;
  const ic = risk.interestAndCosts;
  const stRes = stressQ.data;
  const st = stRes?.stressed;
  const stressedPosMap = new Map((stRes?.positions ?? []).map((p) => [p.instrumentId, p]));

  const utilNum = Math.min(100, Math.max(0, dec(cm.creditUtilizationPct) ?? 0));
  const stressedAvailNum = dec(st?.availableCreditEur ?? cm.availableCreditEur) ?? 0;
  const stressedShortfallNum = dec(st?.shortfallEur ?? '0.00') ?? 0;
  const stressedColNum = dec(st?.totalCollateralValueEur ?? cm.totalCollateralValueEur) ?? 0;
  const stressedUtilNum = dec(st?.creditUtilizationPct ?? cm.creditUtilizationPct) ?? 0;
  const stressedAnnIntNum = dec(st?.projectedAnnualInterestEur ?? ic.projectedAnnualInterestEur) ?? 0;

  return (
    <motion.div
      initial={{ opacity: 0, y: 6 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: 0.2 }}
      className="space-y-5"
    >
      {/* Header */}
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[22px] font-bold tracking-[-0.02em]">Finanzierung &amp; Risk Center</h1>
          <p className="text-[13px] text-[var(--op-muted)]">
            Deterministisches Flatex-Beleihungsmodell · Historisierte Beleihungsfaktoren · Rein lesende Stress- &amp; Tradesimulation
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {flatexFacilities.length > 1 && onFacilityChange && (
            <div className="flex items-center gap-1.5">
              <label htmlFor="financing-facility-select" className="text-[12px] font-medium text-[var(--op-muted)]">
                Fazilität:
              </label>
              <select
                id="financing-facility-select"
                aria-label="Kreditfazilität wechseln"
                value={effectiveFacilityId ?? ''}
                onChange={(e) => onFacilityChange(e.target.value || undefined)}
                className="rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-2.5 py-1 text-[12.5px] font-medium text-[var(--op-text)]"
              >
                {flatexFacilities.map((f) => (
                  <option key={f.id} value={f.id}>
                    {f.name} ({formatEUR(dec(f.creditLimit))})
                  </option>
                ))}
              </select>
            </div>
          )}
          <StatusBadge variant="accent">Server-Berechnung (apd/v3)</StatusBadge>
          <StatusBadge variant="positive">0,00 € Coinbase-Sicherheit</StatusBadge>
          {risk.unconfirmedRuleNotices.length > 0 && (
            <StatusBadge variant="warning">IN-04 · Modellregeln unbestätigt</StatusBadge>
          )}
        </div>
      </div>

      {/* Transparency banner for unconfirmed contract rules & missing data */}
      {(risk.unconfirmedRuleNotices.length > 0 || risk.missingQuoteCount > 0 || risk.missingFactorCount > 0) && (
        <div className="rounded-[10px] border border-[var(--op-warning)]/35 bg-[var(--op-warning-soft)] p-3.5 text-[12.5px]">
          <div className="flex items-center gap-2 font-semibold text-[var(--op-warning)]">
            <Info className="h-4 w-4 shrink-0" aria-hidden="true" />
            <span>Transparenzhinweis · Modellgrenzen &amp; unbestätigte Vertragsregeln (IN-04)</span>
          </div>
          <ul className="mt-1.5 list-disc space-y-0.5 pl-5 text-[var(--op-text)]">
            {risk.unconfirmedRuleNotices.map((n, idx) => (
              <li key={idx}>{n}</li>
            ))}
            {risk.missingQuoteCount > 0 && (
              <li>
                {risk.missingQuoteCount} Flatex-Position(en) ohne aktuellen Kurs werden konservativ mit <strong>0,00 €</strong> Beleihungswert angesetzt.
              </li>
            )}
            {risk.missingFactorCount > 0 && (
              <li>
                {risk.missingFactorCount} Flatex-Position(en) ohne konfigurierten Beleihungsfaktor werden konservativ mit <strong>0,00 €</strong> angesetzt.
              </li>
            )}
          </ul>
        </div>
      )}

      {/* Top KPI Strip */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <Panel className="p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-medium text-[var(--op-muted)]">Verfügbarer Kreditrahmen</span>
            {riskBadge(cm.riskStatus, cm.availableCreditEur)}
          </div>
          <div className="mt-1 text-[23px] font-bold tracking-[-0.02em] text-[var(--op-positive)] tabular-nums">
            {formatEUR(dec(cm.availableCreditEur))}
          </div>
          <div className="mt-1.5 flex items-center justify-between gap-2 text-[11px] text-[var(--op-muted)]">
            <span className="truncate">{limitingLabel(cm.limitingFactor)}</span>
            <span className="whitespace-nowrap tabular-nums">Eff. {formatEUR(dec(cm.effectiveCreditLineEur))}</span>
          </div>
          <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-[var(--op-surface-subtle)]">
            <div
              className={cn(
                'h-full rounded-full transition-all duration-300',
                utilNum >= 85 ? 'bg-[var(--op-negative)]' : utilNum >= 65 ? 'bg-[var(--op-warning)]' : 'bg-[var(--op-positive)]',
              )}
              style={{ width: `${utilNum}%` }}
            />
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Sicherheitspuffer &amp; krit. Rückgang</div>
          <div className="mt-1 flex items-baseline gap-2">
            <span className="text-[23px] font-bold tracking-[-0.02em] tabular-nums">
              {cm.criticalDropPct ? `−${formatPercent(dec(cm.criticalDropPct))}` : '—'}
            </span>
            <span className="text-[12px] text-[var(--op-muted)]">bis Unterdeckung</span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--op-muted)] tabular-nums">
            Sicherheitspuffer: <strong className="text-[var(--op-text)]">{formatEUR(dec(cm.safetyBufferEur))}</strong> · Ø Beleihung {formatPercent(dec(cm.weightedAvgLendingPct))}
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Kreditsaldo &amp; Zinskosten</div>
          <div className="mt-1 flex items-baseline justify-between gap-2">
            <span className="text-[23px] font-bold tracking-[-0.02em] tabular-nums">
              {formatEUR(dec(cm.bookedCreditBalanceEur))}
            </span>
            <span className="text-[12.5px] font-medium text-[var(--op-muted)] tabular-nums">
              {formatPercent(dec(cm.creditUtilizationPct))}
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--op-muted)] tabular-nums">
            Projektion: <strong className="text-[var(--op-text)]">{formatEUR(dec(ic.projectedAnnualInterestEur))}/J</strong>{' '}
            ({ic.configuredAnnualRatePct ? `${formatPercent(dec(ic.configuredAnnualRatePct))} p.a.` : '—'}) · Gebucht {formatEUR(dec(ic.bookedInterestEur))}
          </div>
        </Panel>

        <Panel className="p-4">
          <div className="text-[12px] font-medium text-[var(--op-muted)]">Nettovermögen &amp; Coinbase-Trennung</div>
          <div className="mt-1 text-[23px] font-bold tracking-[-0.02em] tabular-nums">
            {formatEUR(dec(cm.portfolioNetWorthEur))}
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--op-muted)] tabular-nums">
            Brutto {formatEUR(dec(cm.grossPortfolioAssetsEur))} · Coinbase ({formatEUR(dec(cm.excludedCoinbaseTotalEur))}) = <strong>0,00 €</strong> Sicherheit
          </div>
        </Panel>
      </div>

      {/* Explicit 3-Layer Separation: Calculated Model vs Broker Reported vs Active Stress */}
      <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <Panel className="p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-semibold uppercase tracking-wider text-[var(--op-accent)]">
              1 · Berechnetes Modell
            </span>
            <StatusBadge variant="accent">{risk.ruleVersion}</StatusBadge>
          </div>
          <dl className="mt-3 space-y-1.5 text-[13px] tabular-nums">
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Vertragliche Kreditlinie</dt>
              <dd className="font-medium">{formatEUR(dec(cm.contractCreditLimitEur))}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Beleihungswert (Flatex)</dt>
              <dd className="font-medium">{formatEUR(dec(cm.totalCollateralValueEur))}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Effektiver Kreditrahmen</dt>
              <dd className="font-semibold">{formatEUR(dec(cm.effectiveCreditLineEur))}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Offene Orders / Reserven</dt>
              <dd>{formatEUR(dec(cm.openOrdersReservedEur))}</dd>
            </div>
            <div className="flex justify-between border-t border-[var(--op-divider)] pt-1.5 font-semibold">
              <dt>Verfügbar (berechnet)</dt>
              <dd className="text-[var(--op-positive)]">{formatEUR(dec(cm.availableCreditEur))}</dd>
            </div>
          </dl>
        </Panel>

        <Panel className="p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
              2 · Flatex-Meldung (extern)
            </span>
            <StatusBadge variant={br.available ? 'neutral' : 'warning'}>
              {br.available ? `Stand ${formatDateAT(br.asOf ?? asOf)}` : 'Nicht erfasst'}
            </StatusBadge>
          </div>
          {br.available ? (
            <>
              <dl className="mt-3 space-y-1.5 text-[13px] tabular-nums">
                <div className="flex justify-between">
                  <dt className="text-[var(--op-muted)]">Quelle</dt>
                  <dd className="text-right text-[12px] font-medium">{br.sourceLabel}</dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-[var(--op-muted)]">Gemeldeter Betrag</dt>
                  <dd className="font-semibold">{formatEUR(dec(br.reportedAvailableEur))}</dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-[var(--op-muted)]">Abweichung zum Modell</dt>
                  <dd className={cn('font-semibold', (dec(br.deltaToCalculatedEur) ?? 0) < 0 ? 'text-[var(--op-warning)]' : 'text-[var(--op-positive)]')}>
                    {formatEUR(dec(br.deltaToCalculatedEur), { signed: true })}
                  </dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-[var(--op-muted)]">Sonstige Einschränkungen</dt>
                  <dd>{formatEUR(dec(br.otherRestrictionsEur))}</dd>
                </div>
              </dl>
              {br.notes && (
                <p className="mt-2 border-t border-[var(--op-divider)] pt-1.5 text-[11.5px] text-[var(--op-muted)]">
                  {br.notes}
                </p>
              )}
            </>
          ) : (
            <p className="mt-3 text-[12.5px] text-[var(--op-muted)]">
              Noch kein extern von Flatex gemeldeter Verfügungsbetrag hinterlegt. Das berechnete Modell ersetzt keine verbindliche Broker-Anzeige.
            </p>
          )}
        </Panel>

        <Panel className="p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-semibold uppercase tracking-wider text-[var(--op-warning)]">
              3 · Aktives Stressszenario
            </span>
            <StatusBadge variant="warning">Unverbindlich · Read-Only</StatusBadge>
          </div>
          <dl className="mt-3 space-y-1.5 text-[13px] tabular-nums">
            <div className="flex justify-between gap-2">
              <dt className="shrink-0 text-[var(--op-muted)]">Szenario</dt>
              <dd className="text-right font-medium leading-tight">{activePresetName}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Beleihungswert (Stress)</dt>
              <dd className="font-medium">{formatEUR(stressedColNum)}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Kreditsaldo (Stress)</dt>
              <dd className="font-medium">{formatEUR(dec(st?.bookedCreditBalanceEur ?? cm.bookedCreditBalanceEur))}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-[var(--op-muted)]">Zinskosten/Jahr (Stress)</dt>
              <dd className="font-medium">{formatEUR(stressedAnnIntNum)}</dd>
            </div>
            <div className="flex justify-between border-t border-[var(--op-divider)] pt-1.5 font-semibold">
              <dt>{stressedShortfallNum > 0 ? 'Unterdeckung' : 'Verfügbar (Stress)'}</dt>
              <dd className={cn(stressedShortfallNum > 0 ? 'text-[var(--op-negative)]' : stressedAvailNum === 0 ? 'text-[var(--op-warning)]' : 'text-[var(--op-positive)]')}>
                {stressedShortfallNum > 0 ? `−${formatEUR(stressedShortfallNum)}` : formatEUR(stressedAvailNum)}
              </dd>
            </div>
          </dl>
        </Panel>
      </div>

      {/* Interactive Stress Simulator Panel */}
      <Panel>
        <PanelHeader
          title="Interaktive Stresssimulation (Server-seitig, unverbindlich)"
          subtitle="Simuliert globale & sektorale Kursrückgänge (0–70 %), Beleihungsabschläge, Kreditänderungen und Zinsänderungen ohne Ledger-Veränderung"
          action={
            <button
              type="button"
              onClick={resetStress}
              className="inline-flex min-h-[34px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] px-3 text-[12.5px] font-medium hover:bg-[var(--op-surface-subtle)]"
            >
              <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
              Zurücksetzen
            </button>
          }
        />

        <div className="p-4 space-y-4">
          {/* Quick Preset Pills */}
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={resetStress}
              className={cn(
                'min-h-[34px] rounded-[6px] border px-3 text-[12.5px] font-medium transition-colors',
                activePresetName === 'Basis'
                  ? 'border-[var(--op-accent)] bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                  : 'border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]',
              )}
            >
              Basis (0 %)
            </button>
            {scenarios.map((sc) => (
              <button
                key={sc.id}
                type="button"
                onClick={() => applyScenarioConfig(sc.name, sc.config)}
                className={cn(
                  'min-h-[34px] rounded-[6px] border px-3 text-[12.5px] font-medium transition-colors',
                  activePresetName === sc.name
                    ? 'border-[var(--op-accent)] bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                    : 'border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]',
                )}
              >
                {sc.name}
              </button>
            ))}
          </div>

          <div className="grid grid-cols-1 gap-5 lg:grid-cols-12">
            {/* Sliders Column */}
            <div className="space-y-4 lg:col-span-7">
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-[13px] font-semibold">
                  <Sliders className="h-4 w-4 text-[var(--op-accent)]" aria-hidden="true" />
                  Markt- &amp; Beleihungsparameter
                </span>
                <label className="inline-flex cursor-pointer items-center gap-2 text-[12.5px] text-[var(--op-muted)]">
                  <input
                    type="checkbox"
                    checked={useClassDrops}
                    onChange={(e) => {
                      const next = e.target.checked;
                      setUseClassDrops(next);
                      if (next && equityDrop === 0 && etfDrop === 0 && etcDrop === 0) {
                        setEquityDrop(globalDrop);
                        setEtfDrop(globalDrop);
                        setEtcDrop(Math.round(globalDrop / 2));
                      }
                    }}
                    className="h-4 w-4 rounded accent-[#2563EB]"
                  />
                  Nach Anlageklasse (Aktien / ETF / Gold)
                </label>
              </div>

              {!useClassDrops ? (
                <SliderField
                  id="stress-global-drop"
                  label="Globaler Kursrückgang (Flatex-Sicherheiten)"
                  valueLabel={globalDrop === 0 ? '0 %' : `−${globalDrop} %`}
                  min={0}
                  max={70}
                  step={1}
                  value={globalDrop}
                  onChange={(v) => {
                    setActivePresetName('Benutzerdefiniert');
                    setGlobalDrop(v);
                  }}
                />
              ) : (
                <div className="grid grid-cols-1 gap-3 rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/40 p-3 sm:grid-cols-3">
                  <SliderField
                    id="stress-equity-drop"
                    label="Aktien"
                    valueLabel={equityDrop === 0 ? '0 %' : `−${equityDrop} %`}
                    min={0}
                    max={70}
                    step={1}
                    value={equityDrop}
                    onChange={(v) => {
                      setActivePresetName('Benutzerdefiniert');
                      setEquityDrop(v);
                    }}
                  />
                  <SliderField
                    id="stress-etf-drop"
                    label="ETFs"
                    valueLabel={etfDrop === 0 ? '0 %' : `−${etfDrop} %`}
                    min={0}
                    max={70}
                    step={1}
                    value={etfDrop}
                    onChange={(v) => {
                      setActivePresetName('Benutzerdefiniert');
                      setEtfDrop(v);
                    }}
                  />
                  <SliderField
                    id="stress-etc-drop"
                    label="Gold / ETC"
                    valueLabel={etcDrop === 0 ? '0 %' : `−${etcDrop} %`}
                    min={0}
                    max={70}
                    step={1}
                    value={etcDrop}
                    onChange={(v) => {
                      setActivePresetName('Benutzerdefiniert');
                      setEtcDrop(v);
                    }}
                  />
                </div>
              )}

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <SliderField
                  id="stress-lending-red"
                  label="Beleihungsabschlag"
                  valueLabel={lendingReduction === 0 ? '0 pp' : `−${lendingReduction} pp`}
                  min={0}
                  max={50}
                  step={1}
                  value={lendingReduction}
                  onChange={(v) => {
                    setActivePresetName('Benutzerdefiniert');
                    setLendingReduction(v);
                  }}
                />
                <SliderField
                  id="stress-credit-delta"
                  label="Kreditänderung"
                  valueLabel={formatEUR(creditDelta, { signed: true })}
                  min={-30000}
                  max={40000}
                  step={1000}
                  value={creditDelta}
                  onChange={(v) => {
                    setActivePresetName('Benutzerdefiniert');
                    setCreditDelta(v);
                  }}
                />
                <SliderField
                  id="stress-rate-delta"
                  label="Zinsänderung"
                  valueLabel={`${rateDelta >= 0 ? '+' : ''}${rateDelta.toFixed(2).replace('.', ',')} pp`}
                  min={-2}
                  max={5}
                  step={0.25}
                  value={rateDelta}
                  onChange={(v) => {
                    setActivePresetName('Benutzerdefiniert');
                    setRateDelta(v);
                  }}
                />
              </div>

              {/* Save current configuration as custom scenario */}
              <form onSubmit={(e) => void handleSaveScenario(e)} className="flex flex-wrap items-center gap-2 pt-1">
                <input
                  type="text"
                  aria-label="Name für neues Stressszenario"
                  value={saveName}
                  onChange={(e) => setSaveName(e.target.value)}
                  placeholder="Aktuelle Parameter als Szenario speichern…"
                  className="h-[36px] min-w-[220px] flex-1 rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 text-[13px]"
                />
                <button
                  type="submit"
                  disabled={!saveName.trim() || saveScenMut.isPending}
                  className="inline-flex h-[36px] items-center gap-1.5 rounded-[6px] bg-[#2563EB] px-3.5 text-[12.5px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-45"
                >
                  <BookmarkPlus className="h-4 w-4" aria-hidden="true" />
                  Szenario speichern
                </button>
              </form>
              {saveBanner && (
                <div role="status" className="flex items-center gap-1.5 text-[12.5px] text-[var(--op-positive)]">
                  <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
                  <span>{saveBanner}</span>
                </div>
              )}
            </div>

            {/* Live Server-Computed Stress Result Card */}
            <div className="rounded-[10px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 p-4 lg:col-span-5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[13px] font-semibold">Simuliertes Risikoergebnis</span>
                {st ? riskBadge(st.riskStatus, st.availableCreditEur) : null}
              </div>

              <div className="mt-3">
                <div className="text-[12px] text-[var(--op-muted)]">
                  {stressedShortfallNum > 0 ? 'Rechnerische Unterdeckung (Nachschuss / Abbau)' : 'Verbleibender Kreditpuffer (Stress)'}
                </div>
                <AnimatedValue
                  value={stressedShortfallNum > 0 ? -stressedShortfallNum : stressedAvailNum}
                  formatter={(n) => formatEUR(n)}
                  className={cn(
                    'text-[28px] font-bold tracking-[-0.02em]',
                    stressedShortfallNum > 0
                      ? 'text-[var(--op-negative)]'
                      : stressedAvailNum === 0
                        ? 'text-[var(--op-warning)]'
                        : 'text-[var(--op-positive)]',
                  )}
                />
              </div>

              <dl className="mt-3 grid grid-cols-2 gap-x-4 gap-y-2 border-t border-[var(--op-divider)] pt-3 text-[12.5px] tabular-nums">
                <div>
                  <dt className="text-[var(--op-muted)]">Sicherheiten (Stress)</dt>
                  <dd className="font-semibold">{formatEUR(dec(st?.eligibleMarketValueEur ?? cm.eligibleMarketValueEur))}</dd>
                </div>
                <div>
                  <dt className="text-[var(--op-muted)]">Beleihungswert (Stress)</dt>
                  <dd className="font-semibold">{formatEUR(stressedColNum)}</dd>
                </div>
                <div>
                  <dt className="text-[var(--op-muted)]">Auslastung (Stress)</dt>
                  <dd className="font-semibold">{formatPercent(stressedUtilNum)}</dd>
                </div>
                <div>
                  <dt className="text-[var(--op-muted)]">Rest-Puffer bis Margin</dt>
                  <dd className="font-semibold">
                    {st?.remainingCriticalDropPct
                      ? (dec(st.remainingCriticalDropPct) ?? 0) === 0
                        ? '0,00 %'
                        : `−${formatPercent(dec(st.remainingCriticalDropPct))}`
                      : '—'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--op-muted)]">Effektiver Zinssatz</dt>
                  <dd className="font-semibold">
                    {st?.effectiveAnnualRatePct ? `${formatPercent(dec(st.effectiveAnnualRatePct))} p.a.` : '—'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--op-muted)]">Zinskosten / Monat</dt>
                  <dd className="font-semibold">
                    {formatEUR(dec(st?.projectedMonthlyInterestEur ?? ic.projectedMonthlyInterestEur))}
                  </dd>
                </div>
              </dl>

              {stressedShortfallNum > 0 && (
                <div role="alert" className="mt-3 flex items-start gap-2 rounded-[6px] bg-[var(--op-negative-soft)] p-2.5 text-[12px] text-[var(--op-negative)]">
                  <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                  <span>
                    Unterdeckung von <strong>{formatEUR(stressedShortfallNum)}</strong> — Flatex kann Sicherheiten verwerten oder Rückführung verlangen.
                  </span>
                </div>
              )}
            </div>
          </div>
        </div>
      </Panel>

      {/* Scenario Comparison + Trade & Financing Simulator */}
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-12">
        {/* Scenario Comparison Table */}
        <Panel className="xl:col-span-7">
          <PanelHeader
            title="Szenariovergleich"
            subtitle="Alle gespeicherten Presets und eigenen Szenarien deterministisch gegeneinandergestellt"
          />
          <div className="overflow-x-auto p-3.5">
            <table className="w-full text-left text-[12px]">
              <thead>
                <tr className="border-b border-[var(--op-divider)] text-[10.5px] uppercase tracking-wider text-[var(--op-muted)]">
                  <th className="py-2 pr-2 font-medium">Szenario</th>
                  <th className="py-2 px-1.5 text-right font-medium whitespace-nowrap">Beleihung</th>
                  <th className="py-2 px-1.5 text-right font-medium whitespace-nowrap">Verfügbar</th>
                  <th className="py-2 px-1.5 text-right font-medium whitespace-nowrap">Auslast.</th>
                  <th className="py-2 px-1.5 font-medium whitespace-nowrap">Status</th>
                  <th className="py-2 pl-1.5 text-right font-medium whitespace-nowrap">Aktion</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--op-divider)]/60">
                <tr className="bg-[var(--op-surface-subtle)]/30">
                  <td className="py-2 pr-2 font-semibold">Basis (aktuell)</td>
                  <td className="py-2 px-1.5 text-right whitespace-nowrap tabular-nums">{formatEUR(dec(cm.totalCollateralValueEur))}</td>
                  <td className="py-2 px-1.5 text-right font-semibold text-[var(--op-positive)] whitespace-nowrap tabular-nums">
                    {formatEUR(dec(cm.availableCreditEur))}
                  </td>
                  <td className="py-2 px-1.5 text-right whitespace-nowrap tabular-nums">{formatPercent(dec(cm.creditUtilizationPct))}</td>
                  <td className="py-2 px-1.5 whitespace-nowrap">{riskBadge(cm.riskStatus, cm.availableCreditEur)}</td>
                  <td className="py-2 pl-1.5 text-right whitespace-nowrap">
                    <button
                      type="button"
                      onClick={resetStress}
                      className="text-[11.5px] font-medium text-[var(--op-accent)] hover:underline"
                    >
                      Aktiv
                    </button>
                  </td>
                </tr>
                {scenarios.map((sc: SavedStressScenarioDTO) => {
                  const res = comparisonResults[sc.id]?.stressed;
                  const av = dec(res?.availableCreditEur) ?? 0;
                  return (
                    <tr key={sc.id} className="hover:bg-[var(--op-surface-subtle)]/35">
                      <td className="py-2 pr-2 max-w-[165px]">
                        <div className="font-medium leading-snug">{sc.name}</div>
                      </td>
                      <td className="py-2 px-1.5 text-right whitespace-nowrap tabular-nums">
                        {res ? formatEUR(dec(res.totalCollateralValueEur)) : '…'}
                      </td>
                      <td
                        className={cn(
                          'py-2 px-1.5 text-right font-semibold whitespace-nowrap tabular-nums',
                          av < 0 ? 'text-[var(--op-negative)]' : av === 0 ? 'text-[var(--op-warning)]' : 'text-[var(--op-positive)]',
                        )}
                      >
                        {res ? formatEUR(av) : '…'}
                      </td>
                      <td className="py-2 px-1.5 text-right whitespace-nowrap tabular-nums">
                        {res ? formatPercent(dec(res.creditUtilizationPct)) : '…'}
                      </td>
                      <td className="py-2 px-1.5 whitespace-nowrap">{res ? riskBadge(res.riskStatus, res.availableCreditEur) : '…'}</td>
                      <td className="py-2 pl-1.5 text-right whitespace-nowrap">
                        <button
                          type="button"
                          onClick={() => applyScenarioConfig(sc.name, sc.config)}
                          className="text-[11.5px] font-medium text-[var(--op-accent)] hover:underline"
                        >
                          Laden
                        </button>
                        {!sc.isPreset && (
                          <button
                            type="button"
                            onClick={() => void delScenMut.mutateAsync(sc.id)}
                            aria-label={`Szenario ${sc.name} löschen`}
                            className="ml-1.5 inline-flex align-middle text-[var(--op-muted)] hover:text-[var(--op-negative)]"
                          >
                            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                          </button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </Panel>

        {/* Trade & Financing Simulator */}
        <Panel className="xl:col-span-5">
          <PanelHeader
            title="Trade- &amp; Finanzierungssimulator"
            subtitle="Vorher-/Nachher-Wirkung eines Flatex-Kaufs oder -Verkaufs inkl. Gebühren (rein lesend)"
          />
          <form onSubmit={(e) => void handleRunTrade(e)} className="space-y-3 p-4">
            <div className="grid grid-cols-2 gap-2">
              <button
                type="button"
                onClick={() => setTradeSide('BUY')}
                aria-pressed={tradeSide === 'BUY'}
                className={cn(
                  'min-h-[36px] rounded-[6px] border text-[13px] font-medium transition-colors',
                  tradeSide === 'BUY'
                    ? 'border-[var(--op-accent)] bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                    : 'border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]',
                )}
              >
                Kauf (BUY)
              </button>
              <button
                type="button"
                onClick={() => setTradeSide('SELL')}
                aria-pressed={tradeSide === 'SELL'}
                className={cn(
                  'min-h-[36px] rounded-[6px] border text-[13px] font-medium transition-colors',
                  tradeSide === 'SELL'
                    ? 'border-[var(--op-accent)] bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                    : 'border-[var(--op-divider)] hover:bg-[var(--op-surface-subtle)]',
                )}
              >
                Verkauf (SELL)
              </button>
            </div>

            <div>
              <label htmlFor="trade-sim-inst" className="mb-1 block text-[12px] font-medium text-[var(--op-muted)]">
                Flatex-Wertpapier
              </label>
              <select
                id="trade-sim-inst"
                value={tradeInstId}
                onChange={(e) => setTradeInstId(e.target.value)}
                className="h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 py-0 text-[13px]"
              >
                {col.eligiblePositions.map((p) => (
                  <option key={p.instrumentId} value={p.instrumentId}>
                    {p.name} ({p.lendingFactorPct ? `${p.lendingFactorPct} %` : '0 %'})
                  </option>
                ))}
              </select>
            </div>

            <div className="grid grid-cols-3 items-end gap-2">
              <div>
                <label htmlFor="trade-sim-gross" className="mb-1 block text-[12px] font-medium text-[var(--op-muted)]">
                  Orderwert (€)
                </label>
                <input
                  id="trade-sim-gross"
                  type="text"
                  value={tradeGross}
                  onChange={(e) => setTradeGross(e.target.value)}
                  className="box-border h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-2.5 text-[13px] leading-none tabular-nums"
                />
              </div>
              <div>
                <label htmlFor="trade-sim-fee" className="mb-1 block text-[12px] font-medium text-[var(--op-muted)]">
                  Gebühr (€)
                </label>
                <input
                  id="trade-sim-fee"
                  type="text"
                  value={tradeFee}
                  onChange={(e) => setTradeFee(e.target.value)}
                  className="box-border h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-2.5 text-[13px] leading-none tabular-nums"
                />
              </div>
              <div>
                <label htmlFor="trade-sim-fund" className="mb-1 block text-[12px] font-medium text-[var(--op-muted)]">
                  Finanzierung
                </label>
                <select
                  id="trade-sim-fund"
                  value={tradeFunding}
                  onChange={(e) => setTradeFunding(e.target.value as 'CREDIT' | 'CASH')}
                  className="box-border h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-2.5 py-0 text-[13px] leading-none"
                >
                  <option value="CREDIT">Kredit</option>
                  <option value="CASH">Cash</option>
                </select>
              </div>
            </div>

            <button
              type="submit"
              disabled={!tradeInstId || tradeMut.isPending}
              className="inline-flex min-h-[38px] w-full items-center justify-center gap-1.5 rounded-[6px] bg-[#2563EB] px-4 text-[13px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-50"
            >
              <ArrowRightLeft className="h-4 w-4" aria-hidden="true" />
              {tradeMut.isPending ? 'Berechne…' : 'Trade simulieren'}
            </button>

            {tradeMut.isError && (
              <p role="alert" className="text-[12.5px] text-[var(--op-negative)]">
                {(tradeMut.error as Error).message}
              </p>
            )}

            {tradeMut.data && (
              <div className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)]/50 p-3 text-[12.5px] tabular-nums">
                <div className="flex items-center justify-between gap-2 font-semibold">
                  <span>Ergebnis ({tradeMut.data.side} · {tradeMut.data.fundingSource})</span>
                  <StatusBadge variant={tradeMut.data.feasible ? 'positive' : 'negative'}>
                    {tradeMut.data.feasible ? 'Darstellbar' : 'Unterdeckung'}
                  </StatusBadge>
                </div>
                <dl className="mt-2 grid grid-cols-2 gap-2">
                  <div>
                    <dt className="text-[var(--op-muted)]">Beleihungswert Δ</dt>
                    <dd className="font-semibold">{formatEUR(dec(tradeMut.data.collateralDeltaEur), { signed: true })}</dd>
                  </div>
                  <div>
                    <dt className="text-[var(--op-muted)]">Kreditsaldo Δ</dt>
                    <dd className="font-semibold">{formatEUR(dec(tradeMut.data.creditBalanceDeltaEur), { signed: true })}</dd>
                  </div>
                  <div>
                    <dt className="text-[var(--op-muted)]">Verfügbar danach</dt>
                    <dd className={cn('font-semibold', tradeMut.data.feasible ? 'text-[var(--op-positive)]' : 'text-[var(--op-negative)]')}>
                      {formatEUR(dec(tradeMut.data.after.availableCreditEur))} ({formatEUR(dec(tradeMut.data.availableCreditDeltaEur), { signed: true })})
                    </dd>
                  </div>
                  <div>
                    <dt className="text-[var(--op-muted)]">Zinskosten/Jahr Δ</dt>
                    <dd className="font-semibold">
                      {tradeMut.data.annualInterestDeltaEur
                        ? formatEUR(dec(tradeMut.data.annualInterestDeltaEur), { signed: true })
                        : '—'}
                    </dd>
                  </div>
                </dl>
              </div>
            )}
          </form>
        </Panel>
      </div>

      {/* Historical Credit & Collateral Development Chart */}
      <Panel>
        <PanelHeader
          title="Historische Kredit- &amp; Beleihungswertentwicklung"
          subtitle="Berücksichtigt historisierte Beleihungsfaktoren (z. B. 65 % → 60 % ab 01.01.2026) sowie Kreditziehungen und Rückzahlungen"
          action={
            <button
              type="button"
              onClick={() => setShowHistTable((v) => !v)}
              aria-pressed={showHistTable}
              className="inline-flex min-h-[34px] items-center gap-1.5 rounded-[6px] border border-[var(--op-divider)] px-3 text-[12.5px] font-medium hover:bg-[var(--op-surface-subtle)]"
            >
              <TableIcon className="h-3.5 w-3.5" aria-hidden="true" />
              {showHistTable ? 'Diagramm anzeigen' : 'Tabellenalternative'}
            </button>
          }
        />
        <div className="p-4">
          {histQ.isPending ? (
            <Skeleton className="h-[260px]" />
          ) : showHistTable ? (
            <div
              tabIndex={0}
              role="region"
              aria-label="Historische Kredit- und Beleihungswerte"
              className="max-h-[300px] overflow-auto focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--op-accent)]"
            >
              <table className="w-full text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--op-divider)] text-[11px] uppercase tracking-wider text-[var(--op-muted)]">
                    <th className="py-2 pr-3 font-medium">Datum</th>
                    <th className="py-2 px-3 text-right font-medium">Beleihungswert</th>
                    <th className="py-2 px-3 text-right font-medium">Eff. Rahmen</th>
                    <th className="py-2 px-3 text-right font-medium">Kreditsaldo</th>
                    <th className="py-2 px-3 text-right font-medium">Verfügbar</th>
                    <th className="py-2 pl-3 text-right font-medium">Auslastung</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--op-divider)]/60 tabular-nums">
                  {(histQ.data?.series ?? []).map((pt) => (
                    <tr key={pt.date}>
                      <td className="py-2 pr-3">{formatDateAT(pt.date)}</td>
                      <td className="py-2 px-3 text-right">{formatEUR(dec(pt.totalCollateralValueEur))}</td>
                      <td className="py-2 px-3 text-right">{formatEUR(dec(pt.effectiveCreditLineEur))}</td>
                      <td className="py-2 px-3 text-right">{formatEUR(dec(pt.bookedCreditEur))}</td>
                      <td className="py-2 px-3 text-right font-semibold">{formatEUR(dec(pt.availableCreditEur))}</td>
                      <td className="py-2 pl-3 text-right">{formatPercent(dec(pt.creditUtilizationPct))}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : historyChartOption ? (
            <EChartBox option={historyChartOption} height={270} ariaLabel="Historische Kredit- und Beleihungswertentwicklung" />
          ) : (
            <p className="text-[13px] text-[var(--op-muted)]">Keine historischen Kreditdaten im gewählten Zeitraum.</p>
          )}
        </div>
      </Panel>

      {/* Per-Position Collateral Table (with Per-Instrument Stress Overrides!) */}
      <Panel>
        <PanelHeader
          title="Beleihungswerte pro Position &amp; individuelle Stress-Overrides"
          subtitle="Individuelle Beleihungsfaktoren je ISIN/Handelsplatz mit Gültigkeitsdatum; fehlende Kurse/Faktoren konservativ mit 0,00 €"
        />
        <div className="overflow-x-auto p-4">
          <table className="w-full text-left text-[12.5px]">
            <thead>
              <tr className="border-b border-[var(--op-divider)] text-[11px] uppercase tracking-wider text-[var(--op-muted)]">
                <th className="py-2 pr-3 font-medium">Wertpapier (Flatex)</th>
                <th className="py-2 px-2.5 font-medium">Kursstatus</th>
                <th className="py-2 px-2.5 text-right font-medium">Marktwert</th>
                <th className="py-2 px-2.5 text-right font-medium">Faktor (Gültig ab)</th>
                <th className="py-2 px-2.5 text-right font-medium">Beleihungswert</th>
                <th className="py-2 px-2.5 text-right font-medium">Stress-Override (%)</th>
                <th className="py-2 pl-2.5 text-right font-medium">Beleihung (Stress)</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--op-divider)]/60">
              {col.eligiblePositions.map((p) => {
                const sp = stressedPosMap.get(p.instrumentId);
                return (
                  <tr key={p.instrumentId} className="hover:bg-[var(--op-surface-subtle)]/35">
                    <td className="py-2.5 pr-3">
                      <div className="font-medium">{p.name}</div>
                      <div className="text-[11.5px] text-[var(--op-muted)]">
                        {p.isin ?? p.shortTicker} · {p.assetClass} {p.venue ? `· ${p.venue}` : ''} · {formatQuantity(p.quantity, p.quantityScale)} Stk.
                      </div>
                    </td>
                    <td className="py-2.5 px-2.5">
                      {p.quoteQuality === 'CURRENT' ? (
                        <StatusBadge variant="positive">Aktuell</StatusBadge>
                      ) : p.quoteQuality === 'STALE' ? (
                        <StatusBadge variant="warning">Veraltet</StatusBadge>
                      ) : (
                        <StatusBadge variant="warning">Kurs fehlt</StatusBadge>
                      )}
                    </td>
                    <td className="py-2.5 px-2.5 text-right tabular-nums">
                      {p.marketValueEur ? formatEUR(dec(p.marketValueEur)) : '—'}
                    </td>
                    <td className="py-2.5 px-2.5 text-right tabular-nums">
                      {p.lendingFactorPct ? (
                        <div>
                          <span className="font-medium">{formatPercent(dec(p.lendingFactorPct))}</span>
                          <div className="text-[11px] text-[var(--op-muted)]">
                            {p.lendingFactorValidFrom ? formatDateAT(p.lendingFactorValidFrom) : ''} ·{' '}
                            {p.lendingFactorStatus === 'CONTRACT_CONFIRMED'
                              ? 'Vertrag bestätigt'
                              : p.lendingFactorStatus === 'USER_CONFIGURED'
                                ? 'Nutzerkonfiguriert'
                                : 'Modell (unbestätigt)'}
                          </div>
                        </div>
                      ) : (
                        <StatusBadge variant="warning">Fehlt</StatusBadge>
                      )}
                    </td>
                    <td className="py-2.5 px-2.5 text-right font-semibold tabular-nums">
                      {formatEUR(dec(p.collateralValueEur))}
                    </td>
                    <td className="py-2.5 px-2.5 text-right">
                      <div className="inline-flex items-center gap-1.5">
                        <input
                          type="number"
                          min={0}
                          max={95}
                          placeholder={sp?.appliedPriceDropPct ?? '0'}
                          aria-label={`Individueller Kursrückgang % für ${p.name}`}
                          value={instDrops[p.instrumentId] ?? ''}
                          onChange={(e) => {
                            setActivePresetName('Benutzerdefiniert');
                            setInstDrops((prev) => ({ ...prev, [p.instrumentId]: e.target.value }));
                          }}
                          className="h-[30px] w-16 rounded border border-[var(--op-divider)] bg-[var(--op-bg)] px-2 text-right text-[12px] tabular-nums"
                        />
                        <span className="text-[11px] text-[var(--op-muted)]">%</span>
                      </div>
                    </td>
                    <td className="py-2.5 pl-2.5 text-right font-semibold tabular-nums">
                      {sp ? formatEUR(dec(sp.stressedCollateralEur)) : formatEUR(dec(p.collateralValueEur))}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </Panel>

      {/* Strictly Excluded Coinbase Assets */}
      <Panel>
        <PanelHeader
          title="Ausgeschlossene Vermögenswerte (Coinbase · 0,00 € Sicherheit)"
          subtitle="Coinbase-Kryptobestände und Coinbase-Cash sind vertraglich, in der Domain-Logik und per SQLite-Trigger zwingend ausgeschlossen"
          action={
            <StatusBadge variant="positive">
              <ShieldCheck className="mr-1 h-3 w-3" aria-hidden="true" />
              Isolation aktiv
            </StatusBadge>
          }
        />
        <div className="divide-y divide-[var(--op-divider)]/60 p-4">
          {col.excludedPositions.map((ep) => (
            <div key={ep.instrumentId} className="flex flex-wrap items-center justify-between gap-2 py-2.5 text-[13px]">
              <div>
                <span className="font-medium">{ep.name}</span>{' '}
                <span className="text-[12px] text-[var(--op-muted)]">
                  · {ep.accountName} · {formatQuantity(ep.quantity, ep.quantityScale)} {ep.shortTicker}
                </span>
              </div>
              <div className="flex items-center gap-3 tabular-nums">
                <span className="text-[var(--op-muted)]">Marktwert {formatEUR(dec(ep.marketValueEur))}</span>
                <StatusBadge variant="neutral">Sicherheit: 0,00 €</StatusBadge>
              </div>
            </div>
          ))}
          <div className="flex flex-wrap items-center justify-between gap-2 pt-2.5 text-[13px]">
            <span className="font-medium">Coinbase EUR Cash</span>
            <div className="flex items-center gap-3 tabular-nums">
              <span className="text-[var(--op-muted)]">Bestand {formatEUR(dec(col.excludedCoinbaseCashEur))}</span>
              <StatusBadge variant="neutral">Sicherheit: 0,00 €</StatusBadge>
            </div>
          </div>
        </div>
      </Panel>

      {risk.warnings.length > 0 && (
        <div className="rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-3 text-[12px] text-[var(--op-muted)]">
          <div className="mb-1 flex items-center gap-1.5 font-semibold text-[var(--op-text)]">
            <AlertTriangle className="h-3.5 w-3.5 text-[var(--op-warning)]" aria-hidden="true" />
            Prüfhinweise des Kreditmodells
          </div>
          <ul className="list-disc space-y-0.5 pl-5">
            {risk.warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        </div>
      )}
    </motion.div>
  );
}

function SliderField({
  id,
  label,
  valueLabel,
  min,
  max,
  step,
  value,
  onChange,
}: {
  id: string;
  label: string;
  valueLabel: string;
  min: number;
  max: number;
  step: number;
  value: number;
  onChange: (v: number) => void;
}) {
  return (
    <div>
      <div className="mb-1 flex items-center justify-between gap-2 text-[12px]">
        <label htmlFor={id} className="truncate font-medium text-[var(--op-muted)]">
          {label}
        </label>
        <span className="shrink-0 whitespace-nowrap font-semibold tabular-nums text-[var(--op-text)]">{valueLabel}</span>
      </div>
      <input
        id={id}
        type="range"
        min={min}
        max={max}
        step={step}
        value={value}
        onChange={(e) => onChange(Number(e.target.value))}
        className="w-full accent-[#2563EB]"
      />
    </div>
  );
}
