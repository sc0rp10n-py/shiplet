import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { Check, ChevronsUpDown, MoreHorizontal, Plus, X } from "lucide-react";
import { useMemo, useState, type FormEvent, type ReactNode } from "react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Avatar, AvatarFallback } from "@/components/ui/avatar";
import { Button } from "@/components/ui/button";
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Field, Input, RadioGroup, RadioItem } from "@/components/ui/form";
import { Label } from "@/components/ui/label";
import { Badge, CopyButton, EmptyState, ErrorState, Notice, PageHeader, Time } from "@/components/ui/misc";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Switch } from "@/components/ui/switch";
import { isAdmin, useMe } from "@/lib/access";
import { ApiError, errorMessage } from "@/lib/api";
import { peopleApi, projectsQuery, usersQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { Project, Role, User, UserInvite } from "@/lib/types";
import { cn, initials } from "@/lib/utils";

type Dialogs =
  | { kind: "add" }
  | { kind: "edit"; user: User }
  | { kind: "invite"; user: User }
  | { kind: "remove"; user: User }
  | { kind: "link"; invite: UserInvite; title: string }
  | null;

const roleLabel: Record<Role, string> = { owner: "Owner", admin: "Admin", developer: "Developer" };
const rank: Record<Role, number> = { owner: 0, admin: 1, developer: 2 };

export function UsersPage() {
  const me = useMe();
  if (!isAdmin(me)) {
    return (
      <>
        <PageHeader title="People" />
        <Notice tone="info" title="Only admins can manage people">Ask an admin if you need someone added or changed.</Notice>
      </>
    );
  }
  return <People meId={me!.id} />;
}

function People({ meId }: { meId: number }) {
  const users = useQuery(usersQuery);
  const projects = useQuery(projectsQuery);
  const [dialog, setDialog] = useState<Dialogs>(null);
  const names = useMemo(() => new Map((projects.data ?? []).map((p) => [p.id, p.slug])), [projects.data]);
  const close = () => setDialog(null);

  const toggleDisabled = useMutation({
    mutationFn: (u: User) => peopleApi.patch(u.id, { disabled: u.status !== "disabled" }),
    onSuccess: (u) => toast(u.status === "disabled" ? `${u.username} is disabled.` : `${u.username} is enabled.`),
  });

  const columns: ColumnDef<User>[] = [
    {
      id: "username",
      accessorFn: (u) => u.username,
      header: ({ column }) => <SortableHeader column={column} title="Person" />,
      cell: ({ row }) => {
        const u = row.original;
        return (
          <div className="flex items-center gap-2.5">
            <Avatar className="size-8">
              <AvatarFallback className="text-xs">{initials(u.username)}</AvatarFallback>
            </Avatar>
            <span className="font-medium">{u.username}</span>
            {u.id === meId && <Badge>you</Badge>}
          </div>
        );
      },
    },
    {
      id: "role",
      // The number puts the owner first, then admins, then developers, when sorted.
      accessorFn: (u) => `${rank[u.role]}${roleLabel[u.role]}`,
      header: ({ column }) => <SortableHeader column={column} title="Role" />,
      cell: ({ row }) => <Badge tone={row.original.role === "developer" ? "neutral" : "info"}>{roleLabel[row.original.role]}</Badge>,
    },
    {
      id: "projects",
      header: "Projects",
      enableSorting: false,
      accessorFn: (u) => (u.role === "developer" && !u.allProjects ? u.projectIds.map((id) => names.get(id) ?? "").join(" ") : "all projects"),
      cell: ({ row }) => <ProjectsCell user={row.original} names={names} />,
    },
    {
      id: "status",
      accessorFn: (u) => u.status,
      header: ({ column }) => <SortableHeader column={column} title="Status" />,
      cell: ({ row }) => <StatusCell user={row.original} />,
    },
    {
      id: "lastLogin",
      accessorFn: (u) => u.lastLoginAt ?? "",
      header: ({ column }) => <SortableHeader column={column} title="Last sign-in" />,
      cell: ({ row }) => <span className="text-muted-foreground"><Time at={row.original.lastLoginAt} /></span>,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">Actions</span>,
      enableSorting: false,
      meta: { className: "w-12 text-right" },
      cell: ({ row }) => {
        const u = row.original;
        // The owner never changes, and nobody edits their own role or access here.
        if (u.role === "owner" || u.id === meId) return null;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="ghost" size="icon-sm" aria-label={`Actions for ${u.username}`}>
                <MoreHorizontal aria-hidden />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setDialog({ kind: "edit", user: u })}>Edit access</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setDialog({ kind: "invite", user: u })}>New invite link</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => toggleDisabled.mutate(u)}>{u.status === "disabled" ? "Enable" : "Disable"}</DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="destructive" onSelect={() => setDialog({ kind: "remove", user: u })}>Remove</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];

  return (
    <>
      <PageHeader title="People" sub="Admins can do everything. Developers can deploy and edit, but not delete or manage people.">
        <Button onClick={() => setDialog({ kind: "add" })}><Plus aria-hidden /> Add person</Button>
      </PageHeader>

      {users.isError ? (
        <ErrorState error={users.error} onRetry={() => void users.refetch()} />
      ) : (
        <DataTable
          label="People"
          columns={columns}
          data={users.data ?? []}
          loading={users.isPending}
          getRowId={(u) => String(u.id)}
          searchPlaceholder="Search people"
          initialSorting={[{ id: "role", desc: false }]}
          empty={<EmptyState title="Nobody here yet" action={<Button onClick={() => setDialog({ kind: "add" })}>Add person</Button>}>Add a person to give them a link to set a password.</EmptyState>}
        />
      )}

      {dialog?.kind === "add" && (
        <PersonDialog projects={projects.data ?? []} onClose={close} onLink={(invite) => setDialog({ kind: "link", invite, title: `Invite link for ${invite.user.username}` })} />
      )}
      {dialog?.kind === "edit" && <PersonDialog user={dialog.user} projects={projects.data ?? []} onClose={close} />}
      {dialog?.kind === "invite" && (
        <ConfirmAction
          title={`Make a new invite link for ${dialog.user.username}?`}
          description={<>They will be signed out everywhere, and their current password will stop working. They set a new password with the new link.</>}
          confirmLabel="Make new link"
          onClose={close}
          onConfirm={async () => {
            const invite = await peopleApi.newInvite(dialog.user.id);
            setDialog({ kind: "link", invite, title: `New invite link for ${invite.user.username}` });
          }}
        />
      )}
      {dialog?.kind === "remove" && (
        <ConfirmAction
          danger
          title={`Remove ${dialog.user.username}?`}
          description="They lose access right away. This cannot be undone, but you can add them again later."
          confirmLabel="Remove"
          onClose={close}
          onConfirm={async () => {
            await peopleApi.remove(dialog.user.id);
            toast(`${dialog.user.username} was removed.`);
            close();
          }}
        />
      )}
      {dialog?.kind === "link" && <LinkDialog invite={dialog.invite} title={dialog.title} onClose={close} />}
    </>
  );
}

function ProjectsCell({ user, names }: { user: User; names: Map<number | undefined, string> }) {
  if (user.role !== "developer" || user.allProjects) return <span className="text-muted-foreground">All projects</span>;
  const list = user.projectIds.map((id) => names.get(id)).filter((n): n is string => !!n);
  if (list.length === 0) return <span className="text-muted-foreground">None</span>;
  const shown = list.slice(0, 2);
  const rest = list.length - shown.length;
  return (
    <span className="block max-w-56 truncate" title={list.join(", ")}>
      {shown.join(", ")}
      {rest > 0 && <span className="text-muted-foreground"> +{rest} more</span>}
    </span>
  );
}

function StatusCell({ user }: { user: User }) {
  if (user.status === "disabled") return <Badge tone="danger">Disabled</Badge>;
  if (user.status === "invited") {
    return (
      <span className="flex flex-wrap items-center gap-x-2">
        <Badge tone="warn">Invited</Badge>
        {user.inviteExpiresAt && <span className="text-xs text-muted-foreground">expires <Time at={user.inviteExpiresAt} /></span>}
      </span>
    );
  }
  return <Badge tone="ok">Active</Badge>;
}

// ---------------------------------------------------------------- add and edit

function PersonDialog({ user, projects, onClose, onLink }: { user?: User; projects: Project[]; onClose: () => void; onLink?: (i: UserInvite) => void }) {
  const editing = !!user;
  const [username, setUsername] = useState("");
  const [role, setRole] = useState<"admin" | "developer">(user?.role === "admin" ? "admin" : "developer");
  const [allProjects, setAllProjects] = useState(user ? user.allProjects : true);
  const [projectIds, setProjectIds] = useState<number[]>(user?.projectIds ?? []);

  const scopeError = role === "developer" && !allProjects && projectIds.length === 0 ? "Pick at least one project, or turn on All projects." : "";

  const save = useMutation({
    mutationFn: async () => {
      const access = role === "developer" ? { allProjects, projectIds: allProjects ? [] : projectIds } : { allProjects: true, projectIds: [] };
      if (user) return { updated: await peopleApi.patch(user.id, { role, ...access }) };
      return { invite: await peopleApi.create({ username: username.trim(), role, ...access }) };
    },
    meta: { inline: true },
    onSuccess: (r) => {
      if (r.invite) onLink?.(r.invite);
      else {
        toast("Access updated.");
        onClose();
      }
    },
  });

  const err = save.error instanceof ApiError ? save.error : null;
  const fieldErr = (k: string) => err?.fields[k] ?? (err?.status === 409 && k === "username" ? "That username is taken." : "");
  const general = save.error && !(fieldErr("username") || fieldErr("role")) ? errorMessage(save.error) : "";

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!scopeError) save.mutate();
  };

  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-md">
        <form onSubmit={submit} className="flex flex-col gap-5">
          <DialogHeader>
            <DialogTitle>{editing ? `Edit access for ${user.username}` : "Add person"}</DialogTitle>
            <DialogDescription>
              {editing ? "Changes apply on their next request." : "They get a link to set their own password. The link works once."}
            </DialogDescription>
          </DialogHeader>

          {!editing && (
            <Field label="Username" hint="2 to 39 characters: letters, digits, dash, underscore, dot." error={fieldErr("username")}>
              {(p) => <Input {...p} value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" autoCapitalize="none" spellCheck={false} autoFocus />}
            </Field>
          )}

          <fieldset className="flex flex-col gap-2">
            <legend className="mb-1 text-sm font-medium">Role</legend>
            <RadioGroup value={role} onValueChange={(v) => setRole(v as "admin" | "developer")} aria-label="Role" className="gap-3">
              <RadioItem value="developer" label="Developer" hint="Can deploy, change settings and values, and read logs. Can import repositories. Cannot delete projects, clean up the server or manage people." />
              <RadioItem value="admin" label="Admin" hint="Can do everything, including managing other people." />
            </RadioGroup>
            {fieldErr("role") && <p className="text-xs text-destructive">{fieldErr("role")}</p>}
          </fieldset>

          {role === "developer" && (
            <div className="flex flex-col gap-3 rounded-lg border p-3">
              <div className="flex items-center justify-between gap-3">
                <div>
                  <Label htmlFor="all-projects">All projects</Label>
                  <p className="text-xs text-muted-foreground">{allProjects ? "They can see every project, including new ones." : "They only see the projects you pick."}</p>
                </div>
                <Switch id="all-projects" checked={allProjects} onCheckedChange={setAllProjects} />
              </div>
              {!allProjects && (
                <>
                  <ProjectPicker projects={projects} value={projectIds} onChange={setProjectIds} />
                  {scopeError && <p className="text-xs text-destructive">{scopeError}</p>}
                </>
              )}
            </div>
          )}

          {general && <Notice tone="danger">{general}</Notice>}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={save.isPending}>Cancel</Button>
            <Button type="submit" pending={save.isPending} disabled={!!scopeError || (!editing && !username.trim())}>
              {editing ? "Save" : "Create invite link"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function ProjectPicker({ projects, value, onChange }: { projects: Project[]; value: number[]; onChange: (v: number[]) => void }) {
  const [open, setOpen] = useState(false);
  const list = projects.filter((p): p is Project & { id: number } => p.id !== undefined);
  const toggle = (id: number) => onChange(value.includes(id) ? value.filter((x) => x !== id) : [...value, id]);
  const chosen = list.filter((p) => value.includes(p.id));

  return (
    <div className="flex flex-col gap-2">
      <Popover open={open} onOpenChange={setOpen} modal>
        <PopoverTrigger asChild>
          <Button type="button" variant="outline" role="combobox" aria-expanded={open} className="w-full justify-between font-normal">
            {chosen.length ? `${chosen.length} ${chosen.length === 1 ? "project" : "projects"} selected` : "Choose projects"}
            <ChevronsUpDown className="opacity-50" aria-hidden />
          </Button>
        </PopoverTrigger>
        <PopoverContent className="w-(--radix-popover-trigger-width) p-0" align="start">
          <Command>
            <CommandInput placeholder="Search projects" />
            <CommandList>
              <CommandEmpty>No project found.</CommandEmpty>
              <CommandGroup>
                {list.map((p) => (
                  <CommandItem key={p.id} value={p.slug} onSelect={() => toggle(p.id)}>
                    <Check className={cn("size-4", value.includes(p.id) ? "opacity-100" : "opacity-0")} aria-hidden />
                    {p.slug}
                  </CommandItem>
                ))}
              </CommandGroup>
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
      {chosen.length > 0 && (
        <ul className="flex flex-wrap gap-1.5">
          {chosen.map((p) => (
            <li key={p.id}>
              <span className="inline-flex items-center gap-1 rounded-md border bg-muted/50 py-0.5 pr-0.5 pl-2 text-xs">
                {p.slug}
                <button type="button" onClick={() => toggle(p.id)} aria-label={`Remove ${p.slug}`} className="grid size-4 place-items-center rounded-sm hover:bg-accent">
                  <X className="size-3" aria-hidden />
                </button>
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

// ---------------------------------------------------------------- invite link and confirmations

function LinkDialog({ invite, title, onClose }: { invite: UserInvite; title: string; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            Send this link to them. It works once and is not shown again. It expires <Time at={invite.expiresAt} />.
          </DialogDescription>
        </DialogHeader>
        <div className="flex items-center gap-2">
          <Input readOnly value={invite.inviteUrl} aria-label="Invite link" className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} />
          <CopyButton text={invite.inviteUrl} />
        </div>
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function ConfirmAction({ title, description, confirmLabel, danger, onConfirm, onClose }: {
  title: string; description: ReactNode; confirmLabel: string; danger?: boolean; onConfirm: () => Promise<unknown>; onClose: () => void;
}) {
  const run = useMutation({ mutationFn: onConfirm, meta: { inline: true } });
  return (
    <AlertDialog open onOpenChange={(o) => !o && !run.isPending && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {run.error && <Notice tone="danger">{errorMessage(run.error)}</Notice>}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={run.isPending}>Cancel</AlertDialogCancel>
          <Button variant={danger ? "destructive" : "default"} pending={run.isPending} onClick={() => run.mutate()}>{confirmLabel}</Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
