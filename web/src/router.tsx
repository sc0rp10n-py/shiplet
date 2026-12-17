import { useQuery } from "@tanstack/react-query";
import {
  createRootRouteWithContext, createRoute, createRouter, lazyRouteComponent, Outlet, useRouterState, type ErrorComponentProps,
} from "@tanstack/react-router";
import { Shell } from "@/components/Shell";
import { Button } from "@/components/ui/button";
import { ErrorState, Skeleton } from "@/components/ui/misc";
import { queryClient, stateQuery } from "@/lib/queries";
import { Toaster } from "@/lib/toast";
import { Start } from "@/pages/start";

function Root() {
  const state = useQuery(stateQuery);
  const publicPage = useRouterState({ select: (s) => s.location.pathname.replace(/\/+$/, "") === "/invite" });
  // The invite page is for people who are not signed in yet, so it skips the login gate and the shell.
  if (publicPage) {
    return (
      <div className="mx-auto max-w-md px-5 py-16">
        <Outlet />
        <Toaster />
      </div>
    );
  }
  if (state.isPending) {
    return (
      <div className="mx-auto max-w-md px-5 py-20" role="status" aria-label="Loading">
        <Skeleton className="h-6 w-28" />
        <Skeleton className="mt-10 h-8 w-64" />
        <Skeleton className="mt-3 h-4 w-full" />
      </div>
    );
  }
  if (state.isError) {
    return (
      <div className="mx-auto max-w-md px-5 py-20">
        <ErrorState error={state.error} onRetry={() => void state.refetch()} />
      </div>
    );
  }
  if (state.data.phase !== "ready") return <Start state={state.data} />;
  return <Shell state={state.data} />;
}

function RouteError({ error, reset }: ErrorComponentProps) {
  return (
    <div className="flex flex-col items-start gap-3">
      <ErrorState error={error} />
      <Button onClick={reset}>Try again</Button>
    </div>
  );
}

const PageSkeleton = () => (
  <div className="flex flex-col gap-3" role="status" aria-label="Loading">
    <Skeleton className="h-7 w-48" />
    <Skeleton className="h-24 w-full" />
    <Skeleton className="h-24 w-full" />
  </div>
);

const rootRoute = createRootRouteWithContext<{ queryClient: typeof queryClient }>()({
  component: Root,
  errorComponent: RouteError,
  pendingComponent: PageSkeleton,
  notFoundComponent: () => <p className="text-muted-foreground">That page does not exist.</p>,
});

const envSearch = (s: Record<string, unknown>): { env?: "dev" } => (s.env === "dev" ? { env: "dev" } : {});

const index = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  component: lazyRouteComponent(() => import("@/pages/projects"), "ProjectsPage"),
});
const importRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/import",
  validateSearch: (s: Record<string, unknown>): { repo?: number } => {
    const n = Number(s.repo);
    return Number.isInteger(n) && n > 0 ? { repo: n } : {};
  },
  component: lazyRouteComponent(() => import("@/pages/import"), "ImportPage"),
});
const server = createRoute({
  getParentRoute: () => rootRoute,
  path: "/server",
  component: lazyRouteComponent(() => import("@/pages/server"), "ServerPage"),
});
const users = createRoute({
  getParentRoute: () => rootRoute,
  path: "/users",
  component: lazyRouteComponent(() => import("@/pages/users"), "UsersPage"),
});
const account = createRoute({
  getParentRoute: () => rootRoute,
  path: "/account",
  component: lazyRouteComponent(() => import("@/pages/account"), "AccountPage"),
});
const invite = createRoute({
  getParentRoute: () => rootRoute,
  path: "/invite",
  component: lazyRouteComponent(() => import("@/pages/invite"), "InvitePage"),
});
const deployment = createRoute({
  getParentRoute: () => rootRoute,
  path: "/deployments/$id",
  params: { parse: (p) => ({ id: Number(p.id) }), stringify: (p) => ({ id: String(p.id) }) },
  component: lazyRouteComponent(() => import("@/pages/deployment"), "DeploymentPage"),
});

const project = createRoute({
  getParentRoute: () => rootRoute,
  path: "/p/$slug",
  validateSearch: envSearch,
  component: lazyRouteComponent(() => import("@/pages/project/layout"), "ProjectLayout"),
});
const overview = createRoute({
  getParentRoute: () => project,
  path: "/",
  component: lazyRouteComponent(() => import("@/pages/project/overview"), "OverviewTab"),
});
const deployments = createRoute({
  getParentRoute: () => project,
  path: "deployments",
  component: lazyRouteComponent(() => import("@/pages/project/deployments"), "DeploymentsTab"),
});
const envVars = createRoute({
  getParentRoute: () => project,
  path: "env",
  component: lazyRouteComponent(() => import("@/pages/project/env"), "EnvTab"),
});
const domains = createRoute({
  getParentRoute: () => project,
  path: "domains",
  component: lazyRouteComponent(() => import("@/pages/project/domains"), "DomainsTab"),
});
const services = createRoute({
  getParentRoute: () => project,
  path: "services",
  component: lazyRouteComponent(() => import("@/pages/project/services"), "ServicesTab"),
});
const settings = createRoute({
  getParentRoute: () => project,
  path: "settings",
  component: lazyRouteComponent(() => import("@/pages/project/settings"), "SettingsTab"),
});
const serviceDetail = createRoute({
  getParentRoute: () => project,
  path: "services/$serviceId",
  params: { parse: (p) => ({ serviceId: Number(p.serviceId) }), stringify: (p) => ({ serviceId: String(p.serviceId) }) },
  component: lazyRouteComponent(() => import("@/pages/project/service-detail"), "ServiceDetail"),
});

const routeTree = rootRoute.addChildren([
  index, importRoute, server, users, account, invite, deployment,
  project.addChildren([overview, deployments, envVars, domains, services, serviceDetail, settings]),
]);

export const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: "intent",
  defaultPendingMs: 200,
  scrollRestoration: true,
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
