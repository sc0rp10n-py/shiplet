import { useMutation, useQuery } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import { Check } from "lucide-react";
import { useMemo, useState } from "react";
import { Button } from "@/components/ui/button";
import { Notice, PageHeader } from "@/components/ui/misc";
import { defaultMainService, slugify } from "@/lib/addresses";
import { api, ApiError } from "@/lib/api";
import { cleanService } from "@/lib/labels";
import { queryClient, reposQuery, scanQuery, stateQuery } from "@/lib/queries";
import type { Project, ProjectCreate, Repo } from "@/lib/types";
import { cn } from "@/lib/utils";
import { DeployStep } from "./deploy-step";
import { draftFromScan, emptyVars, slugError, validateServices, varsFromEnvFiles, type Draft, type DraftService, type ScanDraft } from "./draft";
import { RepoStep } from "./repo-step";
import { ServicesStep } from "./services-step";
import { ValuesStep } from "./values-step";

const route = getRouteApi("/import");
const STEPS = ["Repository", "Services", "Values", "Deploy"];

const initial: Draft = { repo: null, source: null, vars: [], slug: null, branch: null, buildMode: "server", main: null, deploy: true, envChoices: {} };

export function ImportPage() {
  return <Wizard />;
}

function Wizard() {
  const { repo: repoParam } = route.useSearch();
  const navigate = useNavigate();
  const [step, setStep] = useState(0);
  const [d, setD] = useState<Draft>(initial);
  const [edits, setEdits] = useState<ScanDraft | null>(null);
  const patch = (p: Partial<Draft>) => setD((x) => ({ ...x, ...p }));

  const repos = useQuery(reposQuery);
  const state = useQuery(stateQuery);
  const repo: Repo | null = d.repo ?? repos.data?.repos.find((r) => r.id === repoParam) ?? null;
  const scanBranch = repo?.defaultBranch ?? "";

  // Step 2 data. The scan is started by POST, then read by polling.
  const startScan = useMutation({
    mutationFn: () => api.post(`/repos/${repo?.id}/scan`, { branch: scanBranch }),
    onSuccess: () => {
      if (repo) void queryClient.invalidateQueries({ queryKey: ["scan", repo.id, scanBranch] });
      setStep(1);
    },
  });
  const scanQ = useQuery({ ...scanQuery(repo?.id ?? 0, scanBranch), enabled: step >= 1 && !!repo });
  const result = scanQ.data?.status === "done" ? scanQ.data.result : undefined;
  const derived = useMemo(() => (result ? draftFromScan(result) : null), [result]);
  const draft = edits && result && edits.commitSha === result.commitSha ? edits : derived;

  const source = d.source ?? result?.config?.compose ?? "";
  const compose = draft?.composeFiles.find((c) => c.path === source);
  const active: DraftService[] = draft ? (compose ? compose.services : draft.services) : [];
  const errors = validateServices(active);
  const inputs = active.map((s) => s.input);
  const main = d.main && inputs.some((s) => s.type === "web" && s.name === d.main) ? d.main : defaultMainService(inputs);
  const slug = d.slug ?? slugify(repo?.fullName.split("/")[1] ?? "");
  const branch = d.branch ?? repo?.defaultBranch ?? "main";
  const names = new Set(inputs.map((s) => s.name));
  const roots = inputs.map((s) => ({ name: s.name, root: s.root ?? "." }));
  const envFiles = result?.envFiles ?? [];
  const pasted = d.vars.filter((v) => v.service === "" || names.has(v.service));
  // Values from repository files come first, so a pasted value replaces one from a file.
  const liveVars = [...varsFromEnvFiles(envFiles, d.envChoices, roots), ...pasted];

  const setServices = (list: DraftService[]) => {
    if (!draft) return;
    setEdits(compose
      ? { ...draft, composeFiles: draft.composeFiles.map((c) => (c.path === compose.path ? { ...c, services: list } : c)) }
      : { ...draft, services: list });
  };

  const create = useMutation({
    mutationFn: () => {
      const body: ProjectCreate = {
        repoId: repo!.id,
        slug,
        branch,
        buildMode: d.buildMode,
        services: inputs.map(cleanService),
        mainService: main,
        vars: liveVars.map((v) => ({ service: v.service, env: v.env, key: v.key, buildTime: v.buildTime, ...(v.sealed ? { sealed: v.sealed } : { value: v.value }) })),
        deploy: d.deploy,
        ...(compose ? { composeFile: compose.path } : {}),
      };
      return api.post<Project>("/projects", body);
    },
    meta: { inline: true },
    onSuccess: async (p) => {
      await queryClient.invalidateQueries({ queryKey: ["projects"] });
      void queryClient.invalidateQueries({ queryKey: ["repos"] });
      const latest = p.envs.find((e) => e.name === "prod")?.latest;
      if (latest) void navigate({ to: "/deployments/$id", params: { id: latest.id } });
      else void navigate({ to: "/p/$slug", params: { slug: p.slug } });
    },
  });
  const serverErrors = create.error instanceof ApiError ? (Object.keys(create.error.fields).length ? create.error.fields : { error: create.error.message }) : create.error ? { error: create.error.message } : {};

  const canNext = [
    !!repo && !repo.archived,
    !!draft && active.length > 0 && Object.keys(errors).length === 0,
    true,
    !slugError(slug) && !!branch.trim(),
  ][step]!;

  const rescan = () => startScan.mutate();

  const selectRepo = (r: Repo) => {
    if (repo?.id !== r.id) {
      setD({ ...initial, repo: r });
      setEdits(null);
    }
  };

  return (
    <>
      <PageHeader title="Import a repository" sub="Four short steps. Nothing is created until the last one." />
      <ol className="mb-6 flex flex-wrap gap-x-1 gap-y-2 rounded-lg border bg-card p-1.5 shadow-xs" aria-label="Steps">
        {STEPS.map((label, i) => {
          const done = i < step;
          const reachable = done;
          return (
            <li key={label} className="flex items-center gap-1" aria-current={i === step ? "step" : undefined}>
              <button
                type="button"
                disabled={!reachable}
                onClick={() => setStep(i)}
                className={cn("flex h-8 items-center gap-2 rounded-md px-2 text-[13px] disabled:cursor-default", i === step ? "font-semibold text-foreground" : "text-muted-foreground", reachable && "hover:bg-muted hover:text-foreground")}
              >
                <span className={cn("grid size-5 place-items-center rounded-full border text-xs", i === step ? "border-primary bg-primary text-primary-foreground" : done ? "border-live text-live" : "border-input")}>
                  {done ? <Check className="size-3" strokeWidth={3} aria-hidden /> : i + 1}
                </span>
                {label}
                {done && <span className="sr-only"> (done)</span>}
              </button>
              {i < STEPS.length - 1 && <span aria-hidden className="mx-1 hidden h-px w-5 bg-border sm:block" />}
            </li>
          );
        })}
      </ol>

      <div className="min-h-64">
        {step === 0 && <RepoStep selected={repo} onSelect={selectRepo} />}
        {step === 1 && (
          <ServicesStep scan={scanQ.data} draft={draft} config={result?.config} source={source} errors={errors} onSource={(path) => patch({ source: path, main: null })} onServices={setServices} onRescan={rescan} />
        )}
        {step === 2 && <ValuesStep services={roots} vars={pasted} onChange={(vars) => patch({ vars })} envFiles={envFiles} choices={d.envChoices} onChoice={(path, choice) => patch({ envChoices: { ...d.envChoices, [path]: choice } })} />}
        {step === 3 && repo && (
          <DeployStep
            slug={slug}
            slugError={slugError(slug)}
            branch={branch}
            buildMode={d.buildMode}
            main={main}
            deploy={d.deploy}
            services={inputs}
            varCount={liveVars.length}
            emptyProd={emptyVars(liveVars.filter((v) => v.env === "prod")).length}
            orphaned={d.vars.length - pasted.length}
            baseDomain={state.data?.baseDomain ?? "example.com"}
            serverErrors={serverErrors}
            onChange={(p) => patch(p)}
          />
        )}
      </div>

      {step === 0 && repo?.archived && <Notice tone="warn" className="mt-3">Archived repositories are read-only on GitHub. Pick another one.</Notice>}
      {startScan.error && <Notice tone="danger" className="mt-3">{startScan.error.message}</Notice>}

      <div className="sticky bottom-0 -mx-4 mt-6 flex items-center gap-2 border-t bg-background/95 px-4 py-3 backdrop-blur-sm">
        {step === 0 ? <Link to="/" className="text-[13px] text-muted-foreground hover:text-foreground hover:underline">Cancel</Link> : <Button variant="outline" onClick={() => setStep(step - 1)}>Back</Button>}
        <span className="flex-1" />
        {step === 0 && <Button disabled={!canNext} pending={startScan.isPending} onClick={() => startScan.mutate()}>Scan repository</Button>}
        {step === 1 && <Button disabled={!canNext} onClick={() => setStep(2)}>Continue to values</Button>}
        {step === 2 && <Button onClick={() => setStep(3)}>{liveVars.length ? "Continue" : "Skip for now"}</Button>}
        {step === 3 && (
          <Button disabled={!canNext} pending={create.isPending} onClick={() => create.mutate()}>
            {d.buildMode === "server" && d.deploy ? "Create project and deploy" : "Create project"}
          </Button>
        )}
      </div>
    </>
  );
}
