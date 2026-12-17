import type { components } from "./schema";

type S = components["schemas"];

export type EnvName = S["EnvName"];
export type BuildMode = S["BuildMode"];
export type ServiceType = S["ServiceType"];
export type Framework = S["Framework"];
export type DeployStatus = S["DeployStatus"];
export type State = S["State"];
export type Repo = S["Repo"];
export type Scan = S["Scan"];
export type ScanResult = S["ScanResult"];
export type Proposal = S["Proposal"];
export type ServiceInput = S["ServiceInput"];
export type Service = S["Service"];
export type EnvVar = S["EnvVar"];
export type EnvVarInput = S["EnvVarInput"];
export type Route = S["Route"];
export type RouteInput = S["RouteInput"];
export type ProjectCreate = S["ProjectCreate"];
export type Environment = S["Environment"];
// ProjectDetail has the same fields as ProjectSummary but declares none as required,
// so the summary type is used for both.
export type Project = S["ProjectSummary"];
export type Deployment = S["Deployment"];
// DeploymentDetail declares no required fields, so it is rebuilt from Deployment plus the extra fields.
export type DeploymentDetail = S["Deployment"] & Pick<S["DeploymentDetail"], "projectSlug" | "env" | "images" | "compose">;
export type JobRun = S["JobRun"];
export type ServerInfo = S["Server"];
export type ServerService = NonNullable<ServerInfo["services"][number]>;
export type Role = S["Role"];
export type User = S["User"];
export type UserInput = S["UserInput"];
export type UserInvite = S["UserInvite"];
export type StateUser = NonNullable<State["user"]>;

export const SERVICE_TYPES: ServiceType[] = ["web", "worker", "job", "data"];
export const FRAMEWORKS: Framework[] = [
  "nextjs", "react", "flask", "fastapi", "fastify", "node", "python", "dockerfile", "image",
];

export const TERMINAL: DeployStatus[] = ["live", "replaced", "failed", "superseded", "canceled"];
export const isRunning = (s: DeployStatus) => !TERMINAL.includes(s);
