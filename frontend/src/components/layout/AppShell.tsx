import React, { useEffect, useRef, useState } from 'react';
import { Link, useRouterState } from '@tanstack/react-router';
import { AnimatePresence, motion } from 'motion/react';
import {
  Activity,
  Briefcase,
  Calendar,
  Coins,
  FileUp,
  Landmark,
  Layers,
  LayoutDashboard,
  LogOut,
  Menu,
  Monitor,
  Moon,
  PieChart,
  Plus,
  RefreshCw,
  Sun,
  Trash2,
  X,
} from 'lucide-react';
import { cn } from '@/lib/utils';
import { useAuth } from '@/lib/auth';
import { useTheme, type ThemeMode } from '@/lib/theme';
import {
  useAccounts,
  useCreateSavedView,
  useDeleteSavedView,
  useSavedViews,
  type PortfolioScope,
} from '@/lib/api';
import { useValuationDate } from '@/lib/valuationDate';
import { formatDateAT } from '@/lib/format';
import { StatusBadge } from '@/components/ui/primitives';

export interface NavItem {
  to:
    | '/overview'
    | '/positions'
    | '/activity'
    | '/allocation'
    | '/income'
    | '/imports'
    | '/integrations'
    | '/financing';
  label: string;
  shortLabel: string;
  icon: React.ComponentType<{ className?: string }>;
  primaryMobile?: boolean;
  badge?: string;
}

const NAV_ITEMS: NavItem[] = [
  { to: '/overview', label: 'Übersicht', shortLabel: 'Übersicht', icon: LayoutDashboard, primaryMobile: true },
  { to: '/positions', label: 'Positionen', shortLabel: 'Positionen', icon: Briefcase, primaryMobile: true },
  { to: '/activity', label: 'Aktivitäten', shortLabel: 'Buchungen', icon: Activity, primaryMobile: true },
  { to: '/allocation', label: 'Allokation & Treemap', shortLabel: 'Allokation', icon: PieChart },
  { to: '/income', label: 'Dividenden & Erträge', shortLabel: 'Erträge', icon: Calendar },
  { to: '/imports', label: 'Importvorschau', shortLabel: 'Imports', icon: FileUp },
  { to: '/integrations', label: 'Integrationen', shortLabel: 'Sync', icon: RefreshCw },
  { to: '/financing', label: 'Finanzierung', shortLabel: 'Risk Center', icon: Landmark, primaryMobile: true, badge: 'Risk' },
];

const SCOPES: { id: PortfolioScope; label: string; short: string }[] = [
  { id: 'all', label: 'Gesamt', short: 'Gesamt' },
  { id: 'flatex', label: 'Flatex AT', short: 'Flatex' },
  { id: 'coinbase', label: 'Coinbase', short: 'Coinbase' },
];

export function AppShell({
  scope,
  onScopeChange,
  children,
}: {
  scope: PortfolioScope;
  onScopeChange: (s: PortfolioScope) => void;
  children: React.ReactNode;
}) {
  const { mode, setMode } = useTheme();
  const auth = useAuth();
  const { asOf, isHistorical, syntheticMode, timezone, setAsOf, resetAsOf } = useValuationDate();
  const navSearch = isHistorical ? { scope, asOf } : { scope };
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [viewModalOpen, setViewModalOpen] = useState(false);
  const [newViewName, setNewViewName] = useState('');
  const [selectedAcctIds, setSelectedAcctIds] = useState<string[]>([]);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const closeBtnRef = useRef<HTMLButtonElement | null>(null);
  const pathname = useRouterState({ select: (s) => s.location.pathname });

  const viewsQ = useSavedViews();
  const accountsQ = useAccounts();
  const createViewMut = useCreateSavedView();
  const deleteViewMut = useDeleteSavedView();
  const savedViews = viewsQ.data?.items ?? [];
  const allAccounts = accountsQ.data?.items ?? [];

  // Close drawer on route change or desktop resize
  useEffect(() => {
    setDrawerOpen(false);
  }, [pathname]);

  useEffect(() => {
    const onResize = () => {
      if (window.innerWidth >= 1200) setDrawerOpen(false);
    };
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, []);

  // Escape key & focus management for mobile/tablet drawer
  useEffect(() => {
    if (!drawerOpen) return;
    closeBtnRef.current?.focus();
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setDrawerOpen(false);
        triggerRef.current?.focus();
      }
    };
    document.body.style.overflow = 'hidden';
    window.addEventListener('keydown', onKeyDown);
    return () => {
      document.body.style.overflow = '';
      window.removeEventListener('keydown', onKeyDown);
    };
  }, [drawerOpen]);

  const baseScopeMeta: Record<string, { label: string; subtitle: string }> = {
    all: { label: 'Gesamtvermögen', subtitle: 'Flatex AT + Coinbase konsolidiert' },
    flatex: { label: 'Flatex AT', subtitle: 'Wertpapierdepot, Cash & Kreditrahmen' },
    coinbase: { label: 'Coinbase', subtitle: 'Krypto-Bestände & EUR-Cash (keine Flatex-Sicherheit)' },
  };
  const activeCustomView = scope.startsWith('view:')
    ? savedViews.find((v) => `view:${v.id}` === scope)
    : undefined;
  const activeSummary = activeCustomView
    ? {
        label: activeCustomView.name,
        subtitle: `${activeCustomView.accountIds.length} ${activeCustomView.accountIds.length === 1 ? 'Konto' : 'Konten'} · Benutzerdefinierte Ansicht`,
      }
    : (baseScopeMeta[scope] ?? baseScopeMeta.all);

  const toggleAcctSelection = (id: string) => {
    setSelectedAcctIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  };

  const handleCreateView = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newViewName.trim() || selectedAcctIds.length === 0) return;
    const created = await createViewMut.mutateAsync({
      name: newViewName.trim(),
      accountIds: selectedAcctIds,
    });
    setNewViewName('');
    setSelectedAcctIds([]);
    setViewModalOpen(false);
    onScopeChange(`view:${created.id}`);
  };

  const handleDeleteView = async (id: string, version: number) => {
    await deleteViewMut.mutateAsync({ id, version });
    if (scope === `view:${id}`) {
      onScopeChange('all');
    }
  };

  const handleLogout = async () => {
    await auth.logout();
    window.location.replace('/login');
  };

  return (
    <div className="min-h-screen bg-[var(--op-bg)] text-[var(--op-text)]">
      {/* Desktop persistent sidebar (>= 1200px) */}
      <aside
        aria-label="Hauptnavigation"
        className="hidden min-[1200px]:fixed min-[1200px]:inset-y-0 min-[1200px]:left-0 min-[1200px]:flex min-[1200px]:w-[224px] min-[1200px]:flex-col min-[1200px]:border-r min-[1200px]:border-[var(--op-divider)] min-[1200px]:bg-[var(--op-surface)]"
      >
        <div className="flex items-center gap-2.5 border-b border-[var(--op-divider)] px-4 py-4">
          <div className="flex h-8 w-8 items-center justify-center rounded-[8px] bg-[var(--op-accent-soft)] text-[var(--op-accent)]">
            <Coins className="h-4.5 w-4.5" aria-hidden="true" />
          </div>
          <div className="min-w-0">
            <div className="text-[15px] font-bold tracking-[-0.02em] text-[var(--op-text)]">OpenPortfolio</div>
            <div className="text-[11px] text-[var(--op-muted)]">EUR · Europe/Vienna</div>
          </div>
        </div>

        {/* Scope switcher */}
        <div className="border-b border-[var(--op-divider)] p-3">
          <div className="mb-1.5 px-1 text-[11px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
            Kontext
          </div>
          <div role="group" aria-label="Portfolio-Kontext wählen" className="grid grid-cols-1 gap-1">
            {SCOPES.map((sc) => {
              const active = scope === sc.id;
              return (
                <button
                  key={sc.id}
                  type="button"
                  onClick={() => onScopeChange(sc.id)}
                  aria-pressed={active}
                  className={cn(
                    'flex min-h-[36px] items-center justify-between rounded-[6px] px-2.5 py-1.5 text-left text-[13px] font-medium transition-colors',
                    active
                      ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                      : 'text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)]',
                  )}
                >
                  <span>{sc.label}</span>
                  {active && <span className="h-1.5 w-1.5 rounded-full bg-[var(--op-accent)]" aria-hidden="true" />}
                </button>
              );
            })}
          </div>

          {/* Saved custom portfolio views */}
          <div className="mt-2.5 border-t border-[var(--op-divider)]/60 pt-2.5">
            <div className="mb-1 flex items-center justify-between px-1">
              <span className="text-[10.5px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
                Eigene Ansichten
              </span>
              <button
                type="button"
                onClick={() => setViewModalOpen(true)}
                aria-label="Neu – Portfolioansicht erstellen"
                className="inline-flex items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] font-medium text-[var(--op-accent)] hover:bg-[var(--op-accent-soft)]"
              >
                <Plus className="h-3 w-3" aria-hidden="true" />
                Neu
              </button>
            </div>
            <div className="space-y-0.5">
              {savedViews.map((sv) => {
                const viewScope: PortfolioScope = `view:${sv.id}`;
                const active = scope === viewScope;
                return (
                  <div key={sv.id} className="group flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => onScopeChange(viewScope)}
                      aria-pressed={active}
                      className={cn(
                        'flex min-h-[32px] flex-1 items-center gap-1.5 truncate rounded-[6px] px-2 py-1 text-left text-[12px] font-medium transition-colors',
                        active
                          ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                          : 'text-[var(--op-muted)] hover:bg-[var(--op-surface-subtle)] hover:text-[var(--op-text)]',
                      )}
                    >
                      <Layers className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                      <span className="truncate">{sv.name}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDeleteView(sv.id, sv.version)}
                      aria-label={`Ansicht ${sv.name} löschen`}
                      className="flex h-7 w-7 shrink-0 items-center justify-center rounded text-[var(--op-muted)] opacity-0 transition-opacity hover:bg-[var(--op-negative-soft)] hover:text-[var(--op-negative)] focus:opacity-100 group-hover:opacity-100"
                    >
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                    </button>
                  </div>
                );
              })}
            </div>
          </div>
        </div>

        {/* Navigation links */}
        <nav className="flex-1 space-y-0.5 overflow-y-auto p-3" aria-label="Bereiche">
          {NAV_ITEMS.map((item) => {
            const Icon = item.icon;
            const active = pathname === item.to || (item.to === '/positions' && pathname.startsWith('/positions/'));
            return (
              <Link
                key={item.to}
                to={item.to}
                search={navSearch}
                aria-current={active ? 'page' : undefined}
                className={cn(
                  'flex min-h-[40px] items-center justify-between gap-2.5 rounded-[6px] px-2.5 py-2 text-[13.5px] font-medium transition-colors',
                  active
                    ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                    : 'text-[var(--op-muted)] hover:bg-[var(--op-surface-subtle)] hover:text-[var(--op-text)]',
                )}
              >
                <span className="flex items-center gap-2.5 truncate">
                  <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
                  <span className="truncate">{item.label}</span>
                </span>
                {item.badge && (
                  <span className="rounded bg-[var(--op-warning-soft)] px-1.5 py-0.5 text-[10px] font-semibold text-[var(--op-warning)]">
                    {item.badge}
                  </span>
                )}
              </Link>
            );
          })}
        </nav>

        {/* Theme switcher footer */}
        <div className="border-t border-[var(--op-divider)] p-3">
          <div className="mb-1.5 px-1 text-[11px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
            Darstellung
          </div>
          <ThemeToggleGroup mode={mode} setMode={setMode} />
          <div className="mt-3 flex items-center justify-between gap-2 border-t border-[var(--op-divider)]/60 pt-2.5">
            <span className="truncate px-1 text-[11px] text-[var(--op-muted)]">{auth.username ?? 'owner'}</span>
            <button
              type="button"
              onClick={() => void handleLogout()}
              className="inline-flex min-h-[32px] items-center gap-1.5 rounded-[6px] px-2 text-[12px] font-medium text-[var(--op-muted)] transition-colors hover:bg-[var(--op-surface-subtle)] hover:text-[var(--op-text)]"
            >
              <LogOut className="h-3.5 w-3.5" aria-hidden="true" />
              Abmelden
            </button>
          </div>
        </div>
      </aside>

      {/* Mobile & Tablet top bar (< 1200px) */}
      <header className="sticky top-0 z-30 flex items-center justify-between gap-2 border-b border-[var(--op-divider)] bg-[var(--op-surface)]/95 px-3 py-2 backdrop-blur min-[1200px]:hidden">
        <div className="flex items-center gap-2">
          <button
            ref={triggerRef}
            type="button"
            onClick={() => setDrawerOpen(true)}
            aria-label="Menü öffnen"
            aria-expanded={drawerOpen}
            className="flex h-11 w-11 items-center justify-center rounded-[6px] border border-[var(--op-divider)] text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)]"
          >
            <Menu className="h-5 w-5" aria-hidden="true" />
          </button>
          <span className="text-[15px] font-bold tracking-[-0.02em]">OpenPortfolio</span>
        </div>

        {/* Inline compact scope selector for mobile/tablet */}
        <div role="group" aria-label="Portfolio-Kontext" className="flex items-center rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-surface-subtle)] p-0.5">
          {SCOPES.map((sc) => {
            const active = scope === sc.id;
            return (
              <button
                key={sc.id}
                type="button"
                onClick={() => onScopeChange(sc.id)}
                aria-pressed={active}
                className={cn(
                  'min-h-[34px] rounded-[5px] px-2.5 text-[12px] font-medium transition-colors',
                  active
                    ? 'bg-[var(--op-surface)] text-[var(--op-accent)] shadow-xs'
                    : 'text-[var(--op-muted)] hover:text-[var(--op-text)]',
                )}
              >
                {sc.short}
              </button>
            );
          })}
        </div>
      </header>

      {/* Mobile/Tablet focus-trapped Drawer */}
      <AnimatePresence>
        {drawerOpen && (
          <div className="fixed inset-0 z-50 min-[1200px]:hidden" role="dialog" aria-modal="true" aria-label="Navigationsmenü">
            <motion.div
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
              transition={{ duration: 0.16 }}
              onClick={() => {
                setDrawerOpen(false);
                triggerRef.current?.focus();
              }}
              className="fixed inset-0 bg-black/50 backdrop-blur-[1px]"
            />
            <motion.div
              initial={{ x: -280 }}
              animate={{ x: 0 }}
              exit={{ x: -280 }}
              transition={{ duration: 0.2, ease: 'easeOut' }}
              className="fixed inset-y-0 left-0 flex w-[272px] max-w-[85vw] flex-col border-r border-[var(--op-divider)] bg-[var(--op-surface)] shadow-xl"
            >
              <div className="flex items-center justify-between border-b border-[var(--op-divider)] px-4 py-3">
                <span className="text-[15px] font-bold">OpenPortfolio</span>
                <button
                  ref={closeBtnRef}
                  type="button"
                  onClick={() => {
                    setDrawerOpen(false);
                    triggerRef.current?.focus();
                  }}
                  aria-label="Menü schließen"
                  className="flex h-11 w-11 items-center justify-center rounded-[6px] text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)]"
                >
                  <X className="h-5 w-5" aria-hidden="true" />
                </button>
              </div>
              <nav className="flex-1 space-y-1 overflow-y-auto p-3" aria-label="Mobile Navigation">
                {NAV_ITEMS.map((item) => {
                  const Icon = item.icon;
                  const active = pathname === item.to;
                  return (
                    <Link
                      key={item.to}
                      to={item.to}
                      search={navSearch}
                      className={cn(
                        'flex min-h-[44px] items-center justify-between rounded-[6px] px-3 text-[14px] font-medium',
                        active
                          ? 'bg-[var(--op-accent-soft)] text-[var(--op-accent)]'
                          : 'text-[var(--op-text)] hover:bg-[var(--op-surface-subtle)]',
                      )}
                    >
                      <span className="flex items-center gap-3">
                        <Icon className="h-4.5 w-4.5" aria-hidden="true" />
                        {item.label}
                      </span>
                      {item.badge && (
                        <span className="rounded bg-[var(--op-warning-soft)] px-1.5 py-0.5 text-[11px] font-semibold text-[var(--op-warning)]">
                          {item.badge}
                        </span>
                      )}
                    </Link>
                  );
                })}
              </nav>
              <div className="border-t border-[var(--op-divider)] p-3">
                <div className="mb-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--op-muted)]">
                  Darstellung
                </div>
                <ThemeToggleGroup mode={mode} setMode={setMode} />
                <div className="mt-3 flex items-center justify-between gap-2 border-t border-[var(--op-divider)]/60 pt-2.5">
                  <span className="truncate px-1 text-[11px] text-[var(--op-muted)]">{auth.username ?? 'owner'}</span>
                  <button
                    type="button"
                    onClick={() => void handleLogout()}
                    className="inline-flex min-h-[36px] items-center gap-1.5 rounded-[6px] px-2 text-[12.5px] font-medium text-[var(--op-muted)] hover:bg-[var(--op-surface-subtle)] hover:text-[var(--op-text)]"
                  >
                    <LogOut className="h-4 w-4" aria-hidden="true" />
                    Abmelden
                  </button>
                </div>
              </div>
            </motion.div>
          </div>
        )}
      </AnimatePresence>

      {/* Main Content Area (capped at 1728px on ultrawide 1920/2560 per design-tokens.json) */}
      <div className="min-[1200px]:pl-[224px]">
        <main className="mx-auto max-w-[1728px] px-4 pb-24 pt-4 md:px-6 md:pb-10 md:pt-6">
          {/* Global context & provenance strip */}
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2 text-[12px] text-[var(--op-muted)]">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-semibold text-[var(--op-text)]">{activeSummary.label}</span>
              <span aria-hidden="true">·</span>
              <span>{activeSummary.subtitle}</span>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge variant={syntheticMode ? 'accent' : 'neutral'}>
                {syntheticMode ? 'Live Go-API · Synthetischer Testbestand' : `Live Go-API · ${timezone}`}
              </StatusBadge>
              <label className="inline-flex items-center gap-1.5 text-[12px] text-[var(--op-muted)]">
                <span>Stichtag</span>
                <input
                  type="date"
                  aria-label="Bewertungsstichtag"
                  value={asOf}
                  onChange={(e) => {
                    if (e.target.value) setAsOf(e.target.value);
                  }}
                  className="h-[26px] rounded-[5px] border border-[var(--op-divider)] bg-[var(--op-surface)] px-1.5 text-[12px] font-medium tabular-nums text-[var(--op-text)]"
                />
              </label>
              <span className="sr-only tabular-nums">Stichtag {formatDateAT(asOf)}</span>
              {isHistorical && (
                <button
                  type="button"
                  onClick={resetAsOf}
                  className="rounded-[5px] border border-[var(--op-divider)] px-2 py-0.5 text-[11px] font-medium text-[var(--op-accent)] hover:bg-[var(--op-accent-soft)]"
                >
                  Aktuell
                </button>
              )}
            </div>
          </div>

          {children}
        </main>
      </div>

      {/* Custom Portfolio View creation modal */}
      <AnimatePresence>
        {viewModalOpen && (
          <div
            className="fixed inset-0 z-50 flex items-center justify-center p-4"
            role="dialog"
            aria-modal="true"
            aria-labelledby="new-view-title"
          >
            <motion.div
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
              onClick={() => setViewModalOpen(false)}
              className="fixed inset-0 bg-black/55 backdrop-blur-[1px]"
            />
            <motion.form
              initial={{ opacity: 0, scale: 0.96, y: 8 }}
              animate={{ opacity: 1, scale: 1, y: 0 }}
              exit={{ opacity: 0, scale: 0.96, y: 8 }}
              transition={{ duration: 0.16 }}
              onSubmit={(e) => void handleCreateView(e)}
              className="relative z-10 w-full max-w-md rounded-[12px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-5 shadow-2xl"
            >
              <div className="flex items-center justify-between gap-2">
                <h2 id="new-view-title" className="text-[16px] font-bold">
                  Neue Portfolioansicht erstellen
                </h2>
                <button
                  type="button"
                  onClick={() => setViewModalOpen(false)}
                  aria-label="Dialog schließen"
                  className="flex h-8 w-8 items-center justify-center rounded-[6px] text-[var(--op-muted)] hover:bg-[var(--op-surface-subtle)]"
                >
                  <X className="h-4 w-4" aria-hidden="true" />
                </button>
              </div>
              <p className="mt-1 text-[12.5px] text-[var(--op-muted)]">
                Kombiniere beliebige Konten dedupliziert. Flatex-Kreditsicherheiten bleiben stets strikt auf Flatex begrenzt.
              </p>

              <div className="mt-4 space-y-3">
                <div>
                  <label htmlFor="custom-view-name" className="mb-1 block text-[12.5px] font-medium">
                    Name der Ansicht
                  </label>
                  <input
                    id="custom-view-name"
                    type="text"
                    required
                    value={newViewName}
                    onChange={(e) => setNewViewName(e.target.value)}
                    placeholder="z. B. Langfrist-ETFs + Bitcoin"
                    className="min-h-[38px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 text-[13.5px]"
                  />
                </div>

                <div>
                  <div className="mb-1.5 text-[12.5px] font-medium">Konten auswählen</div>
                  <div className="max-h-64 space-y-1.5 overflow-y-auto rounded-[8px] border border-[var(--op-divider)] bg-[var(--op-bg)] p-2">
                    {allAccounts.map((a) => {
                      const checked = selectedAcctIds.includes(a.id);
                      return (
                        <label
                          key={a.id}
                          className="flex cursor-pointer items-center justify-between gap-2 rounded-[6px] px-2 py-1.5 text-[13px] hover:bg-[var(--op-surface-subtle)]"
                        >
                          <span className="flex items-center gap-2 min-w-0">
                            <input
                              type="checkbox"
                              checked={checked}
                              onChange={() => toggleAcctSelection(a.id)}
                              className="h-4 w-4 rounded accent-[var(--op-accent)]"
                            />
                            <span className="truncate font-medium">{a.name}</span>
                          </span>
                          <StatusBadge variant={a.provider === 'COINBASE' ? 'neutral' : 'accent'}>
                            {a.provider}
                          </StatusBadge>
                        </label>
                      );
                    })}
                  </div>
                </div>
              </div>

              {createViewMut.isError && (
                <p role="alert" className="mt-2 text-[12.5px] text-[var(--op-negative)]">
                  {(createViewMut.error as Error).message}
                </p>
              )}

              <div className="mt-5 flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => setViewModalOpen(false)}
                  className="min-h-[38px] rounded-[6px] border border-[var(--op-divider)] px-3.5 text-[13px] font-medium hover:bg-[var(--op-surface-subtle)]"
                >
                  Abbrechen
                </button>
                <button
                  type="submit"
                  disabled={!newViewName.trim() || selectedAcctIds.length === 0 || createViewMut.isPending}
                  className="min-h-[38px] rounded-[6px] bg-[#2563EB] px-4 text-[13px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-45"
                >
                  {createViewMut.isPending ? 'Speichere…' : 'Ansicht speichern'}
                </button>
              </div>
            </motion.form>
          </div>
        )}
      </AnimatePresence>

      {/* Mobile Bottom Navigation Bar (< 768px): 4 primary targets + Mehr */}
      <nav
        aria-label="Primärnavigation Mobil"
        className="fixed inset-x-0 bottom-0 z-30 flex items-center justify-around border-t border-[var(--op-divider)] bg-[var(--op-surface)]/95 px-1 py-1 backdrop-blur md:hidden"
      >
        {NAV_ITEMS.filter((i) => i.primaryMobile).map((item) => {
          const Icon = item.icon;
          const active = pathname === item.to || (item.to === '/positions' && pathname.startsWith('/positions/'));
          return (
            <Link
              key={item.to}
              to={item.to}
              search={navSearch}
              className={cn(
                'flex min-h-[44px] min-w-[60px] flex-col items-center justify-center gap-0.5 rounded-[6px] px-2 text-[11px] font-medium',
                active ? 'text-[var(--op-accent)]' : 'text-[var(--op-muted)]',
              )}
            >
              <Icon className="h-4.5 w-4.5" aria-hidden="true" />
              <span>{item.shortLabel}</span>
            </Link>
          );
        })}
        <button
          type="button"
          onClick={() => setDrawerOpen(true)}
          aria-label="Mehr Bereiche öffnen"
          className="flex min-h-[44px] min-w-[60px] flex-col items-center justify-center gap-0.5 rounded-[6px] px-2 text-[11px] font-medium text-[var(--op-muted)]"
        >
          <Menu className="h-4.5 w-4.5" aria-hidden="true" />
          <span>Mehr</span>
        </button>
      </nav>
    </div>
  );
}

function ThemeToggleGroup({ mode, setMode }: { mode: ThemeMode; setMode: (m: ThemeMode) => void }) {
  const options: { id: ThemeMode; label: string; icon: React.ComponentType<{ className?: string }> }[] = [
    { id: 'system', label: 'System', icon: Monitor },
    { id: 'light', label: 'Hell', icon: Sun },
    { id: 'dark', label: 'Dunkel', icon: Moon },
  ];
  return (
    <div role="group" aria-label="Theme wählen" className="grid grid-cols-3 gap-1 rounded-[6px] bg-[var(--op-surface-subtle)] p-1">
      {options.map((opt) => {
        const Icon = opt.icon;
        const active = mode === opt.id;
        return (
          <button
            key={opt.id}
            type="button"
            onClick={() => setMode(opt.id)}
            aria-pressed={active}
            className={cn(
              'flex min-h-[34px] items-center justify-center gap-1 rounded-[5px] px-2 text-[12px] font-medium transition-colors',
              active
                ? 'bg-[var(--op-surface)] text-[var(--op-accent)] shadow-xs'
                : 'text-[var(--op-muted)] hover:text-[var(--op-text)]',
            )}
          >
            <Icon className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{opt.label}</span>
          </button>
        );
      })}
    </div>
  );
}
