import {
  createRootRoute,
  createRoute,
  createRouter,
  Navigate,
  Outlet,
  useNavigate,
  useSearch,
} from '@tanstack/react-router';
import type { PortfolioScope } from '@/lib/api';
import { isValidISODate, ValuationDateProvider } from '@/lib/valuationDate';
import { AppShell } from '@/components/layout/AppShell';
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
  }),
  component: RootLayout,
});

function RootLayout() {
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

  return (
    <ValuationDateProvider urlAsOf={asOf} onUrlAsOfChange={onAsOfChange}>
      <AppShell scope={scope} onScopeChange={onScopeChange}>
        <Outlet />
      </AppShell>
    </ValuationDateProvider>
  );
}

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
