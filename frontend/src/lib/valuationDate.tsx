import { createContext, useContext, useMemo, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { apiFetch, type TimeRange } from '@/lib/api';

export interface HealthDTO {
  status: string;
  service: string;
  milestone: string;
  pdfExtractor: string;
  timezone: string;
  serverDate: string;
  timestampUtc: string;
  syntheticMode: boolean;
  syntheticAsOf?: string;
}

const ISO_DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

/** Validates a strict Gregorian YYYY-MM-DD calendar date (rejects e.g. 2025-02-29 or 2025-02-31). */
export function isValidISODate(raw: unknown): raw is string {
  if (typeof raw !== 'string' || !ISO_DATE_RE.test(raw)) return false;
  const [y, m, d] = raw.split('-').map(Number);
  if (m < 1 || m > 12 || d < 1 || d > 31) return false;
  const dt = new Date(Date.UTC(y, m - 1, d));
  return dt.getUTCFullYear() === y && dt.getUTCMonth() === m - 1 && dt.getUTCDate() === d;
}

/** Returns the current calendar date (YYYY-MM-DD) in Europe/Vienna (handles CET/CEST DST & midnight). */
export function todayInViennaISO(now: Date = new Date()): string {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: 'Europe/Vienna',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(now);
  const year = parts.find((p) => p.type === 'year')?.value ?? '2026';
  const month = parts.find((p) => p.type === 'month')?.value ?? '01';
  const day = parts.find((p) => p.type === 'day')?.value ?? '01';
  return `${year}-${month}-${day}`;
}

/** Subtracts N calendar months from an ISO date with Gregorian end-of-month clamping (leap-year safe). */
export function subtractMonthsISO(asOfISO: string, months: number): string {
  const base = isValidISODate(asOfISO) ? asOfISO : todayInViennaISO();
  const [y, m, d] = base.split('-').map(Number);
  const totalMonths = y * 12 + (m - 1) - months;
  const targetYear = Math.floor(totalMonths / 12);
  const targetMonthIndex = ((totalMonths % 12) + 12) % 12; // 0..11
  const lastDayOfTargetMonth = new Date(Date.UTC(targetYear, targetMonthIndex + 1, 0)).getUTCDate();
  const clampedDay = Math.min(d, lastDayOfTargetMonth);
  return `${String(targetYear).padStart(4, '0')}-${String(targetMonthIndex + 1).padStart(2, '0')}-${String(clampedDay).padStart(2, '0')}`;
}

/** Computes a relative interval start date from the active valuation date (K09). */
export function computeRangeStart(asOfISO: string, range: TimeRange): string {
  const safeAsOf = isValidISODate(asOfISO) ? asOfISO : todayInViennaISO();
  switch (range) {
    case '1M':
      return subtractMonthsISO(safeAsOf, 1);
    case '3M':
      return subtractMonthsISO(safeAsOf, 3);
    case 'YTD':
      return `${safeAsOf.slice(0, 4)}-01-01`;
    case '1J':
      return subtractMonthsISO(safeAsOf, 12);
    case 'MAX':
    default:
      return subtractMonthsISO(safeAsOf, 120);
  }
}

export interface ValuationDateContextValue {
  asOf: string;
  defaultAsOf: string;
  isHistorical: boolean;
  syntheticMode: boolean;
  timezone: string;
  ready: boolean;
  setAsOf: (next: string) => void;
  resetAsOf: () => void;
}

const ValuationDateContext = createContext<ValuationDateContextValue | null>(null);

export function ValuationDateProvider({
  urlAsOf,
  onUrlAsOfChange,
  children,
}: {
  urlAsOf?: string;
  onUrlAsOfChange: (next?: string) => void;
  children: ReactNode;
}) {
  const healthQ = useQuery({
    queryKey: ['healthz'],
    queryFn: () => apiFetch<HealthDTO>('/healthz'),
    staleTime: 60_000,
    retry: 1,
  });

  const value = useMemo<ValuationDateContextValue>(() => {
    const h = healthQ.data;
    const syntheticMode = Boolean(h?.syntheticMode);
    const serverDefault =
      syntheticMode && isValidISODate(h?.syntheticAsOf)
        ? h!.syntheticAsOf!
        : isValidISODate(h?.serverDate)
          ? h!.serverDate
          : todayInViennaISO();

    const activeAsOf = isValidISODate(urlAsOf) ? urlAsOf : serverDefault;

    return {
      asOf: activeAsOf,
      defaultAsOf: serverDefault,
      isHistorical: activeAsOf !== serverDefault,
      syntheticMode,
      timezone: h?.timezone ?? 'Europe/Vienna',
      ready: !healthQ.isPending || isValidISODate(urlAsOf),
      setAsOf: (next: string) => {
        if (!isValidISODate(next)) return;
        if (next === serverDefault) {
          onUrlAsOfChange(undefined);
        } else {
          onUrlAsOfChange(next);
        }
      },
      resetAsOf: () => onUrlAsOfChange(undefined),
    };
  }, [healthQ.data, healthQ.isPending, urlAsOf, onUrlAsOfChange]);

  return <ValuationDateContext.Provider value={value}>{children}</ValuationDateContext.Provider>;
}

export function useValuationDate(): ValuationDateContextValue {
  const ctx = useContext(ValuationDateContext);
  if (!ctx) {
    const fallback = todayInViennaISO();
    return {
      asOf: fallback,
      defaultAsOf: fallback,
      isHistorical: false,
      syntheticMode: false,
      timezone: 'Europe/Vienna',
      ready: true,
      setAsOf: () => {},
      resetAsOf: () => {},
    };
  }
  return ctx;
}
