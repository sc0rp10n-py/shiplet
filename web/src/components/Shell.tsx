import { useQuery } from "@tanstack/react-query";
import { Link, Outlet, useRouterState } from "@tanstack/react-router";
import { LogOut, Monitor, Moon, Sun } from "lucide-react";
import { Logo } from "@/components/Logo";
import { Toaster } from "@/lib/toast";
import { Button } from "@/components/ui/button";
import {
  DropdownContent, DropdownItem, DropdownLabel, DropdownMenu, DropdownRadioGroup, DropdownRadioItem, DropdownSeparator, DropdownTrigger,
} from "@/components/ui/menu";
import { Notice } from "@/components/ui/misc";
import { api } from "@/lib/api";
import { queryClient, serverQuery } from "@/lib/queries";
import { setTheme, useTheme, type Theme } from "@/lib/theme";
import type { State } from "@/lib/types";
import { useEventStream } from "@/hooks/useEventStream";

const navClass =
  "relative flex h-12 items-center px-1 text-[13px] text-muted hover:text-ink data-[status=active]:font-semibold data-[status=active]:text-ink data-[status=active]:after:absolute data-[status=active]:after:inset-x-0 data-[status=active]:after:bottom-0 data-[status=active]:after:h-0.5 data-[status=active]:after:bg-ink";

export function Shell({ state }: { state: State }) {
  useEventStream(true);
  const theme = useTheme();
  const server = useQuery(serverQuery);
  const onServer = useRouterState({ select: (s) => s.location.pathname.startsWith("/server") });
  const ThemeIcon = theme === "dark" ? Moon : theme === "light" ? Sun : Monitor;

  const problems: { key: string; title: string; text: string }[] = [];
  if (server.data && !server.data.workerOnline) {
    problems.push({ key: "worker", title: "The worker is offline", text: "Deploys, rollbacks and scheduled jobs wait until it is back. Sites that are already live keep running." });
  }
  if (server.data && !server.data.caddyRunning) {
    problems.push({ key: "caddy", title: "Caddy is not running", text: "Sites cannot be reached, and a deploy now would not go live. Start Caddy on the server." });
  }

  return (
    <div className="flex min-h-dvh flex-col">
      <a href="#main" className="sr-only-focusable rounded bg-ink px-3 py-1.5 text-bg focus:fixed focus:left-2 focus:top-2 focus:z-50">
        Skip to content
      </a>
      <header className="sticky top-0 z-30 border-b border-line bg-surface">
        <div className="mx-auto flex h-12 max-w-6xl items-center gap-5 px-4">
          <Link to="/" className="rounded-sm" aria-label="Shiplet home">
            <Logo />
          </Link>
          <nav aria-label="Main" className="flex items-center gap-4">
            <Link to="/" className={navClass} data-status={onServer ? "idle" : "active"} aria-current={onServer ? undefined : "page"}>
              Projects
            </Link>
            <Link to="/server" className={navClass} data-status={onServer ? "active" : "idle"} aria-current={onServer ? "page" : undefined}>
              Server
            </Link>
          </nav>
          <div className="ml-auto flex items-center gap-1">
            <DropdownMenu>
              <DropdownTrigger asChild>
                <Button variant="ghost" size="icon" aria-label={`Theme: ${theme}`}>
                  <ThemeIcon aria-hidden />
                </Button>
              </DropdownTrigger>
              <DropdownContent>
                <DropdownLabel>Theme</DropdownLabel>
                <DropdownRadioGroup value={theme} onValueChange={(v) => setTheme(v as Theme)}>
                  <DropdownRadioItem value="system">Match system</DropdownRadioItem>
                  <DropdownRadioItem value="light">Light</DropdownRadioItem>
                  <DropdownRadioItem value="dark">Dark</DropdownRadioItem>
                </DropdownRadioGroup>
              </DropdownContent>
            </DropdownMenu>
            {state.user && (
              <DropdownMenu>
                <DropdownTrigger asChild>
                  <Button variant="ghost" size="sm" className="gap-2 px-1.5" aria-label={`Account: ${state.user.login}`}>
                    {state.user.avatarUrl ? (
                      <img src={state.user.avatarUrl} alt="" width={20} height={20} className="size-5 rounded-full bg-subtle" />
                    ) : (
                      <span className="grid size-5 place-items-center rounded-full bg-subtle text-[11px] uppercase">{state.user.login?.[0]}</span>
                    )}
                    <span className="hidden sm:inline">{state.user.login}</span>
                  </Button>
                </DropdownTrigger>
                <DropdownContent>
                  <DropdownLabel>Signed in as {state.user.login}</DropdownLabel>
                  <DropdownSeparator />
                  <DropdownItem
                    onSelect={async () => {
                      await api.post("/logout");
                      await queryClient.invalidateQueries({ queryKey: ["state"] });
                    }}
                  >
                    <LogOut className="size-4" aria-hidden /> Sign out
                  </DropdownItem>
                </DropdownContent>
              </DropdownMenu>
            )}
          </div>
        </div>
      </header>
      <div aria-live="polite" className="empty:hidden">
        {problems.map((p) => (
          <div key={p.key} className="border-b border-danger/40 bg-danger-bg">
            <div className="mx-auto max-w-6xl px-4 py-2">
              <Notice tone="danger" title={p.title} className="border-0 bg-transparent p-0" action={<Link to="/server" className="text-[13px] underline">Server status</Link>}>
                {p.text}
              </Notice>
            </div>
          </div>
        ))}
      </div>
      <main id="main" className="mx-auto w-full max-w-6xl flex-1 px-4 py-6">
        <Outlet />
      </main>
      <Toaster />
    </div>
  );
}
