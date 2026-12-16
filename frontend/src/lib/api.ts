import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { computeRangeStart, todayInViennaISO } from '@/lib/valuationDate';

export type PortfolioScope = 'all' | 'flatex' | 'coinbase' | `view:${string}`;
export type TimeRange = '1M' | '3M' | 'YTD' | '1J' | 'MAX';
export type QuoteQuality = 'CURRENT' | 'STALE' | 'MISSING';

export class ApiProblemError extends Error {
  status: number;
  code: string;
  requestId?: string;

  constructor(status: number, code: string, detail: string, requestId?: string) {
    super(detail);
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}

let csrfToken = '';
let unauthorizedHandler: (() => void) | null = null;

export function setCsrfToken(token: string | null): void {
  csrfToken = token ?? '';
}

export function setUnauthorizedHandler(handler: (() => void) | null): void {
  unauthorizedHandler = handler;
}

export async function apiFetch<T>(url: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? 'GET').toUpperCase();
  const headers = new Headers(init?.headers);
  if (!headers.has('Accept')) headers.set('Accept', 'application/json');
  const isSafe = method === 'GET' || method === 'HEAD' || method === 'OPTIONS';
  if (!isSafe && csrfToken && url.startsWith('/api/')) {
    headers.set('X-CSRF-Token', csrfToken);
  }
  const res = await fetch(url, {
    ...init,
    cache: 'no-store',
    credentials: 'same-origin',
    headers,
  });
  if (!res.ok) {
    let code = 'HTTP_ERROR';
    let detail = `Anfrage fehlgeschlagen (${res.status})`;
    let requestId: string | undefined;
    try {
      const body = (await res.json()) as { code?: string; detail?: string; requestId?: string };
      if (body.code) code = body.code;
      if (body.detail) detail = body.detail;
      requestId = body.requestId;
    } catch {
      // keep default
    }
    if (res.status === 401 && !url.startsWith('/api/v1/auth/')) {
      unauthorizedHandler?.();
    }
    throw new ApiProblemError(res.status, code, detail, requestId);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
}

export interface AuthSessionDTO {
  authenticated: boolean;
  username?: string;
  csrfToken?: string;
  expiresAt?: string;
  expired?: boolean;
}

export function fetchAuthSession(): Promise<AuthSessionDTO> {
  return apiFetch<AuthSessionDTO>('/api/v1/auth/session');
}

export function loginOwner(username: string, password: string): Promise<AuthSessionDTO> {
  return apiFetch<AuthSessionDTO>('/api/v1/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  });
}

export async function logoutOwner(): Promise<void> {
  await apiFetch<void>('/api/v1/auth/logout', { method: 'POST' });
}

/** Converts an API decimal string to number strictly for UI formatting / ECharts plotting. */
export function dec(v: string | null | undefined): number | null {
  if (v === null || v === undefined || v === '') return null;
  const n = Number(v);
  return Number.isNaN(n) ? null : n;
}

export interface CreditSummaryDTO {
  previewOnly: boolean;
  ruleVersion: string;
  creditIncluded: boolean;
  creditStatus?: string;
  ambiguousFacility?: boolean;
  facilityCount?: number;
  facilityId?: string;
  creditLimitEur: string;
  creditUsedEur: string;
  eligibleCollateralEur: string;
  availableCoverageEur: string;
  creditHeadroomEur: string;
  creditUtilizationPct: string;
}

export interface CreditFacilityDTO {
  id: string;
  name: string;
  creditAccountId: string;
  provider: string;
  contractCurrency: string;
  creditLimit: string;
  ruleVersion: string;
  collateralAccountIds: string[];
  version: number;
  createdAt: string;
  updatedAt: string;
}

export interface SummaryDTO {
  scope: PortfolioScope;
  label: string;
  subtitle: string;
  accounts: string[];
  asOf: string;
  methodVersion: string;
  valuationRevision: string;
  status: 'COMPLETE' | 'PARTIAL' | 'MISSING';
  missingCount: number;
  staleCount: number;
  assetsEur: string;
  cashEur: string;
  grossEur: string;
  liabilitiesEur: string;
  netEur: string;
  investedEur: string;
  unrealizedPnlEur: string;
  unrealizedPnlPct: string | null;
  realizedPnlEur: string;
  dividendsNetEur: string;
  feesEur: string;
  taxesEur: string;
  credit: CreditSummaryDTO;
}

export interface ValuedPositionDTO {
  instrumentId: string;
  name: string;
  shortTicker: string;
  isin?: string;
  cryptoId?: string;
  accountId: string;
  accountName: string;
  provider: 'FLATEX' | 'COINBASE' | 'MANUAL';
  scope: string;
  assetClass: string;
  status: 'OPEN' | 'CLOSED';
  quantity: string;
  quantityScale: number;
  priceEur: string | null;
  priceOriginal: string | null;
  priceCurrency: string;
  venue?: string;
  quoteSource: string;
  quoteDate?: string;
  quoteObservedAt?: string;
  quoteQuality: QuoteQuality;
  quoteReasonCode?: string;
  marketValueEur: string | null;
  costBasisEur: string;
  averageUnitCostEur: string;
  unrealizedPnlEur: string | null;
  unrealizedPnlPct: string | null;
  realizedPnlEur: string;
  dividendsNetEur: string;
  weightPct: string | null;
  collateralEligible: boolean;
  lendingRatioPct: string;
}

export interface PositionsListDTO {
  methodVersion: string;
  asOf: string;
  valuationRevision: string;
  status: string;
  missingCount: number;
  items: ValuedPositionDTO[];
}

export interface PriceQuoteDTO {
  instrumentId: string;
  venue: string;
  source: string;
  quoteDate: string;
  observedAt: string;
  currency: string;
  price: string;
}

export interface LedgerLegDTO {
  id: string;
  accountId: string;
  instrumentId?: string;
  legRole: 'POSITION' | 'CASH' | 'GROSS_INCOME' | 'FEE' | 'TAX' | 'INTEREST';
  quantity?: string;
  unitPrice?: string;
  amount: string;
  currency: string;
  originalAmount?: string;
  originalCurrency?: string;
  fxRate?: string;
  fxConvention?: string;
  subtype?: string;
}

export interface ActivityDTO {
  id: string;
  eventType: string;
  tradeDate: string;
  bookingDate: string;
  valueDate?: string;
  status: 'POSTED' | 'REVERSED';
  revisionNumber: number;
  correctionGroupId: string;
  reversesEventId?: string;
  transferGroupId?: string;
  primaryAccountId: string;
  accountName?: string;
  provider?: string;
  instrumentId?: string;
  instrumentName?: string;
  sourceType: string;
  externalReference?: string;
  notes?: string;
  createdAt: string;
  legs: LedgerLegDTO[];
}

export interface PositionDetailDTO {
  position: ValuedPositionDTO;
  asOf: string;
  quotes: PriceQuoteDTO[];
  activities: ActivityDTO[];
  totalActivities?: number;
  limit?: number;
  offset?: number;
  hasMore?: boolean;
}

export interface ActivitiesPageDTO {
  items: ActivityDTO[];
  total?: number;
  limit?: number;
  offset?: number;
  hasMore?: boolean;
}

export interface SeriesPointDTO {
  date: string;
  portfolioValueEur: string | null;
  investedCapitalEur: string;
  twrIndex: string | null;
  drawdownPct: string | null;
  status: 'OK' | 'GAP';
}

export interface PerformanceDTO {
  scope: string;
  from: string;
  to: string;
  methodVersion: string;
  valuationRevision?: string;
  status: string;
  reasonCode?: string;
  twrPct: string | null;
  izfPct: string | null;
  izfStatus: string;
  izfReasonCode?: string;
  maxDrawdownPct: string | null;
  series: SeriesPointDTO[];
}

export interface AllocationGroupDTO {
  name: string;
  valueEur: string;
  weightPct: string | null;
}

export interface AllocationDTO {
  scope: string;
  asOf: string;
  methodVersion: string;
  status: string;
  missingCount: number;
  grossEur: string;
  assetsEur: string;
  cashEur: string;
  liabilitiesEur: string;
  netEur: string;
  byAssetClass: AllocationGroupDTO[];
  byAccount: AllocationGroupDTO[];
  positions: ValuedPositionDTO[];
}

export interface DividendYearDTO {
  year: number;
  months: string[];
  grossTotalEur: string;
  taxTotalEur: string;
  netTotalEur: string;
}

export interface IncomeDTO {
  scope: string;
  methodVersion: string;
  years: DividendYearDTO[];
}

export interface CreditDetailDTO {
  scope: string;
  asOf: string;
  summary: CreditSummaryDTO;
  eligiblePositions: {
    instrumentId: string;
    name: string;
    accountName: string;
    marketValueEur: string;
    lendingRatioPct: string;
    collateralValueEur: string;
  }[];
  excludedAssets: {
    name: string;
    accountName: string;
    valueEur: string;
    reason: string;
  }[];
}

export interface ImportBatchDTO {
  id: string;
  sourceType: string;
  targetAccountId: string;
  cashAccountId: string;
  status: 'PREVIEW_READY' | 'COMMITTED' | 'FAILED';
  cutoverDate?: string;
  version: number;
  committedAt?: string;
  createdAt: string;
  totals: {
    totalItems: number;
    readyCount: number;
    duplicateCount: number;
    conflictCount: number;
    errorCount: number;
    committedCount: number;
    skippedCount: number;
    netCashReadyEur: string;
  };
  documents: {
    id: string;
    filename: string;
    sizeBytes: number;
    sha256Hash: string;
    parserVersion: string;
    parseStatus: string;
    errorCode?: string;
    errorMessage?: string;
  }[];
  items: {
    id: string;
    documentId: string;
    itemIndex: number;
    status: string;
    reasonCode?: string;
    reasonMessage?: string;
    externalReference?: string;
    resolution?: string;
    committedEventId?: string;
    preview?: {
      eventType?: string;
      tradeDate?: string;
      isin?: string;
      instrumentName?: string;
      netCashEur?: string;
      sourceLocation?: string;
    };
  }[];
}

export interface AccountDTO {
  id: string;
  name: string;
  provider: 'FLATEX' | 'COINBASE' | 'MANUAL';
  accountType: 'DEPOT' | 'CRYPTO' | 'CASH' | 'CREDIT_FACILITY';
  currency: string;
  collateralEligible: boolean;
}

export function useSummary(scope: PortfolioScope, asOf?: string, enabled = true, facilityId?: string) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const fac = facilityId?.trim() || '';
  return useQuery({
    queryKey: ['summary', scope, effectiveAsOf, fac],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () => {
      const qs = new URLSearchParams({ scope, asOf: effectiveAsOf });
      if (fac) qs.set('facilityId', fac);
      return apiFetch<SummaryDTO>(`/api/v1/summary?${qs.toString()}`);
    },
  });
}

export function useCreditFacilities(enabled = true) {
  return useQuery({
    queryKey: ['credit-facilities'],
    enabled,
    queryFn: () => apiFetch<{ items: CreditFacilityDTO[] }>('/api/v1/credit-facilities'),
  });
}

export function usePositions(scope: PortfolioScope, asOf?: string, enabled = true) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  return useQuery({
    queryKey: ['positions', scope, effectiveAsOf],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () =>
      apiFetch<PositionsListDTO>(
        `/api/v1/positions?scope=${encodeURIComponent(scope)}&asOf=${encodeURIComponent(effectiveAsOf)}`,
      ),
  });
}

export function usePositionDetail(
  instrumentId: string,
  scope: PortfolioScope,
  asOf?: string,
  opts?: { limit?: number; offset?: number; enabled?: boolean },
) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const limit = opts?.limit ?? 50;
  const offset = opts?.offset ?? 0;
  const enabled = opts?.enabled ?? true;
  return useQuery({
    queryKey: ['position-detail', instrumentId, scope, effectiveAsOf, limit, offset],
    enabled: enabled && Boolean(effectiveAsOf) && Boolean(instrumentId),
    queryFn: () =>
      apiFetch<PositionDetailDTO>(
        `/api/v1/positions/${encodeURIComponent(instrumentId)}?scope=${encodeURIComponent(scope)}&asOf=${encodeURIComponent(effectiveAsOf)}&limit=${limit}&offset=${offset}`,
      ),
  });
}

export function usePerformance(scope: PortfolioScope, range: TimeRange, asOf?: string, enabled = true) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const from = computeRangeStart(effectiveAsOf, range);
  return useQuery({
    queryKey: ['performance', scope, range, from, effectiveAsOf],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () =>
      apiFetch<PerformanceDTO>(
        `/api/v1/performance?scope=${encodeURIComponent(scope)}&from=${encodeURIComponent(from)}&to=${encodeURIComponent(effectiveAsOf)}`,
      ),
  });
}

export function useAllocation(scope: PortfolioScope, asOf?: string, enabled = true) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  return useQuery({
    queryKey: ['allocation', scope, effectiveAsOf],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () =>
      apiFetch<AllocationDTO>(
        `/api/v1/allocation?scope=${encodeURIComponent(scope)}&asOf=${encodeURIComponent(effectiveAsOf)}`,
      ),
  });
}

export function useActivities(
  scope: PortfolioScope,
  opts?: { to?: string; from?: string; limit?: number; offset?: number; enabled?: boolean },
) {
  const limit = opts?.limit ?? 100;
  const offset = opts?.offset ?? 0;
  const to = opts?.to;
  const from = opts?.from;
  const enabled = opts?.enabled ?? true;
  return useQuery({
    queryKey: ['activities', scope, from ?? '', to ?? '', limit, offset],
    enabled,
    queryFn: () => {
      const qs = new URLSearchParams({
        scope,
        limit: String(limit),
        offset: String(offset),
      });
      if (from) qs.set('from', from);
      if (to) qs.set('to', to);
      return apiFetch<ActivitiesPageDTO>(`/api/v1/activities?${qs.toString()}`);
    },
  });
}

export function useIncome(scope: PortfolioScope, asOf?: string, enabled = true) {
  return useQuery({
    queryKey: ['income', scope, asOf ?? ''],
    enabled,
    queryFn: () => {
      const qs = new URLSearchParams({ scope });
      if (asOf) qs.set('asOf', asOf);
      return apiFetch<IncomeDTO>(`/api/v1/income?${qs.toString()}`);
    },
  });
}

export function useCredit(scope: PortfolioScope, asOf?: string, enabled = true, facilityId?: string) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const fac = facilityId?.trim() || '';
  return useQuery({
    queryKey: ['credit', scope, effectiveAsOf, fac],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () => {
      const qs = new URLSearchParams({ scope, asOf: effectiveAsOf });
      if (fac) qs.set('facilityId', fac);
      return apiFetch<CreditDetailDTO>(`/api/v1/credit?${qs.toString()}`);
    },
  });
}

export function useAccounts() {
  return useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiFetch<{ items: AccountDTO[] }>('/api/v1/accounts'),
  });
}

export function useImportBatches() {
  return useQuery({
    queryKey: ['imports'],
    queryFn: () => apiFetch<{ items: ImportBatchDTO[] }>('/api/v1/imports'),
  });
}

export function useCommitImportBatch() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (params: {
      batchId: string;
      expectedVersion: number;
      resolutions: Record<string, string>;
      idempotencyKey: string;
    }) => {
      return apiFetch<{
        batchId: string;
        status: string;
        version: number;
        committedEventIds: string[];
        skippedItemIds: string[];
        idempotentReplay: boolean;
      }>(`/api/v1/imports/${encodeURIComponent(params.batchId)}/commit`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Idempotency-Key': params.idempotencyKey,
        },
        body: JSON.stringify({
          expectedVersion: params.expectedVersion,
          resolutions: params.resolutions,
        }),
      });
    },
    onSuccess: () => {
      void qc.invalidateQueries();
    },
  });
}

export function useUploadImportBatch() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (params: {
      sourceType: string;
      targetAccountId: string;
      cashAccountId: string;
      files: File[];
    }) => {
      const fd = new FormData();
      fd.set('sourceType', params.sourceType);
      fd.set('targetAccountId', params.targetAccountId);
      fd.set('cashAccountId', params.cashAccountId);
      for (const f of params.files) {
        fd.append('files', f);
      }
      return apiFetch<ImportBatchDTO>('/api/v1/imports', {
        method: 'POST',
        body: fd,
      });
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['imports'] });
      void qc.invalidateQueries({ queryKey: ['migration-plan'] });
    },
  });
}

// --- M3: Saved Custom Portfolio Views ---

export interface SavedViewDTO {
  id: string;
  name: string;
  filterJson?: string | null;
  accountIds: string[];
  version: number;
  createdAt: string;
  updatedAt: string;
}

export function useSavedViews() {
  return useQuery({
    queryKey: ['views'],
    queryFn: () => apiFetch<{ items: SavedViewDTO[] }>('/api/v1/views'),
  });
}

export function useCreateSavedView() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (input: { name: string; accountIds: string[] }) =>
      apiFetch<SavedViewDTO>('/api/v1/views', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(input),
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['views'] });
    },
  });
}

export function useDeleteSavedView() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, version }: { id: string; version: number }) =>
      apiFetch<void>(`/api/v1/views/${encodeURIComponent(id)}`, {
        method: 'DELETE',
        headers: { 'If-Match': `"${version}"` },
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['views'] });
    },
  });
}

// --- M3: Coinbase Read-Only Integration, CSV Fallback & Per-Asset Balance Reconciliation ---

export interface SyncRunDTO {
  id: string;
  provider: string;
  mode: string;
  status: string;
  cursorFrom?: string | null;
  cursorTo?: string | null;
  coverageStart?: string | null;
  coverageEnd?: string | null;
  itemsSeen: number;
  itemsImported: number;
  itemsDuplicate: number;
  itemsPending: number;
  itemsConflict: number;
  errorCode?: string | null;
  errorMessage?: string | null;
  startedAt: string;
  finishedAt?: string | null;
}

export interface ReconciliationRowDTO {
  id: string;
  syncRunId?: string | null;
  accountId: string;
  instrumentId?: string | null;
  assetSymbol: string;
  asOf: string;
  ledgerQuantity: string;
  externalQuantity: string;
  pendingQuantity: string;
  deltaQuantity: string;
  status: 'MATCHED' | 'PENDING_TRANSFER' | 'DISCREPANCY';
  note?: string;
  createdAt: string;
}

export interface PendingTransferDTO {
  id: string;
  provider: string;
  externalReference: string;
  accountId: string;
  instrumentId?: string | null;
  assetSymbol: string;
  direction: 'IN' | 'OUT';
  quantity: string;
  estimatedEur?: string | null;
  observedAt: string;
  status: string;
  note?: string;
  updatedAt: string;
}

export interface CoinbaseStatusDTO {
  providerName: string;
  readOnly: boolean;
  apiConfigured: boolean;
  syntheticMode: boolean;
  liveModeDisabledReason?: string;
  csvFallbackReady: boolean;
  lastCursor?: string | null;
  latestRun?: SyncRunDTO | null;
  runs: SyncRunDTO[];
  reconciliation: ReconciliationRowDTO[];
  pendingTransfers: PendingTransferDTO[];
}

export interface SyncResultDTO {
  run: SyncRunDTO;
  reconciliation: ReconciliationRowDTO[];
  pendingTransfers: PendingTransferDTO[];
}

export function useCoinbaseStatus() {
  return useQuery({
    queryKey: ['coinbase-status'],
    queryFn: () => apiFetch<CoinbaseStatusDTO>('/api/v1/integrations/coinbase'),
  });
}

export function useTriggerCoinbaseSync() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (mode: 'INCREMENTAL' | 'BACKFILL' | 'RECONCILE') =>
      apiFetch<SyncResultDTO>('/api/v1/integrations/coinbase/sync', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode }),
      }),
    onSuccess: () => {
      void qc.invalidateQueries();
    },
  });
}

export function useImportCoinbaseCSV() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (file: File) => {
      const fd = new FormData();
      fd.set('file', file);
      return apiFetch<SyncResultDTO>('/api/v1/integrations/coinbase/csv-import', {
        method: 'POST',
        body: fd,
      });
    },
    onSuccess: () => {
      void qc.invalidateQueries();
    },
  });
}

// --- M3: Historical Parqet Migration & Cutover Strategy ---

export interface CutoverPolicyDTO {
  id: string;
  policyKey: string;
  historicalSource: string;
  primarySource: string;
  targetAccountId?: string | null;
  cutoverDate: string;
  formatVerified: boolean;
  notes?: string;
  updatedAt: string;
}

export interface SourceCoverageDTO {
  sourceType: string;
  eventCount: number;
  earliestDate?: string | null;
  latestDate?: string | null;
}

export interface MigrationChecklistItemDTO {
  id: string;
  title: string;
  status: 'READY' | 'BLOCKED_EXTERNAL' | 'ACTION_REQUIRED';
  detail: string;
}

export interface MigrationPlanDTO {
  parqetFormatVerified: boolean;
  parqetParserProfile: string;
  unresolvedConflicts: number;
  policies: CutoverPolicyDTO[];
  sourceCoverage: SourceCoverageDTO[];
  checklist: MigrationChecklistItemDTO[];
}

export function useMigrationPlan() {
  return useQuery({
    queryKey: ['migration-plan'],
    queryFn: () => apiFetch<MigrationPlanDTO>('/api/v1/imports/migration/plan'),
  });
}

export function useUpsertCutoverPolicy() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (input: {
      policyKey: string;
      historicalSource: string;
      primarySource: string;
      targetAccountId?: string | null;
      cutoverDate: string;
      notes?: string;
    }) =>
      apiFetch<CutoverPolicyDTO>('/api/v1/imports/migration/policies', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(input),
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['migration-plan'] });
    },
  });
}

// --- M4: Credit Risk, Versioned Collateral, History & Read-Only Stress/Trade Simulators ---

export interface CollateralPositionDTO {
  instrumentId: string;
  name: string;
  shortTicker: string;
  isin?: string | null;
  cryptoId?: string | null;
  accountId: string;
  accountName: string;
  provider: string;
  assetClass: string;
  venue?: string;
  quantity: string;
  quantityScale: number;
  priceEur: string | null;
  quoteDate?: string;
  quoteQuality: QuoteQuality;
  marketValueEur: string | null;
  lendingFactorStatus: 'CONTRACT_CONFIRMED' | 'USER_CONFIGURED' | 'UNCONFIRMED' | 'MISSING' | 'EXCLUDED';
  lendingFactorPct: string | null;
  lendingFactorSource?: string;
  lendingFactorValidFrom?: string;
  collateralValueEur: string;
  collateralSharePct: string;
  eligible: boolean;
  exclusionReason?: string;
}

export interface CollateralResponseDTO {
  asOf: string;
  methodVersion: string;
  facilityId?: string;
  facilityName?: string;
  dataStatus: string;
  missingQuoteCount: number;
  staleQuoteCount: number;
  missingLendingFactorCount: number;
  unconfirmedRuleCount: number;
  eligibleMarketValueEur: string;
  totalCollateralValueEur: string;
  weightedAvgLendingPct: string;
  excludedCoinbaseValueEur: string;
  excludedCoinbaseCashEur: string;
  eligiblePositions: CollateralPositionDTO[];
  excludedPositions: CollateralPositionDTO[];
  warnings: string[];
}

export interface CreditRiskResponseDTO {
  asOf: string;
  methodVersion: string;
  facilityId?: string;
  facilityName?: string;
  ruleVersion: string;
  dataStatus: string;
  calculatedModel: {
    contractCreditLimitEur: string;
    eligibleMarketValueEur: string;
    totalCollateralValueEur: string;
    effectiveCreditLineEur: string;
    limitingFactor: 'COLLATERAL_BOUND' | 'CONTRACT_LIMIT_BOUND' | 'EQUAL';
    bookedCreditBalanceEur: string;
    openOrdersReservedEur: string;
    otherRestrictionsEur: string;
    restrictionsDataAvailable: boolean;
    availableCreditEur: string;
    safetyBufferEur: string;
    contractHeadroomEur: string;
    shortfallEur: string;
    creditUtilizationPct: string;
    committedUtilizationPct?: string;
    criticalDropPct: string | null;
    riskStatus: 'SAFE' | 'WARNING' | 'CRITICAL' | 'SHORTFALL';
    weightedAvgLendingPct: string;
    grossPortfolioAssetsEur: string;
    portfolioNetWorthEur: string;
    excludedCoinbaseTotalEur: string;
  };
  brokerReported: {
    available: boolean;
    asOf?: string;
    snapshotAgeDays?: number;
    snapshotStale?: boolean;
    reportedAvailableEur: string | null;
    openOrdersReservedEur: string;
    otherRestrictionsEur: string;
    deltaToCalculatedEur: string | null;
    sourceLabel?: string;
    notes?: string;
  };
  interestAndCosts: {
    bookedInterestEur: string;
    bookedCreditFeesEur: string;
    configuredAnnualRatePct: string | null;
    rateSource?: string;
    rateValidFrom?: string;
    projectedAnnualInterestEur: string | null;
    projectedMonthlyInterestEur: string | null;
  };
  missingQuoteCount: number;
  staleQuoteCount: number;
  missingFactorCount: number;
  unconfirmedRuleNotices: string[];
  warnings: string[];
}

export interface StressRequestDTO {
  facilityId?: string;
  asOf?: string;
  scenarioName?: string;
  globalDropPct?: string;
  assetClassDrops?: Record<string, string>;
  instrumentDrops?: Record<string, string>;
  globalLendingReductionPct?: string;
  instrumentLendingFactorsPct?: Record<string, string>;
  creditDeltaEur?: string;
  interestRateDeltaPct?: string;
}

export interface StressResultSummaryDTO {
  eligibleMarketValueEur: string;
  totalCollateralValueEur: string;
  contractCreditLimitEur: string;
  effectiveCreditLineEur: string;
  limitingFactor: string;
  bookedCreditBalanceEur: string;
  openOrdersReservedEur: string;
  otherRestrictionsEur: string;
  availableCreditEur: string;
  safetyBufferEur: string;
  shortfallEur: string;
  creditUtilizationPct: string;
  committedUtilizationPct?: string;
  remainingCriticalDropPct: string | null;
  riskStatus: 'SAFE' | 'WARNING' | 'CRITICAL' | 'SHORTFALL';
  effectiveAnnualRatePct: string | null;
  projectedAnnualInterestEur: string | null;
  projectedMonthlyInterestEur: string | null;
}

export interface StressedPositionDTO {
  instrumentId: string;
  name: string;
  shortTicker: string;
  isin?: string | null;
  assetClass: string;
  appliedPriceDropPct: string;
  baseMarketValueEur: string | null;
  stressedMarketValueEur: string | null;
  baseLendingPct: string | null;
  stressedLendingPct: string | null;
  baseCollateralEur: string;
  stressedCollateralEur: string;
  collateralDeltaEur: string;
  quoteQuality: string;
  lendingFactorStatus: string;
}

export interface StressResponseDTO {
  simulationOnly: boolean;
  nonBinding: boolean;
  asOf: string;
  methodVersion: string;
  scenarioName?: string;
  baseline: StressResultSummaryDTO;
  stressed: StressResultSummaryDTO;
  positions: StressedPositionDTO[];
  warnings: string[];
}

export interface TradeSimulationRequestDTO {
  facilityId?: string;
  asOf?: string;
  side: 'BUY' | 'SELL';
  instrumentId: string;
  grossAmountEur: string;
  feeEur?: string;
  fundingSource: 'CREDIT' | 'CASH';
  overrideLendingPct?: string;
}

export interface TradeSimulationResponseDTO {
  simulationOnly: boolean;
  nonBinding: boolean;
  asOf: string;
  side: string;
  instrumentId: string;
  instrumentName: string;
  fundingSource: string;
  grossAmountEur: string;
  feeEur: string;
  appliedLendingPct: string;
  collateralDeltaEur: string;
  creditBalanceDeltaEur: string;
  availableCreditDeltaEur: string;
  safetyBufferDeltaEur: string;
  annualInterestDeltaEur: string | null;
  excessCashProceedsEur?: string;
  feasible: boolean;
  before: StressResultSummaryDTO;
  after: StressResultSummaryDTO;
  warnings: string[];
}

export interface CreditHistoryResponseDTO {
  from: string;
  to: string;
  methodVersion: string;
  totalBookedInterestEur: string;
  totalBookedFeesEur: string;
  series: {
    date: string;
    bookedCreditEur: string;
    eligibleMarketValueEur: string;
    totalCollateralValueEur: string;
    effectiveCreditLineEur: string;
    availableCreditEur: string;
    creditUtilizationPct: string;
    portfolioNetWorthEur: string;
    dataStatus: string;
  }[];
  interestAndFeeEvents: {
    id: string;
    date: string;
    eventType: string;
    amountEur: string;
    notes?: string;
  }[];
}

export interface SavedStressScenarioDTO {
  id: string;
  name: string;
  description?: string;
  config: StressRequestDTO;
  isPreset: boolean;
  createdAt: string;
  updatedAt: string;
}

export function useCreditRisk(asOf?: string, enabled = true, facilityId?: string) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const fac = facilityId?.trim() || '';
  return useQuery({
    queryKey: ['credit-risk', effectiveAsOf, fac],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () => {
      const qs = new URLSearchParams({ asOf: effectiveAsOf });
      if (fac) qs.set('facilityId', fac);
      return apiFetch<CreditRiskResponseDTO>(`/api/v1/credit/risk?${qs.toString()}`);
    },
  });
}

export function useCreditCollateral(asOf?: string, enabled = true, facilityId?: string) {
  const effectiveAsOf = asOf ?? todayInViennaISO();
  const fac = facilityId?.trim() || '';
  return useQuery({
    queryKey: ['credit-collateral', effectiveAsOf, fac],
    enabled: enabled && Boolean(effectiveAsOf),
    queryFn: () => {
      const qs = new URLSearchParams({ asOf: effectiveAsOf });
      if (fac) qs.set('facilityId', fac);
      return apiFetch<CollateralResponseDTO>(`/api/v1/credit/collateral?${qs.toString()}`);
    },
  });
}

export function useCreditHistory(from?: string, to?: string, enabled = true, facilityId?: string) {
  const effectiveTo = to ?? todayInViennaISO();
  const effectiveFrom = from ?? computeRangeStart(effectiveTo, '1J');
  const fac = facilityId?.trim() || '';
  return useQuery({
    queryKey: ['credit-history', effectiveFrom, effectiveTo, fac],
    enabled: enabled && Boolean(effectiveTo),
    queryFn: () => {
      const qs = new URLSearchParams({ from: effectiveFrom, to: effectiveTo });
      if (fac) qs.set('facilityId', fac);
      return apiFetch<CreditHistoryResponseDTO>(`/api/v1/credit/history?${qs.toString()}`);
    },
  });
}

export function useStressScenarios() {
  return useQuery({
    queryKey: ['credit-scenarios'],
    queryFn: () => apiFetch<{ items: SavedStressScenarioDTO[] }>('/api/v1/credit/scenarios'),
  });
}

export function useRunStressTest(req: StressRequestDTO, enabled = true) {
  return useQuery({
    queryKey: ['credit-stress', req],
    enabled,
    placeholderData: (prev) => prev,
    queryFn: () =>
      apiFetch<StressResponseDTO>('/api/v1/credit/stress', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(req),
      }),
  });
}

export function useSimulateTrade() {
  return useMutation({
    mutationFn: (req: TradeSimulationRequestDTO) =>
      apiFetch<TradeSimulationResponseDTO>('/api/v1/credit/simulate-trade', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(req),
      }),
  });
}

export function useSaveStressScenario() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (input: { name: string; description?: string; config: StressRequestDTO }) =>
      apiFetch<SavedStressScenarioDTO>('/api/v1/credit/scenarios', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(input),
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['credit-scenarios'] });
    },
  });
}

export function useDeleteStressScenario() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<void>(`/api/v1/credit/scenarios/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['credit-scenarios'] });
    },
  });
}
