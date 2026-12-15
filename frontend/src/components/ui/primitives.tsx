import React, { useEffect, useState } from 'react';
import { useReducedMotion } from 'motion/react';
import { AlertTriangle, CheckCircle2, Info, XCircle } from 'lucide-react';
import { cn } from '@/lib/utils';

export function Panel({
  className,
  children,
  ...props
}: React.HTMLAttributes<HTMLElement>) {
  return (
    <section
      className={cn(
        'rounded-[10px] border border-[var(--op-divider)] bg-[var(--op-surface)]',
        className,
      )}
      {...props}
    >
      {children}
    </section>
  );
}

export function PanelHeader({
  title,
  subtitle,
  action,
  className,
}: {
  title: string;
  subtitle?: string;
  action?: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={cn('flex flex-wrap items-start justify-between gap-3 border-b border-[var(--op-divider)] px-4 py-3 sm:px-5', className)}>
      <div className="min-w-0">
        <h2 className="text-[15px] font-semibold tracking-[-0.01em] text-[var(--op-text)]">{title}</h2>
        {subtitle && <p className="mt-0.5 text-[12px] text-[var(--op-muted)]">{subtitle}</p>}
      </div>
      {action && <div className="flex items-center gap-2 shrink-0">{action}</div>}
    </div>
  );
}

export type BadgeVariant = 'neutral' | 'positive' | 'negative' | 'warning' | 'accent';

const badgeStyles: Record<BadgeVariant, string> = {
  neutral: 'border-[var(--op-divider)] bg-[var(--op-surface-subtle)] text-[var(--op-muted)]',
  positive: 'border-transparent bg-[var(--op-positive-soft)] text-[var(--op-positive)]',
  negative: 'border-transparent bg-[var(--op-negative-soft)] text-[var(--op-negative)]',
  warning: 'border-transparent bg-[var(--op-warning-soft)] text-[var(--op-warning)]',
  accent: 'border-transparent bg-[var(--op-accent-soft)] text-[var(--op-accent)]',
};

export function StatusBadge({
  variant = 'neutral',
  children,
  className,
  showIcon = false,
}: {
  variant?: BadgeVariant;
  children: React.ReactNode;
  className?: string;
  showIcon?: boolean;
}) {
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1 rounded-[6px] border px-2 py-0.5 text-[12px] font-medium whitespace-nowrap',
        badgeStyles[variant],
        className,
      )}
    >
      {showIcon && variant === 'positive' && <CheckCircle2 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
      {showIcon && variant === 'warning' && <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
      {showIcon && variant === 'negative' && <XCircle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
      {showIcon && (variant === 'neutral' || variant === 'accent') && <Info className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
      {children}
    </span>
  );
}

export function Skeleton({ className }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={cn('animate-pulse rounded-[6px] bg-[var(--op-surface-subtle)]', className)}
    />
  );
}

export function QueryErrorPanel({
  title = 'Daten konnten nicht geladen werden',
  error,
  onRetry,
}: {
  title?: string;
  error: unknown;
  onRetry: () => void;
}) {
  const detail = error instanceof Error ? error.message : 'Unbekannter Verbindungsfehler';
  const code =
    typeof error === 'object' && error !== null && 'code' in error && typeof (error as { code?: unknown }).code === 'string'
      ? (error as { code: string }).code
      : undefined;
  const requestId =
    typeof error === 'object' && error !== null && 'requestId' in error && typeof (error as { requestId?: unknown }).requestId === 'string'
      ? (error as { requestId: string }).requestId
      : undefined;
  return (
    <Panel className="p-6" role="alert">
      <div className="flex items-start gap-3">
        <XCircle className="mt-0.5 h-5 w-5 shrink-0 text-[var(--op-negative)]" aria-hidden="true" />
        <div className="min-w-0 flex-1">
          <h2 className="text-[15px] font-semibold text-[var(--op-text)]">{title}</h2>
          <p className="mt-1 text-[13px] text-[var(--op-muted)]">{detail}</p>
          {(code || requestId) && (
            <p className="mt-1 font-mono-data text-[11.5px] text-[var(--op-muted)]">
              {code ? `Code: ${code}` : ''}
              {code && requestId ? ' · ' : ''}
              {requestId ? `Request-ID: ${requestId}` : ''}
            </p>
          )}
          <button
            type="button"
            onClick={onRetry}
            className="mt-3 inline-flex min-h-[38px] items-center rounded-[6px] bg-[var(--op-accent)] px-4 text-[13px] font-medium text-white hover:opacity-90"
          >
            Erneut versuchen
          </button>
        </div>
      </div>
    </Panel>
  );
}

// Smoothly animates KPI values on scope switches while honoring prefers-reduced-motion.
export function AnimatedValue({
  value,
  formatter,
  className,
}: {
  value: number;
  formatter: (n: number) => string;
  className?: string;
}) {
  const reduced = useReducedMotion();
  const [display, setDisplay] = useState(value);

  useEffect(() => {
    if (reduced) {
      setDisplay(value);
      return;
    }
    const startVal = display;
    const diff = value - startVal;
    if (Math.abs(diff) < 0.001) {
      setDisplay(value);
      return;
    }
    const duration = 260;
    const startTime = performance.now();
    let raf = 0;

    const tick = (now: number) => {
      const t = Math.min(1, (now - startTime) / duration);
      // Cubic ease-out
      const eased = 1 - Math.pow(1 - t, 3);
      setDisplay(startVal + diff * eased);
      if (t < 1) {
        raf = requestAnimationFrame(tick);
      } else {
        setDisplay(value);
      }
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value, reduced]);

  return <span className={cn('tabular-nums', className)}>{formatter(display)}</span>;
}
