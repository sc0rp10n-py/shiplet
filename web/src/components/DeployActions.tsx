import { useMutation } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Rocket, Undo2 } from "lucide-react";
import type { ReactNode } from "react";
import { Confirm } from "@/components/ui/confirm";
import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import { envPath, queryClient } from "@/lib/queries";
import { shortSha } from "@/lib/format";
import { toast } from "@/lib/toast";
import type { BuildMode, Deployment, EnvName } from "@/lib/types";

function useStartDeploy(slug: string, env: EnvName) {
  const navigate = useNavigate();
  return useMutation({
    mutationFn: (rollbackTo?: number) =>
      api.post<Deployment>(`${envPath(slug, env)}/deployments`, rollbackTo ? { rollbackTo } : {}),
    onSuccess: (d, rollbackTo) => {
      toast(rollbackTo ? "Rollback started." : "Deploy started.");
      void queryClient.invalidateQueries({ queryKey: ["project", slug] });
      void queryClient.invalidateQueries({ queryKey: ["deployments", slug] });
      void navigate({ to: "/deployments/$id", params: { id: d.id } });
    },
  });
}

export function DeployButton({
  slug, env, buildMode, variant = "default", pendingChanges,
}: { slug: string; env: EnvName; buildMode: BuildMode; variant?: "default" | "outline"; pendingChanges?: boolean }) {
  const m = useStartDeploy(slug, env);
  const actions = buildMode === "actions";
  return (
    <Button variant={variant} pending={m.isPending} onClick={() => m.mutate(undefined)}>
      <Rocket aria-hidden />
      {actions ? "Restart with current values" : pendingChanges ? "Redeploy to apply" : "Deploy latest commit"}
    </Button>
  );
}

export const MIGRATION_WARNING =
  "Release commands, such as database migrations, do not run again, and what they already changed is not undone.";

export function RollbackButton({
  slug, env, deployment, trigger,
}: { slug: string; env: EnvName; deployment: Pick<Deployment, "id" | "commitSha" | "commitMessage">; trigger?: ReactNode }) {
  const m = useStartDeploy(slug, env);
  return (
    <Confirm
      trigger={trigger ?? <Button size="sm" variant="outline"><Undo2 aria-hidden /> Roll back</Button>}
      title={`Roll back to ${shortSha(deployment.commitSha)}?`}
      description={
        <>
          <p>
            Version {shortSha(deployment.commitSha)} goes live again in {env === "prod" ? "production" : "dev"}, using the images already on the server. Nothing is rebuilt.
          </p>
          <p className="mt-2 font-medium text-foreground">{MIGRATION_WARNING}</p>
        </>
      }
      confirmLabel="Roll back"
      danger={env === "prod"}
      onConfirm={() => m.mutateAsync(deployment.id)}
    />
  );
}
