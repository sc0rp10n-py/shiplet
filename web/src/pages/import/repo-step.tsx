import * as RadioGroupPrimitive from "@radix-ui/react-radio-group";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { RefreshCw } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { CheckRow, Input } from "@/components/ui/form";
import { Badge, EmptyState, ErrorState, ExternalLink, LoadingRows, Time } from "@/components/ui/misc";
import { api } from "@/lib/api";
import { queryClient, reposQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { Repo } from "@/lib/types";
import { cn } from "@/lib/utils";

export function RepoStep({ selected, onSelect }: { selected: Repo | null; onSelect: (r: Repo) => void }) {
  const q = useQuery(reposQuery);
  const [search, setSearch] = useState("");
  const [archived, setArchived] = useState(false);
  const [syncStarting, setSyncStarting] = useState(false);

  const sync = async () => {
    setSyncStarting(true);
    try {
      await api.post("/repos/sync");
      await queryClient.invalidateQueries({ queryKey: ["repos"] });
    } catch {
      toast("Could not start the sync.", "error");
    } finally {
      setSyncStarting(false);
    }
  };

  if (q.isPending) return <LoadingRows rows={5} h="h-12" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const { repos, syncing, installUrl } = q.data;
  const needle = search.trim().toLowerCase();
  const list = repos.filter((r) => (archived || !r.archived) && r.fullName.toLowerCase().includes(needle));
  const hiddenArchived = repos.filter((r) => r.archived).length;

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-3">
        <div className="min-w-48 flex-1">
          <label htmlFor="repo-search" className="mb-1 block text-[13px] font-medium">Search repositories</label>
          <Input id="repo-search" type="search" value={search} onChange={(e) => setSearch(e.target.value)} placeholder="owner/name" autoComplete="off" />
        </div>
        <Button onClick={() => void sync()} pending={syncing || syncStarting} aria-label="Sync repositories from GitHub">
          {!(syncing || syncStarting) && <RefreshCw aria-hidden />}
          {syncing || syncStarting ? "Syncing" : "Sync"}
        </Button>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <CheckRow label={`Show archived${hiddenArchived ? ` (${hiddenArchived})` : ""}`} checked={archived} onChange={setArchived} />
        <p className="text-[13px] text-muted">
          Missing one? <ExternalLink href={installUrl}>Change access on GitHub</ExternalLink>, then sync.
        </p>
      </div>

      {repos.length === 0 ? (
        <EmptyState title="Shiplet cannot see any repositories" action={<a href={installUrl} className="text-accent underline">Give access on GitHub</a>}>
          Choose which repositories the app may read, then come back and sync.
        </EmptyState>
      ) : list.length === 0 ? (
        <EmptyState title="No repositories match">{needle ? `Nothing matches "${search}".` : "Only archived repositories are left. Show them with the box above."}</EmptyState>
      ) : (
        <RadioGroupPrimitive.Root
          value={selected ? String(selected.id) : ""}
          onValueChange={(v) => {
            const r = repos.find((x) => String(x.id) === v);
            if (r) onSelect(r);
          }}
          aria-label="Repositories"
          className="max-h-[26rem] divide-y divide-line overflow-auto rounded-lg border border-line bg-surface"
        >
          {list.map((r) => (
            <RadioGroupPrimitive.Item
              key={r.id}
              value={String(r.id)}
              className={cn("flex w-full flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-2.5 text-left text-[13px] hover:bg-subtle data-[state=checked]:bg-subtle data-[state=checked]:shadow-[inset_3px_0_0_var(--ink)]")}
            >
              <span className="min-w-0 flex-1 basis-48 truncate text-sm font-medium">{r.fullName}</span>
              {r.private && <Badge>Private</Badge>}
              {r.archived && <Badge tone="warn">Archived</Badge>}
              {r.projects.length > 0 && <Badge tone="info">Imported as {r.projects.join(", ")}</Badge>}
              <span className="text-muted">pushed <Time at={r.pushedAt} /></span>
            </RadioGroupPrimitive.Item>
          ))}
        </RadioGroupPrimitive.Root>
      )}
      {selected && selected.projects.length > 0 && (
        <p className="text-[13px] text-muted">
          This repository is already a project (
          {selected.projects.map((s, i) => (
            <span key={s}>{i > 0 && ", "}<Link to="/p/$slug" params={{ slug: s }} className="underline">{s}</Link></span>
          ))}
          ). You can import it again as a separate project.
        </p>
      )}
    </div>
  );
}
