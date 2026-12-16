import { expect, it } from "vitest";
import type {
  Container,
  DomainRoute,
  Project,
  Release,
} from "../services/types";
import {
  buildSanitizedSnapshot,
  renderWorkspaceSnapshotSvg,
} from "./workspaceSnapshot";

const id = "DO_NOT_SHARE_PROJECT_ID";
const gitProject: Project = {
  id,
  name: "DO_NOT_SHARE_PROJECT_NAME",
  workspace_id: "DO_NOT_SHARE_WORKSPACE_ID",
  git_url: "https://DO_NOT_SHARE_REMOTE.invalid/DO_NOT_SHARE_REPOSITORY",
  github: {
    integration_id: "DO_NOT_SHARE_INTEGRATION",
    repository_id: 713594,
    repository: "DO_NOT_SHARE_GITHUB_REPOSITORY",
  },
  branch: "DO_NOT_SHARE_BRANCH",
  root_dir: "DO_NOT_SHARE_ROOT_DIR",
  project_icon: {
    type: "favicon",
    source: "https://DO_NOT_SHARE_ICON.invalid/icon.png",
    revision: "DO_NOT_SHARE_REVISION",
  },
  active_deployment: "DO_NOT_SHARE_RELEASE_ID",
};
const archiveProject: Project = {
  id: "DO_NOT_SHARE_ARCHIVE_PROJECT",
  name: "DO_NOT_SHARE_ARCHIVE_PROJECT_NAME",
  source_archive: "DO_NOT_SHARE_ARCHIVE.zip",
  workspace_id: gitProject.workspace_id,
  root_dir: "DO_NOT_SHARE_ARCHIVE_ROOT",
  sleeping: true,
};
const container: Container = {
  id: "DO_NOT_SHARE_CONTAINER_ID",
  name: "DO_NOT_SHARE_CONTAINER_NAME",
  project_id: id,
  active_deployment: "DO_NOT_SHARE_DEPLOYMENT_ID",
  port: 59281,
  status: "running",
};
const release: Release = {
  id: gitProject.active_deployment!,
  project_id: id,
  commit: "DO_NOT_SHARE_COMMIT_SHA",
  status: "DO_NOT_SHARE_STATUS",
  created: "2096-11-19T03:17:38Z",
  log: "DO_NOT_SHARE_LOG",
};
const route: DomainRoute = {
  id: "DO_NOT_SHARE_ROUTE_ID",
  host: "DO_NOT_SHARE_DOMAIN.invalid",
  path_prefix: "/DO_NOT_SHARE_PATH",
  strip_prefix: false,
};

it("renders only allowlisted facts and deterministic placeholders, never raw identifiers", () => {
  const input = {
    projects: [
      gitProject,
      archiveProject,
      {
        id: "DO_NOT_SHARE_EMPTY",
        name: "DO_NOT_SHARE_EMPTY_NAME",
        workspace_id: gitProject.workspace_id,
      },
    ],
    containers: [
      container,
      { ...container, project_id: "DO_NOT_SHARE_UNRELATED_PROJECT" },
    ],
    releases: [
      {
        ...release,
        id: "DO_NOT_SHARE_PREVIEW",
        preview_id: "DO_NOT_SHARE_PREVIEW_ID",
        status: "building",
      },
      release,
      { ...release, project_id: "DO_NOT_SHARE_UNRELATED_PROJECT" },
    ],
    routesByProject: new Map([
      [
        id,
        [
          route,
          { ...route, path_prefix: "/other" },
          { ...route, host: "DO_NOT_SHARE_SECOND_DOMAIN.invalid" },
        ],
      ],
    ]),
    theme: "dark",
    workspaceName: "DO_NOT_SHARE_WORKSPACE_NAME",
    accountName: "DO_NOT_SHARE_ACCOUNT_NAME",
  } as const;
  const snapshot = buildSanitizedSnapshot(input);
  expect(buildSanitizedSnapshot(input)).toEqual(snapshot);
  expect(snapshot).toMatchObject({
    workspaceName: "Acme Studio",
    workspaceInitial: "A",
    accountName: "Alex Morgan",
    running: 1,
    attention: 0,
    sleeping: 1,
    projects: [
      {
        name: "Marketing Site",
        icon: "globe",
        health: "running",
        sourceKind: "git",
        source: "acme/marketing-site",
        sourceDetail: "main",
        hasDomain: true,
        domain: "marketing-site.example.dev",
        extraDomains: 1,
        running: 1,
        total: 1,
        latest: { status: "unknown" },
      },
      {
        name: "API Gateway",
        sourceKind: "archive",
        source: "release-bundle.zip",
        sourceDetail: ".",
        health: "sleeping",
        hasDomain: false,
      },
      {
        name: "Docs Portal",
        sourceKind: "none",
        health: "not-deployed",
        hasDomain: false,
        total: 0,
      },
    ],
    recentDeployments: [
      { name: "Marketing Site", icon: "globe", status: "building" },
      { name: "Marketing Site", icon: "globe", status: "unknown" },
    ],
  });
  expect(snapshot.projects[0].latest?.commit).toMatch(/^[0-9a-f]{7}$/);
  expect(snapshot.recentDeployments[1].commit).toBe(
    snapshot.projects[0].latest?.commit,
  );
  const { svg } = renderWorkspaceSnapshotSvg(snapshot);
  for (const output of [JSON.stringify(snapshot), svg]) {
    expect(output).not.toMatch(/DO_NOT_SHARE|59281|713594|2096-11-19/);
  }
  expect(svg).not.toMatch(/foreignObject|href=|url\([^#]/);
  expect(svg).toContain("marketing-site.example.dev");
  expect(svg).toContain("Find a project");
});

it.each([
  ["dark", "#1a1c1b", "#252925"],
  ["light", "#e4e6e3", "#fff"],
] as const)(
  "renders all 24 projects and the rail in the %s palette",
  (theme, backdrop, inset) => {
    const projects = Array.from({ length: 24 }, (_, index) => ({
      ...gitProject,
      id: String(index),
    }));
    const releases = projects.map(({ id }) => ({
      ...release,
      project_id: id,
      status: "running",
    }));
    const snapshot = buildSanitizedSnapshot({
      projects,
      releases,
      containers: [],
      routesByProject: new Map(),
      theme,
    });
    expect(snapshot.recentDeployments).toHaveLength(5);
    const { svg, width, height } = renderWorkspaceSnapshotSvg(snapshot);
    expect(svg).toContain(`viewBox="0 0 ${width} ${height}"`);
    expect(svg).toContain(`fill="${backdrop}"`);
    expect(svg).toContain(`rx="16" fill="${inset}"`);
    const doc = new DOMParser().parseFromString(svg, "image/svg+xml");
    expect(doc.querySelector("parsererror")).toBeNull();
    const rows = Array.from(doc.querySelectorAll('rect[rx="16"]'));
    expect(rows).toHaveLength(24);
    expect(
      Number(rows[23].getAttribute("y")) +
        Number(rows[23].getAttribute("height")),
    ).toBeLessThan(height);
    for (const { name } of snapshot.projects)
      expect(svg).toContain(`>${name}</text>`);
    expect(svg).toContain("Service 24");
    expect(svg).toContain("Workspace map");
  },
);

it("renders an empty workspace without inventing projects or releases", () => {
  const snapshot = buildSanitizedSnapshot({
    projects: [],
    containers: [container],
    releases: [release],
    routesByProject: new Map(),
    theme: "light",
  });
  expect(snapshot).toMatchObject({
    projects: [],
    recentDeployments: [],
    running: 0,
    attention: 0,
    sleeping: 0,
  });
  const { svg } = renderWorkspaceSnapshotSvg(snapshot);
  expect(svg).toContain("No projects yet");
  expect(svg).toContain("Your first release starts with a deploy.");
  expect(svg).not.toContain("Marketing Site");
});
