import { createContext, useContext } from "react";
import type { EnvName, Environment, Project } from "@/lib/types";

export interface ProjectCtx {
  project: Project;
  env: EnvName;
  /** The selected environment. Undefined only if the server sent none. */
  envData: Environment | undefined;
  baseDomain: string;
}

export const ProjectContext = createContext<ProjectCtx | null>(null);

export function useProject(): ProjectCtx {
  const c = useContext(ProjectContext);
  if (!c) throw new Error("useProject outside a project page");
  return c;
}
