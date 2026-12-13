import { expect, it } from "vitest";
import {
  dashboardCommands,
  contextualCommands,
  searchCommands,
  workspaceCommands,
} from "./commandPalette";
import type { Project, Scoped, Volume, Workspace } from "../services/types";

const workspace: Workspace = {
  id: "studio",
  name: "Studio",
  permissions: ["files.read"],
};
const project: Project = {
  id: "web",
  name: "Café Web",
  workspace_id: workspace.id,
  git_url: "https://example.test/web",
  permissions: ["deploy", "containers.exec"],
};
const can = (permission: string, scope?: Scoped) =>
  scope?.permissions?.includes(permission) ?? false;

it("finds platform access pages under System with the appropriate permissions", () => {
  const accessPages = (allowed: string[]) =>
    dashboardCommands(
      [],
      (permission) => allowed.includes(permission),
      false,
      false,
      false,
    )
      .filter(({ label }) => ["Roles", "Users", "Audit log"].includes(label))
      .map(({ id, context }) => [id, context]);
  expect(accessPages([])).toEqual([["/system/roles", "System"]]);
  expect(accessPages(["users.manage", "audit.view"])).toEqual([
    ["/system/users", "System"],
    ["/system/roles", "System"],
    ["/system/audit", "System"],
  ]);
});

it("distinguishes host filtering from the workspace WAF in search", () => {
  const host = dashboardCommands(
    [],
    (permission) => permission === "network.firewall",
    false,
    false,
    false,
  );
  expect(host.find(({ label }) => label === "Host firewall")).toMatchObject({
    id: "/system/host-firewall",
    keywords: expect.stringContaining("IP"),
  });
  const team = { ...workspace, permissions: ["firewall.view"] };
  expect(
    contextualCommands(team, undefined, can).find(
      ({ label }) => label === "Workspace firewall",
    ),
  ).toMatchObject({
    id: "/workspace/studio/firewall",
    keywords: expect.stringContaining("WAF"),
  });
});

it("keeps the project and its workspace configuration together without leaking other scopes", () => {
  const editable = {
    ...project,
    permissions: ["project.settings", "logs.view", "traffic.view"],
  };
  const commands = contextualCommands(workspace, editable, can);
  expect(
    commands.find(({ label }) => label === "Project settings"),
  ).toMatchObject({
    group: "Project · Café Web",
    action: { kind: "navigate", to: "/project/web/overview" },
  });
  expect(
    commands.find(({ label }) => label === "Workspace settings"),
  ).toMatchObject({
    group: "Workspace · Studio",
    action: { kind: "navigate", to: "/workspace/studio/settings" },
  });
  expect(commands.find(({ label }) => label === "Environment")?.action).toEqual(
    { kind: "navigate", to: "/project/web/environment" },
  );
  expect(commands.some(({ label }) => label === "Firewall")).toBe(false);
  expect(
    contextualCommands(workspace, project, can).some(
      ({ label }) => label === "Project settings",
    ),
  ).toBe(false);
  expect(
    contextualCommands(workspace, undefined, can).every(
      ({ group }) => group === "Workspace · Studio",
    ),
  ).toBe(true);
  expect(contextualCommands(undefined, undefined, can)).toEqual([]);
});

it("finds named resources across workspaces while preserving their destination and scope", () => {
  const other = { id: "other", name: "Operations" };
  const commands = [
    ...workspaceCommands({ workspace, projects: [project] }, can),
    ...workspaceCommands(
      {
        workspace: other,
        projects: [
          {
            ...project,
            id: "worker",
            name: "Queue worker",
            workspace_id: other.id,
          },
        ],
        services: [
          {
            id: "postgres",
            name: "Production database",
            engine: "postgres",
            status: "stopped",
            workspace_id: other.id,
            version: "16",
            config: {},
            external_port: 0,
            volume_id: "",
            last_error: "",
            container: "",
            created: "",
            updated: "",
            created_by: "",
          },
        ],
        apps: [
          {
            id: "docs",
            name: "Team Wiki",
            status: "stopped",
            running: false,
            config: null,
            ports: {},
            domains: [],
            containers: {},
            recipe: {
              id: "wiki",
              name: "Wiki",
              icon: "book",
              description: "",
              version: "1",
              config_schema: { properties: {} },
              containers: [],
              volumes: [],
              http: [],
              ports: [],
              files: [],
            },
          },
        ],
      },
      can,
    ),
  ];
  expect(searchCommands(commands, "team wiki")[0]).toMatchObject({
    context: "Operations / App",
    action: { kind: "navigate", to: "/workspace/other/apps/docs" },
  });
  expect(searchCommands(commands, "production database")[0]?.action).toEqual({
    kind: "navigate",
    to: "/workspace/other/services/postgres",
  });
  expect(searchCommands(commands, "queue worker")[0]?.action).toEqual({
    kind: "navigate",
    to: "/project/worker/overview",
  });
});

it("ranks exact labels first and finds fuzzy, accent-insensitive multiword matches across fields", () => {
  const commands = workspaceCommands(
    { workspace, projects: [project], releases: [] },
    () => true,
  );
  expect(searchCommands(commands, "containers")[0]?.action).toEqual({
    kind: "navigate",
    to: "/project/web/containers",
  });
  expect(searchCommands(commands, "cafe lgs")[0]?.action).toEqual({
    kind: "navigate",
    to: "/project/web/logs",
  });
  expect(searchCommands(commands, "studio envrnmt")[0]?.label).toBe(
    "Environment",
  );
  expect(searchCommands(commands, "deploy nonexistent")).toEqual([]);
});

it("scopes deploy, runtime terminal and Files commands and never treats a volume as a terminal", () => {
  const volumes = [
    { id: "data", name: "Data" },
    { id: "project-data", name: "Attachments", project_id: project.id },
    { id: "hidden-data", name: "Cache", project_id: "unlisted-project" },
    { id: "backup", name: "Backup", purpose: "restore" },
  ] as Volume[];
  const data = {
    workspace,
    projects: [project],
    releases: [],
    volumes,
    containers: [
      {
        id: "running",
        name: "Runtime",
        project_id: project.id,
        port: 80,
        status: "running",
        active_deployment: "d",
      },
      {
        id: "stopped",
        name: "Stopped",
        project_id: project.id,
        port: 80,
        status: "stopped",
        active_deployment: "d",
      },
      {
        id: "queued",
        name: "Queued",
        project_id: project.id,
        port: 80,
        status: "running",
      },
    ],
  };
  const commands = workspaceCommands(data, can);
  expect(
    commands
      .filter(({ action }) => action.kind !== "navigate")
      .map(({ id }) => id),
  ).toEqual([
    "deploy:web",
    "terminal:containers/running",
    "files:volumes/data",
  ]);
  expect(commands.some(({ label }) => label === "Logs")).toBe(false);
  expect(commands.some(({ label }) => label === "Environment")).toBe(true);
  expect(
    workspaceCommands(
      {
        ...data,
        releases: [
          {
            id: "d",
            status: "building",
            created: "2026-01-01",
            project_id: project.id,
          },
        ],
      },
      can,
    ).some(({ action }) => action.kind === "deploy"),
  ).toBe(false);
  expect(
    dashboardCommands([workspace], can, false, false, false).map(
      ({ id }) => id,
    ),
  ).not.toContain("/system/host-firewall");
});
