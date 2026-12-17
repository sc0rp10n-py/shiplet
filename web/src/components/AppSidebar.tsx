import { useQuery } from "@tanstack/react-query";
import { Link, useRouterState } from "@tanstack/react-router";
import { ChevronsUpDown, Download, LayoutGrid, LogOut, Search, Server, Users, UserRound } from "lucide-react";
import { useMemo, useState } from "react";
import { Logo } from "@/components/Logo";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarInput,
  SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarRail, useSidebar,
} from "@/components/ui/sidebar";
import { api } from "@/lib/api";
import { isAdmin } from "@/lib/access";
import { projectsQuery, queryClient } from "@/lib/queries";
import type { StateUser } from "@/lib/types";
import { initials } from "@/lib/utils";

export function AppSidebar({ user }: { user: StateUser | undefined }) {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const { isMobile, setOpenMobile } = useSidebar();
  const projects = useQuery(projectsQuery);
  const [search, setSearch] = useState("");
  const admin = isAdmin(user);
  const closeMobile = () => {
    if (isMobile) setOpenMobile(false);
  };

  const shown = useMemo(() => {
    const q = search.trim().toLowerCase();
    const list = projects.data ?? [];
    return q ? list.filter((p) => p.slug.toLowerCase().includes(q) || p.repoFullName.toLowerCase().includes(q)) : list;
  }, [projects.data, search]);

  const onProject = (slug: string) => path === `/p/${slug}` || path.startsWith(`/p/${slug}/`);

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton size="lg" asChild tooltip="Shiplet">
              <Link to="/" aria-label="Shiplet home" onClick={closeMobile}>
                <Logo className="[&>svg]:shrink-0" />
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>

      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupLabel>Projects</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton asChild isActive={path === "/"} tooltip="All projects">
                  <Link to="/" onClick={closeMobile}>
                    <LayoutGrid aria-hidden />
                    <span>All projects</span>
                  </Link>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
            <div className="relative mt-2 group-data-[collapsible=icon]:hidden">
              <Search className="pointer-events-none absolute top-1/2 left-2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
              <SidebarInput
                type="search"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="Find a project"
                aria-label="Find a project"
                className="pl-8"
              />
            </div>
            <SidebarMenu className="mt-1 group-data-[collapsible=icon]:hidden">
              {projects.isPending ? (
                <li className="px-2 py-1.5 text-xs text-muted-foreground">Loading projects</li>
              ) : shown.length === 0 ? (
                <li className="px-2 py-1.5 text-xs text-muted-foreground">{search ? "No project matches." : "No projects yet."}</li>
              ) : (
                shown.map((p) => (
                  <SidebarMenuItem key={p.slug}>
                    <SidebarMenuButton asChild isActive={onProject(p.slug)}>
                      <Link to="/p/$slug" params={{ slug: p.slug }} onClick={closeMobile}>
                        <span className="truncate">{p.slug}</span>
                      </Link>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))
              )}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>

        <SidebarGroup>
          <SidebarGroupLabel>Manage</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              {admin && (
                <SidebarMenuItem>
                  <SidebarMenuButton asChild isActive={path.startsWith("/import")} tooltip="Import">
                    <Link to="/import" onClick={closeMobile}>
                      <Download aria-hidden />
                      <span>Import</span>
                    </Link>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              )}
              <SidebarMenuItem>
                <SidebarMenuButton asChild isActive={path.startsWith("/server")} tooltip="Server">
                  <Link to="/server" onClick={closeMobile}>
                    <Server aria-hidden />
                    <span>Server</span>
                  </Link>
                </SidebarMenuButton>
              </SidebarMenuItem>
              {admin && (
                <SidebarMenuItem>
                  <SidebarMenuButton asChild isActive={path.startsWith("/users")} tooltip="People">
                    <Link to="/users" onClick={closeMobile}>
                      <Users aria-hidden />
                      <span>People</span>
                    </Link>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              )}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>

      <SidebarFooter>{user && <UserMenu user={user} onNavigate={closeMobile} />}</SidebarFooter>
      <SidebarRail />
    </Sidebar>
  );
}

const roleLabel = { owner: "Owner", admin: "Admin", developer: "Developer" } as const;

function UserMenu({ user, onNavigate }: { user: StateUser; onNavigate: () => void }) {
  const { isMobile } = useSidebar();
  const avatar = (
    <Avatar className="size-8 rounded-lg">
      {user.avatarUrl && <AvatarImage src={user.avatarUrl} alt="" />}
      <AvatarFallback className="rounded-lg text-xs">{initials(user.login)}</AvatarFallback>
    </Avatar>
  );
  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent" aria-label={`Account menu for ${user.login}`}>
              {avatar}
              <div className="grid flex-1 text-left text-sm leading-tight">
                <span className="truncate font-medium">{user.login}</span>
                <span className="truncate text-xs text-muted-foreground">{roleLabel[user.role]}</span>
              </div>
              <ChevronsUpDown className="ml-auto size-4" aria-hidden />
            </SidebarMenuButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent className="w-(--radix-dropdown-menu-trigger-width) min-w-56" side={isMobile ? "bottom" : "right"} align="end" sideOffset={4}>
            <DropdownMenuLabel className="flex items-center gap-2 p-1.5 font-normal">
              {avatar}
              <div className="grid flex-1 text-left text-sm leading-tight">
                <span className="truncate font-medium">{user.login}</span>
                <span className="truncate text-xs text-muted-foreground">
                  {roleLabel[user.role]}
                  {user.role === "developer" && !user.allProjects ? " · assigned projects" : ""}
                </span>
              </div>
            </DropdownMenuLabel>
            <DropdownMenuSeparator />
            <DropdownMenuItem asChild>
              <Link to="/account" onClick={onNavigate}>
                <UserRound aria-hidden /> Account
              </Link>
            </DropdownMenuItem>
            <DropdownMenuItem
              onSelect={async () => {
                await api.post("/logout");
                await queryClient.invalidateQueries({ queryKey: ["state"] });
              }}
            >
              <LogOut aria-hidden /> Sign out
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  );
}
