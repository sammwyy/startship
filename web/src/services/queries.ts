import { queryOptions } from "@tanstack/react-query";
import { request } from "./api";
import type { RecipeApps } from "./recipeApps";
import type {
  AuditEntry,
  Container,
  DomainRoute,
  Permission,
  Project,
  ProjectSourceInfo,
  Preview,
  Release,
  Role,
  User,
  Workspace,
  UpdateInfo,
  DashboardConfig,
  PlatformPolicies,
  NetworkInterface,
  RouterConfig,
  MigrationDetectedPlatform,
  MigrationJob,
  SystemVersion,
  PipelineTemplate,
  ServiceEngine,
  Service,
  Volume,
  Connection,
  WorkspaceNetwork,
  WorkspaceDomain,
  Backups,
  RestoreRun,
  GitHubAppSettings,
  GitHubIntegrations,
  GitHubIntegration,
  GitHubRepository,
  DeploymentEnvironment,
  ProjectStrategy,
  UserPreferences,
} from "./types";

function resource<T>(path: string) {
  return queryOptions({
    queryKey: [path],
    queryFn: ({ signal }) => request<T>(path, undefined, "GET", signal),
  });
}
export const queries = {
  environments: (id: string) =>
    resource<DeploymentEnvironment[]>(`projects/${id}/environments`),
  strategy: (id: string) =>
    resource<ProjectStrategy>(`projects/${id}/strategy`),
  githubApp: () => resource<GitHubAppSettings>("system/github-app"),
  integrations: (workspace: string) =>
    resource<GitHubIntegrations>(`workspaces/${workspace}/integrations`),
  integration: (workspace: string, id: string) =>
    resource<{
      integration: GitHubIntegration;
      repositories: GitHubRepository[];
      can_manage: boolean;
    }>(`workspaces/${workspace}/integrations/${id}`),
  catalog: () => resource<ServiceEngine[]>("catalog"),
  services: (id: string) =>
    resource<{ services: Service[] }>(`workspaces/${id}/services`),
  service: (id: string) => resource<Service>(`services/${id}`),
  backups: (id: string) => resource<Backups>(`workspaces/${id}/backups`),
  restores: (id: string) =>
    resource<{ restores: RestoreRun[] }>(`workspaces/${id}/restores`),
  volumes: (id: string) =>
    resource<{ volumes: Volume[] }>(`workspaces/${id}/volumes`),
  connections: (id: string) =>
    resource<{ connections: Connection[] }>(`workspaces/${id}/connections`),
  networks: (id: string) =>
    resource<{ networks: WorkspaceNetwork[] }>(`workspaces/${id}/networks`),
  recipeApps: (id: string) => resource<RecipeApps>(`workspaces/${id}/apps`),
  workspaceDomains: (id: string) =>
    resource<{ domains: WorkspaceDomain[] }>(`workspaces/${id}/domains`),
  pipelineTemplates: () => resource<PipelineTemplate[]>("pipeline/templates"),
  updates: () => ({
    ...resource<UpdateInfo>("system/update"),
    retry: false,
  }),
  dashboard: () => resource<DashboardConfig>("system/dashboard"),
  policies: () => resource<PlatformPolicies>("system/policies"),
  interfaces: () =>
    resource<{ interfaces: NetworkInterface[] }>("system/interfaces"),
  router: () => resource<RouterConfig>("system/router"),
  migrationDetect: () => ({
    ...resource<{ platforms: MigrationDetectedPlatform[] }>(
      "system/migrations/detect",
    ),
    retry: false,
  }),
  migrationJobs: () => ({
    ...resource<{ jobs: MigrationJob[] }>("system/migrations/jobs"),
    retry: false,
  }),
  version: () => ({
    ...resource<SystemVersion>("system/version"),
    retry: false,
  }),
  workspaces: () => resource<Workspace[]>("workspaces"),
  preferences: () => resource<UserPreferences>("me/preferences"),
  projects: (id: string) =>
    resource<Project[]>(`projects?workspace_id=${encodeURIComponent(id)}`),
  project: (id: string) => resource<Project>(`projects/${id}`),
  projectSource: (id: string) =>
    resource<ProjectSourceInfo>(`projects/${id}/source`),
  previews: (id: string) => resource<Preview[]>(`projects/${id}/previews`),
  containers: (id?: string) =>
    resource<Container[]>(`containers${id ? `?project_id=${id}` : ""}`),
  releases: (id?: string) =>
    resource<Release[]>(`releases?${id ? `project_id=${id}&` : ""}logs=false`),
  routes: (id: string) => resource<DomainRoute[]>(`routes?project_id=${id}`),
  roles: () => resource<Role[]>("roles"),
  permissions: () =>
    resource<{ permissions: Permission[]; icons: string[] }>("permissions"),
  users: () => resource<User[]>("users"),
  audit: (id?: string) =>
    resource<AuditEntry[]>(`audit${id ? `?workspace_id=${id}` : ""}`),
};
