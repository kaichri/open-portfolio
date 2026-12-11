const eurFmt = new Intl.NumberFormat('de-AT', {
  style: 'currency',
  currency: 'EUR',
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});

const pctFmt = new Intl.NumberFormat('de-AT', {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});

const dateFmt = new Intl.DateTimeFormat('de-AT', {
  day: '2-digit',
  month: '2-digit',
  year: 'numeric',
  timeZone: 'Europe/Vienna',
});

export function formatEUR(value: number | null | undefined, opts?: { signed?: boolean }): string {
  if (value === null || value === undefined || Number.isNaN(value)) {
    return '—';
  }
  const formatted = eurFmt.format(Math.abs(value));
  if (value < 0) return `−${formatted}`;
  if (opts?.signed && value > 0) return `+${formatted}`;
  return formatted;
}

export function formatCurrency(value: number | null | undefined, currency: string, opts?: { signed?: boolean }): string {
  if (value === null || value === undefined || Number.isNaN(value)) {
    return '—';
  }
  if (currency === 'EUR') return formatEUR(value, opts);
  const fmt = new Intl.NumberFormat('de-AT', {
    style: 'currency',
    currency,
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });
  const formatted = fmt.format(Math.abs(value));
  if (value < 0) return `−${formatted}`;
  if (opts?.signed && value > 0) return `+${formatted}`;
  return formatted;
}

export function formatPercent(value: number | null | undefined, opts?: { signed?: boolean }): string {
  if (value === null || value === undefined || Number.isNaN(value)) {
    return '—';
  }
  const abs = pctFmt.format(Math.abs(value));
  if (value < 0) return `−${abs}\u00A0%`;
  if (opts?.signed && value > 0) return `+${abs}\u00A0%`;
  return `${abs}\u00A0%`;
}

export function formatQuantity(value: string | number, maxDecimals = 8): string {
  const num = typeof value === 'string' ? Number(value) : value;
  if (Number.isNaN(num)) return String(value);
  const str = typeof value === 'string' ? value : num.toFixed(maxDecimals);
  const parts = str.split('.');
  const intPart = new Intl.NumberFormat('de-AT', { maximumFractionDigits: 0 }).format(Number(parts[0]));
  if (parts.length === 1) return intPart;
  const trimmedFrac = parts[1].slice(0, maxDecimals);
  return `${intPart},${trimmedFrac}`;
}

export function formatDateAT(isoDate: string): string {
  if (!isoDate) return '—';
  const [y, m, d] = isoDate.split('-').map(Number);
  if (!y || !m || !d) return isoDate;
  return dateFmt.format(new Date(Date.UTC(y, m - 1, d, 12, 0, 0)));
}
