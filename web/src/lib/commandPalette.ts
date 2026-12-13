import { useQueries, useQuery } from "@tanstack/react-query";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { RecipeApp, RecipeApps } from "../services/recipeApps";
import type {
  Container,
  Project,
  Release,
  Scoped,
  Service,
  Volume,
  Workspace,
  WorkspaceNetwork,
} from "../services/types";
import {
  busyRelease,
  hasProjectSource,
  projectSections,
  sortReleases,
} from "./project";
import type { ThemePreference, ThemeStyle } from "./theme";

export type CommandAction =
  | { kind: "navigate"; to: string }
  | { kind: "deploy"; projectId: string; name: string; workspace: string }
  | { kind: "files" | "terminal"; target: string; label: string }
  | { kind: "theme"; preference: ThemePreference }
  | { kind: "style"; style: ThemeStyle };

export interface Command {
  id: string;
  label: string;
  context: string;
  icon: string;
  keywords?: string;
  group?: string;
  action: CommandAction;
}

type Can = (permission: string, scope?: Scoped) => boolean;

export function contextualCommands(
  workspace: Workspace | undefined,
  project: Project | undefined,
  can: Can,
): Command[] {
  const commands: Command[] = [];
  if (project) {
    const base = `/project/${project.id}`;
    const group = `Project · ${project.name}`;
    commands.push(
      ...projectSections
        .filter(([section]) =>
          section === "logs"
            ? can("logs.view", project)
            : section === "traffic" || section === "requests"
              ? can("traffic.view", project)
              : true,
        )
        .map(([section, label, icon]) => ({
          ...page(`${base}/${section}`, label, project.name, icon),
          // Keep the named global project result alongside its contextual overview.
          id:
            section === "overview"
              ? `project-overview:${project.id}`
              : `${base}/${section}`,
          group,
          keywords: "project configuration settings",
        })),
    );
    commands.push({
      ...page(
        `${base}/domains?tab=routing-rules`,
        "Routing Rules",
        project.name,
        "globe",
      ),
      group,
      keywords: "edge redirects rewrites response headers rule tester",
    });
    if (can("project.settings", project)) {
      commands.unshift({
        ...page(
          `${base}/overview`,
          "Project settings",
          project.name,
          "settings",
        ),
        id: `project-settings:${project.id}`,
        group,
        keywords: "project configuration general health resources limits",
      });
    }
    if (can("project.environment", project)) {
      commands.push({
        ...page(
          `${base}/environment?tab=variables&compare=1`,
          "Compare environments",
          project.name,
          "settings",
        ),
        group,
        keywords: "environment diff compare variables",
      });
    }
  }
  if (workspace) {
    const base = `/workspace/${workspace.id}`;
    const sections = [
      ["settings", "Workspace settings", "settings"],
      ["members", "Members", "users"],
      ["domains", "Domains", "globe"],
      ["integrations", "Integrations", "github"],
      ["certificates", "Certificates", "shield-check"],
      ["backups", "Backups", "history"],
      ["networks", "Networks", "share"],
      ["volumes", "Volumes", "hard-drive"],
      ["apps", "Apps", "app"],
      ["services", "Services", "database"],
    ];
    if (can("firewall.view", workspace))
      sections.push(["firewall", "Firewall", "shield"]);
    if (can("workspace.manage", workspace))
      sections.push(["env-groups", "Env Groups", "key"]);
    commands.push(
      ...sections.map(([section, label, icon]) => ({
        ...page(`${base}/${section}`, label, workspace.name, icon),
        group: `Workspace · ${workspace.name}`,
        keywords: "workspace configuration settings",
      })),
    );
  }
  return commands;
}

function page(
  to: string,
  label: string,
  context: string,
  icon: string,
): Command {
  return { id: to, label, context, icon, action: { kind: "navigate", to } };
}

function runtimeActions(
  target: string,
  label: string,
  context: string,
  files: boolean,
  terminal: boolean,
): Command[] {
  return (["files", "terminal"] as const)
    .filter((kind) => (kind === "files" ? files : terminal))
    .map((kind) => ({
      id: `${kind}:${target}`,
      label: `${kind === "files" ? "Files" : "Terminal"} · ${label}`,
      context,
      icon: kind === "files" ? "folder" : "terminal",
      keywords:
        kind === "files" ? "open browse file explorer" : "open shell exec",
      action: { kind, target, label },
    }));
}

interface WorkspaceIndex {
  workspace: Workspace;
  projects?: Project[];
  containers?: Container[];
  releases?: Release[];
  apps?: RecipeApp[];
  services?: Service[];
  networks?: WorkspaceNetwork[];
  volumes?: Volume[];
}

export function workspaceCommands(
  {
    workspace,
    projects = [],
    containers = [],
    releases,
    apps = [],
    services = [],
    networks = [],
    volumes = [],
  }: WorkspaceIndex,
  can: Can,
): Command[] {
  const base = `/workspace/${workspace.id}`;
  const name = workspace.name;
  const files = can("files.read", workspace);
  const exec = can("containers.exec", workspace);
  const commands = [
    page(`${base}/apps`, "Apps", name, "app"),
    page(`${base}/services`, "Services", name, "database"),
    page(`${base}/networks`, "Networks", name, "share"),
    page(`${base}/volumes`, "Volumes", name, "hard-drive"),
    page(`${base}/settings`, "Workspace settings", name, "settings"),
  ];
  const newestRelease = new Map<string, Release>();
  for (const release of sortReleases(releases ?? [])) {
    if (!newestRelease.has(release.project_id))
      newestRelease.set(release.project_id, release);
  }
  const activeContainers = new Map<string, Container[]>();
  for (const container of containers) {
    if (container.status !== "running" || !container.active_deployment)
      continue;
    const existing = activeContainers.get(container.project_id);
    if (existing) existing.push(container);
    else activeContainers.set(container.project_id, [container]);
  }
  for (const project of projects) {
    const path = `/project/${project.id}`;
    const context = `${name} / ${project.name}`;
    commands.push(
      page(`${path}/overview`, project.name, `${name} / Project`, "grid"),
    );
    for (const [section, label, icon] of projectSections) {
      if (section === "overview") continue;
      if (section === "logs" && !can("logs.view", project)) continue;
      if (
        (section === "traffic" || section === "requests") &&
        !can("traffic.view", project)
      )
        continue;
      commands.push(page(`${path}/${section}`, label, context, icon));
    }
    if (
      releases &&
      hasProjectSource(project) &&
      can("deploy", project) &&
      !busyRelease(newestRelease.get(project.id))
    ) {
      commands.push({
        id: `deploy:${project.id}`,
        label: `Deploy ${project.name}`,
        context: name,
        icon: "rocket",
        keywords: "build release",
        action: {
          kind: "deploy",
          projectId: project.id,
          name: project.name,
          workspace: name,
        },
      });
    }
    if (project.sleeping) continue;
    for (const container of activeContainers.get(project.id) ?? []) {
      commands.push(
        ...runtimeActions(
          `containers/${container.id}`,
          container.name,
          context,
          can("files.read", project),
          can("containers.exec", project),
        ),
      );
    }
  }
  for (const app of apps) {
    const path = `workspaces/${workspace.id}/apps/${app.id}`;
    const context = `${name} / ${app.name}`;
    commands.push(
      page(`${base}/apps/${app.id}`, app.name, `${name} / App`, "app"),
    );
    for (const container of app.recipe.containers) {
      if (app.containers?.[container.id]?.status !== "running") continue;
      commands.push(
        ...runtimeActions(
          `${path}/containers/${encodeURIComponent(container.id)}`,
          container.id,
          context,
          files,
          exec,
        ),
      );
    }
    for (const volume of app.recipe.volumes ?? []) {
      commands.push(
        ...runtimeActions(
          `${path}/volumes/${encodeURIComponent(volume)}`,
          volume,
          context,
          files,
          false,
        ),
      );
    }
  }
  for (const service of services) {
    commands.push(
      page(
        `${base}/services/${service.id}`,
        service.name,
        `${name} / Service`,
        "database",
      ),
    );
    if (service.status === "running") {
      commands.push(
        ...runtimeActions(
          `services/${service.id}`,
          service.name,
          `${name} / Service`,
          false,
          exec,
        ),
      );
    }
  }
  for (const network of networks) {
    commands.push(
      page(
        `${base}/networks#network-${network.id}`,
        network.name,
        `${name} / Network`,
        "share",
      ),
    );
  }
  for (const volume of volumes) {
    const scope = volume.project_id
      ? projects.find((project) => project.id === volume.project_id)
      : workspace;
    commands.push(
      page(
        `${base}/volumes#volume-${volume.id}`,
        volume.name,
        `${name} / Volume`,
        "hard-drive",
      ),
    );
    if (scope && can("files.read", scope) && !volume.purpose) {
      commands.push(
        ...runtimeActions(
          `volumes/${volume.id}`,
          volume.name,
          `${name} / Volume`,
          true,
          false,
        ),
      );
    }
  }
  return commands;
}

export function dashboardCommands(
  workspaces: Workspace[],
  can: Can,
  platformAdmin: boolean,
  light: boolean,
  carbon: boolean,
) {
  const commands: Command[] = [
    page("/workspaces", "Manage workspaces", "Dashboard", "layers"),
    ...workspaces.map(({ id, name }) =>
      page(`/workspace/${id}`, name, "Workspace", "layers"),
    ),
    page("/system", "System settings", "Node settings / General", "settings"),
    page("/system/updates", "Updates", "System", "server"),
    page("/account", "Account settings", "Profile", "user"),
    page("/account/appearance", "Appearance", "Account settings", "sun"),
    page("/account/sessions", "Sessions", "Account settings", "key"),
    page("/account/tokens", "Tokens", "Account settings", "plug"),
    page("/account/activity", "Activity", "Account settings", "history"),
    {
      id: "theme",
      label: light ? "Switch to Dark mode" : "Switch to Light mode",
      context: "Appearance",
      icon: light ? "moon" : "sun",
      keywords: "toggle theme light dark",
      action: { kind: "theme", preference: light ? "dark" : "light" },
    },
    {
      id: "style",
      label: carbon ? "Switch to Tinted" : "Switch to Carbon",
      context: "Appearance",
      icon: "layers",
      keywords: "toggle theme carbon tinted style",
      action: { kind: "style", style: carbon ? "tinted" : "carbon" },
    },
  ];
  commands.push(page("/system/roles", "Roles", "System", "shield"));
  if (can("users.manage"))
    commands.push(page("/system/users", "Users", "System", "users"));
  if (can("audit.view"))
    commands.push(page("/system/audit", "Audit log", "System", "history"));
  if (can("network.firewall")) {
    commands.push(
      page("/system/network-firewall", "Network firewall", "System", "shield"),
    );
  }
  if (platformAdmin) {
    commands.push(
      page("/system/policies", "Policies", "System", "shield"),
      page("/system/migrations", "Migrations", "System", "download"),
    );
  }
  return commands;
}

export function useWorkspaceCommands(workspaces: Workspace[], can: Can) {
  const projects = useQueries({
    queries: workspaces.map((w) => queries.projects(w.id)),
  });
  const containers = useQuery({
    ...queries.containers(),
    enabled: workspaces.length > 0,
  });
  const releases = useQuery({
    ...queries.releases(),
    enabled: workspaces.length > 0,
  });
  const apps = useQueries({
    queries: workspaces.map((w) => {
      const path = `workspaces/${w.id}/apps`;
      return {
        queryKey: [path],
        queryFn: ({ signal }: { signal: AbortSignal }) =>
          request<RecipeApps>(path, undefined, "GET", signal),
      };
    }),
  });
  const services = useQueries({
    queries: workspaces.map((w) => queries.services(w.id)),
  });
  const networks = useQueries({
    queries: workspaces.map((w) => queries.networks(w.id)),
  });
  const volumes = useQueries({
    queries: workspaces.map((w) => queries.volumes(w.id)),
  });
  const states = [
    ...projects,
    ...apps,
    ...services,
    ...networks,
    ...volumes,
    ...(workspaces.length ? [containers, releases] : []),
  ];
  return {
    pending: states.some((state) => state.isPending),
    failed: states.some((state) => state.isError),
    commands: workspaces.flatMap((workspace, i) =>
      workspaceCommands(
        {
          workspace,
          projects: projects[i].isSuccess ? projects[i].data : undefined,
          containers: containers.isSuccess ? containers.data : undefined,
          releases: releases.isSuccess ? releases.data : undefined,
          apps: apps[i].isSuccess ? apps[i].data?.apps : undefined,
          services: services[i].isSuccess
            ? services[i].data?.services
            : undefined,
          networks: networks[i].isSuccess
            ? networks[i].data?.networks
            : undefined,
          volumes: volumes[i].isSuccess ? volumes[i].data?.volumes : undefined,
        },
        can,
      ),
    ),
  };
}

function normalize(value: string) {
  return value
    .toLowerCase()
    .normalize("NFD")
    .replace(/\p{Diacritic}/gu, "");
}

function fuzzyScore(word: string, value: string) {
  if (value === word) return 100;
  if (value.startsWith(word)) return 80;
  const start = value.indexOf(word);
  if (start !== -1) return 60 - Math.min(start, 25);
  if (word.length < 2) return 0;
  let index = -1;
  let gaps = 0;
  for (const char of word) {
    const next = value.indexOf(char, index + 1);
    if (next === -1) return 0;
    gaps += next - index - 1;
    index = next;
  }
  return Math.max(1, 30 - gaps);
}

export function searchCommands(commands: Command[], query: string) {
  const words = normalize(query).trim().split(/\s+/).filter(Boolean);
  if (!words.length) return commands;
  return commands
    .flatMap((command) => {
      const label = normalize(command.label);
      const context = normalize(`${command.context} ${command.keywords ?? ""}`);
      const scores = words.map((word) =>
        Math.max(fuzzyScore(word, label), fuzzyScore(word, context) * 0.65),
      );
      return scores.every(Boolean)
        ? [{ command, score: scores.reduce((sum, score) => sum + score, 0) }]
        : [];
    })
    .sort((a, b) => b.score - a.score)
    .map(({ command }) => command);
}
