import { infiniteQueryOptions, MutationCache, QueryClient, queryOptions } from "@tanstack/react-query";
import { api, ApiError, errorMessage, setUnauthorizedHandler } from "./api";
import { toast } from "./toast";
import type {
  Deployment, DeploymentDetail, EnvName, EnvVar, JobRun, Project, Repo, Role, Scan, ServerInfo, State, User, UserInput, UserInvite,
} from "./types";

declare module "@tanstack/react-query" {
  interface Register {
    mutationMeta: { inline?: boolean };
  }
}

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 5_000,
      retry: (n, e) => !(e instanceof ApiError && e.status >= 400 && e.status < 500) && n < 2,
    },
  },
  // Mutations show their error as a toast unless the form shows it inline.
  mutationCache: new MutationCache({
    onError: (e, _v, _c, m) => {
      if (!m.meta?.inline) toast(errorMessage(e), "error");
    },
  }),
});

setUnauthorizedHandler(() => void queryClient.invalidateQueries({ queryKey: ["state"] }));

export const stateQuery = queryOptions({
  queryKey: ["state"],
  queryFn: () => api.get<State>("/state"),
  staleTime: 30_000,
});

export const serverQuery = queryOptions({
  queryKey: ["server"],
  queryFn: () => api.get<ServerInfo>("/server"),
  refetchInterval: 20_000,
});

export const reposQuery = queryOptions({
  queryKey: ["repos"],
  queryFn: () => api.get<{ repos: Repo[]; syncing: boolean; installUrl: string }>("/repos"),
  // While GitHub is being read, check again soon.
  refetchInterval: (q) => (q.state.data?.syncing ? 1500 : false),
});

export const projectsQuery = queryOptions({
  queryKey: ["projects"],
  queryFn: () => api.get<Project[]>("/projects"),
});

export const projectQuery = (slug: string) =>
  queryOptions({
    queryKey: ["project", slug],
    queryFn: () => api.get<Project>(`/projects/${encodeURIComponent(slug)}`),
  });

export const scanQuery = (repoId: number, branch: string) =>
  queryOptions({
    queryKey: ["scan", repoId, branch],
    queryFn: () => api.get<Scan>(`/repos/${repoId}/scan?branch=${encodeURIComponent(branch)}`),
    refetchInterval: (q) => (q.state.data?.status === "pending" ? 1000 : false),
    staleTime: Infinity,
    gcTime: 0,
  });

export const PAGE = 20;
export const deploymentsQuery = (slug: string, env: EnvName) =>
  infiniteQueryOptions({
    queryKey: ["deployments", slug, env],
    queryFn: ({ pageParam }) =>
      api.get<Deployment[]>(
        `/projects/${encodeURIComponent(slug)}/envs/${env}/deployments?limit=${PAGE}${pageParam ? `&before=${pageParam}` : ""}`,
      ),
    initialPageParam: 0,
    getNextPageParam: (last) => (last.length === PAGE ? last[last.length - 1]?.id : undefined),
  });

export const deploymentQuery = (id: number) =>
  queryOptions({
    queryKey: ["deployment", id],
    queryFn: () => api.get<DeploymentDetail>(`/deployments/${id}`),
  });

export const varsQuery = (slug: string, env: EnvName) =>
  queryOptions({
    queryKey: ["vars", slug, env],
    queryFn: () => api.get<EnvVar[]>(`/projects/${encodeURIComponent(slug)}/envs/${env}/vars`),
  });

export const runsQuery = (slug: string, env: EnvName, serviceId: number) =>
  queryOptions({
    queryKey: ["runs", slug, env, serviceId],
    queryFn: () => api.get<JobRun[]>(`/projects/${encodeURIComponent(slug)}/envs/${env}/services/${serviceId}/runs`),
  });

export const workflowQuery = (slug: string) =>
  queryOptions({
    queryKey: ["workflow", slug],
    queryFn: () => api.get<{ path: string; content: string; commitUrl: string; runsUrl: string }>(`/projects/${encodeURIComponent(slug)}/workflow`),
  });

export const envPath = (slug: string, env: EnvName) => `/projects/${encodeURIComponent(slug)}/envs/${env}`;

// ---------------------------------------------------------------- people and sign-in
export const usersQuery = queryOptions({
  queryKey: ["users"],
  queryFn: () => api.get<User[]>("/users"),
});

export const meQuery = queryOptions({
  queryKey: ["me"],
  queryFn: () => api.get<User>("/me"),
});

export const refreshState = () => queryClient.invalidateQueries({ queryKey: ["state"] });
const refreshUsers = () => queryClient.invalidateQueries({ queryKey: ["users"] });

export type UserPatch = { role?: Role; allProjects?: boolean; projectIds?: number[]; disabled?: boolean };

export const peopleApi = {
  /** Signing in changes who the server sees, so anything cached for the previous person is dropped first. */
  login: async (username: string, password: string) => {
    await api.post("/login", { username, password });
    queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== "state" });
    await refreshState();
  },
  checkInvite: (token: string) => api.post<{ username: string; role: Role }>("/invite/check", { token }),
  acceptInvite: async (token: string, password: string) => {
    await api.post("/invite/accept", { token, password });
    queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== "state" });
    await refreshState();
  },
  changePassword: (current: string, password: string) => api.post("/me/password", { current, password }),
  create: async (input: UserInput) => {
    const r = await api.post<UserInvite>("/users", input);
    await refreshUsers();
    return r;
  },
  patch: async (id: number, patch: UserPatch) => {
    const r = await api.patch<User>(`/users/${id}`, patch);
    await refreshUsers();
    return r;
  },
  remove: async (id: number) => {
    await api.del(`/users/${id}`);
    await refreshUsers();
  },
  newInvite: async (id: number) => {
    const r = await api.post<UserInvite>(`/users/${id}/invite`);
    await refreshUsers();
    return r;
  },
};
