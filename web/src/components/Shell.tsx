import { useQuery } from "@tanstack/react-query";
import { Link, Outlet, useRouterState } from "@tanstack/react-router";
import { Moon, Sun } from "lucide-react";
import { Fragment } from "react";
import { AppSidebar } from "@/components/AppSidebar";
import { Breadcrumb, BreadcrumbItem, BreadcrumbLink, BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator } from "@/components/ui/breadcrumb";
import { Button } from "@/components/ui/button";
import { Notice } from "@/components/ui/misc";
import { Separator } from "@/components/ui/separator";
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar";
import { useEventStream } from "@/hooks/useEventStream";
import { serverQuery } from "@/lib/queries";
import { Toaster } from "@/lib/toast";
import { toggleTheme, useTheme } from "@/lib/theme";
import type { State } from "@/lib/types";

type CrumbTo = { to: "/" } | { to: "/p/$slug"; slug: string } | { to: "/p/$slug/services"; slug: string };
interface Crumb {
  label: string;
  /** Where the crumb links. Omitted on the last crumb, which is the current page. */
  link?: CrumbTo;
}

function CrumbLink({ link, children }: { link: CrumbTo; children: string }) {
  return (
    <BreadcrumbLink asChild>
      {link.to === "/" ? (
        <Link to="/">{children}</Link>
      ) : link.to === "/p/$slug" ? (
        <Link to="/p/$slug" params={{ slug: link.slug }}>{children}</Link>
      ) : (
        <Link to="/p/$slug/services" params={{ slug: link.slug }}>{children}</Link>
      )}
    </BreadcrumbLink>
  );
}

const tabLabels: Record<string, string> = {
  deployments: "Deployments",
  env: "Environment variables",
  domains: "Domains",
  services: "Services",
  settings: "Settings",
};

/** Breadcrumb trail from the URL path, for example /p/shop/env -> Projects / shop / Environment variables. */
export function crumbsFor(path: string): Crumb[] {
  const parts = path.split("/").filter(Boolean).map(decodeURIComponent);
  const [first, second, third, fourth] = parts;
  if (!first) return [{ label: "Projects" }];
  if (first === "p" && second) {
    const crumbs: Crumb[] = [{ label: "Projects", link: { to: "/" } }];
    if (!third) return [...crumbs, { label: second }];
    crumbs.push({ label: second, link: { to: "/p/$slug", slug: second } });
    if (third === "services" && fourth) return [...crumbs, { label: "Services", link: { to: "/p/$slug/services", slug: second } }, { label: "Service" }];
    return [...crumbs, { label: tabLabels[third] ?? third }];
  }
  if (first === "deployments" && second) return [{ label: "Projects", link: { to: "/" } }, { label: `Deployment #${second}` }];
  const names: Record<string, string> = { server: "Server", users: "People", account: "Account", import: "Import" };
  return [{ label: names[first] ?? first }];
}

function sidebarDefaultOpen(): boolean {
  return !document.cookie.split("; ").includes("sidebar_state=false");
}

export function Shell({ state }: { state: State }) {
  useEventStream(true);
  const theme = useTheme();
  const server = useQuery(serverQuery);
  const path = useRouterState({ select: (s) => s.location.pathname });
  const crumbs = crumbsFor(path);

  const problems: { key: string; title: string; text: string }[] = [];
  if (server.data && !server.data.workerOnline) {
    problems.push({ key: "worker", title: "The worker is offline", text: "Deploys, rollbacks and scheduled jobs wait until it is back. Sites that are already live keep running." });
  }
  if (server.data && !server.data.caddyRunning) {
    problems.push({ key: "caddy", title: "Caddy is not running", text: "Sites cannot be reached, and a deploy now would not go live. Start Caddy on the server." });
  }

  return (
    <SidebarProvider defaultOpen={sidebarDefaultOpen()}>
      <a href="#main" className="sr-only-focusable rounded bg-foreground px-3 py-1.5 text-background focus:fixed focus:left-2 focus:top-2 focus:z-50">
        Skip to content
      </a>
      <AppSidebar user={state.user} />
      <SidebarInset className="min-w-0">
        <header className="sticky top-0 z-30 flex h-12 shrink-0 items-center gap-2 border-b bg-background/95 px-4 backdrop-blur supports-[backdrop-filter]:bg-background/80">
          <SidebarTrigger className="-ml-1" />
          <Separator orientation="vertical" className="mr-1 data-[orientation=vertical]:h-4" />
          <Breadcrumb className="min-w-0">
            <BreadcrumbList className="flex-nowrap">
              {crumbs.map((c, i) => (
                <Fragment key={`${i}-${c.label}`}>
                  {i > 0 && <BreadcrumbSeparator />}
                  <BreadcrumbItem className="min-w-0">
                    {c.link ? (
                      <CrumbLink link={c.link}>{c.label}</CrumbLink>
                    ) : (
                      <BreadcrumbPage className="truncate">{c.label}</BreadcrumbPage>
                    )}
                  </BreadcrumbItem>
                </Fragment>
              ))}
            </BreadcrumbList>
          </Breadcrumb>
          <Button
            variant="ghost"
            size="icon"
            className="ml-auto shrink-0"
            onClick={toggleTheme}
            aria-label={theme === "dark" ? "Switch to light mode" : "Switch to dark mode"}
          >
            {theme === "dark" ? <Sun aria-hidden /> : <Moon aria-hidden />}
          </Button>
        </header>
        <div aria-live="polite" className="empty:hidden">
          {problems.map((p) => (
            <div key={p.key} className="border-b border-danger/40 bg-danger-bg">
              <div className="mx-auto max-w-6xl px-4 py-2">
                <Notice tone="danger" title={p.title} className="border-0 bg-transparent p-0" action={<Link to="/server" className="text-sm underline">Server status</Link>}>
                  {p.text}
                </Notice>
              </div>
            </div>
          ))}
        </div>
        <div id="main" tabIndex={-1} className="mx-auto w-full max-w-6xl flex-1 px-4 py-6 outline-none md:px-6">
          <Outlet />
        </div>
      </SidebarInset>
      <Toaster />
    </SidebarProvider>
  );
}
