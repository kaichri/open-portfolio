import {
  createRootRoute,
  createRoute,
  createRouter,
  Navigate,
  Outlet,
  useNavigate,
  useRouterState,
  useSearch,
} from '@tanstack/react-router';
import type { PortfolioScope } from '@/lib/api';
import { useAuth } from '@/lib/auth';
import { isValidISODate, ValuationDateProvider } from '@/lib/valuationDate';
import { AppShell } from '@/components/layout/AppShell';
import { LoginPage } from '@/pages/LoginPage';
import { OverviewPage } from '@/pages/OverviewPage';
import { PositionsPage } from '@/pages/PositionsPage';
import { PositionDetailPage } from '@/pages/PositionDetailPage';
import { AllocationPage } from '@/pages/AllocationPage';
import { ActivityPage } from '@/pages/ActivityPage';
import { IncomePage } from '@/pages/IncomePage';
import { ImportsPage } from '@/pages/ImportsPage';
import { IntegrationsPage } from '@/pages/IntegrationsPage';
import { FinancingPage } from '@/pages/FinancingPage';

interface GlobalSearch {
  scope: PortfolioScope;
  assetClass?: string;
  asOf?: string;
  facilityId?: string;
  next?: string;
  reason?: string;
}

function validateScope(raw: unknown): PortfolioScope {
  if (raw === 'flatex' || raw === 'coinbase' || raw === 'all') return raw;
  if (typeof raw === 'string' && raw.startsWith('view:') && raw.length > 5) {
    return raw as PortfolioScope;
  }
  return 'all';
}

const rootRoute = createRootRoute({
  validateSearch: (search: Record<string, unknown>): GlobalSearch => ({
    scope: validateScope(search.scope),
    assetClass: typeof search.assetClass === 'string' ? search.assetClass : undefined,
    asOf: isValidISODate(search.asOf) ? search.asOf : undefined,
    facilityId: typeof search.facilityId === 'string' && search.facilityId.trim() !== '' ? search.facilityId.trim() : undefined,
    next: typeof search.next === 'string' ? search.next : undefined,
    reason: search.reason === 'expired' ? 'expired' : undefined,
  }),
  component: RootLayout,
});

function AuthLoadingScreen() {
  return (
    <main
      role="status"
      className="flex min-h-screen items-center justify-center bg-[var(--op-bg)] text-[13px] text-[var(--op-muted)]"
    >
      Sitzung wird geprüft…
    </main>
  );
}

function RootLayout() {
  const auth = useAuth();
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const { scope, asOf } = useSearch({ from: rootRoute.id });
  const navigate = useNavigate();

  const onScopeChange = (next: PortfolioScope) => {
    void navigate({
      to: '.',
      search: (prev) => ({ ...prev, scope: next }),
    });
  };

  const onAsOfChange = (next?: string) => {
    void navigate({
      to: '.',
      search: (prev) => ({ ...prev, asOf: next }),
    });
  };

  if (pathname === '/login') {
    return <Outlet />;
  }
  if (auth.status === 'loading') {
    return <AuthLoadingScreen />;
  }
  if (auth.status === 'unauthenticated') {
    const current =
      typeof window !== 'undefined' ? window.location.pathname + window.location.search : '/overview?scope=all';
    return (
      <Navigate
        to="/login"
        search={{ scope: 'all', next: current, reason: auth.expired ? 'expired' : undefined }}
        replace
      />
    );
  }

  return (
    <ValuationDateProvider urlAsOf={asOf} onUrlAsOfChange={onAsOfChange}>
      <AppShell scope={scope} onScopeChange={onScopeChange}>
        <Outlet />
      </AppShell>
    </ValuationDateProvider>
  );
}

interface LoginSearch {
  next?: string;
  reason?: string;
}

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/login',
  validateSearch: (search: Record<string, unknown>): LoginSearch => ({
    next: typeof search.next === 'string' ? search.next : undefined,
    reason: search.reason === 'expired' ? 'expired' : undefined,
  }),
  component: function LoginRouteComponent() {
    const search = loginRoute.useSearch();
    return <LoginPage next={search.next} reason={search.reason} />;
  },
});

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  component: () => <Navigate to="/overview" search={{ scope: 'all' }} replace />,
});

const overviewRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/overview',
  component: function OverviewRouteComponent() {
    const { scope, facilityId } = useSearch({ from: rootRoute.id });
    const navigate = useNavigate();
    const onFacilityChange = (next?: string) => {
      void navigate({
        to: '.',
        search: (prev) => ({ ...prev, facilityId: next || undefined }),
      });
    };
    return <OverviewPage scope={scope} facilityId={facilityId} onFacilityChange={onFacilityChange} />;
  },
});

const positionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/positions',
  component: function PositionsRouteComponent() {
    const { scope, assetClass } = useSearch({ from: rootRoute.id });
    return <PositionsPage scope={scope} initialAssetClass={assetClass} />;
  },
});

const positionDetailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/positions/$instrumentId',
  component: function PositionDetailRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    const { instrumentId } = positionDetailRoute.useParams();
    return <PositionDetailPage instrumentId={instrumentId} scope={scope} />;
  },
});

const allocationRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/allocation',
  component: function AllocationRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    return <AllocationPage scope={scope} />;
  },
});

const activityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/activity',
  component: function ActivityRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    return <ActivityPage scope={scope} />;
  },
});

const incomeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/income',
  component: function IncomeRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    return <IncomePage scope={scope} />;
  },
});

const importsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/imports',
  component: function ImportsRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    return <ImportsPage scope={scope} />;
  },
});

const integrationsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/integrations',
  component: function IntegrationsRouteComponent() {
    const { scope } = useSearch({ from: rootRoute.id });
    return <IntegrationsPage scope={scope} />;
  },
});

const financingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/financing',
  component: function FinancingRouteComponent() {
    const { scope, facilityId } = useSearch({ from: rootRoute.id });
    const navigate = useNavigate();
    const onFacilityChange = (next?: string) => {
      void navigate({
        to: '.',
        search: (prev) => ({ ...prev, facilityId: next || undefined }),
      });
    };
    return <FinancingPage scope={scope} facilityId={facilityId} onFacilityChange={onFacilityChange} />;
  },
});

const routeTree = rootRoute.addChildren([
  loginRoute,
  indexRoute,
  overviewRoute,
  positionsRoute,
  positionDetailRoute,
  allocationRoute,
  activityRoute,
  incomeRoute,
  importsRoute,
  integrationsRoute,
  financingRoute,
]);

export const router = createRouter({
  routeTree,
  defaultPreload: 'intent',
});

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router;
  }
}
