import type {
  Container,
  DomainRoute,
  Project,
  Release,
} from "../services/types";
import { healthLabels, projectHealth } from "./projectHealth";

const projectNames = [
  "Marketing Site",
  "API Gateway",
  "Docs Portal",
  "Billing Worker",
  "Admin Console",
  "Auth Service",
  "Media Pipeline",
  "Analytics Engine",
  "Search Indexer",
  "Webhook Relay",
  "Status Page",
  "Edge Proxy",
  "Design System",
  "Customer Portal",
  "Notification Hub",
  "Metrics Collector",
];
const projectIcons = [
  "globe",
  "code",
  "rocket",
  "database",
  "layers",
  "terminal",
  "box",
  "activity",
] as const;
const releaseStatuses = [
  "queued",
  "building",
  "testing",
  "pre_deploy",
  "release",
  "starting",
  "ready",
  "activating",
  "running",
  "unhealthy",
  "failed",
  "superseded",
  "sleeping",
  "unknown",
] as const;

type Theme = "dark" | "light";
type Health = keyof typeof healthLabels;
type ReleaseStatus = (typeof releaseStatuses)[number];
type ProjectIcon = (typeof projectIcons)[number];
type Deployment = { status: ReleaseStatus; commit: string; time: string };
type SnapshotProject = {
  name: string;
  icon: ProjectIcon;
  health: Health;
  sleeping: boolean;
  sourceKind: "archive" | "git" | "none";
  source: string;
  sourceDetail: string;
  hasDomain: boolean;
  domain: string;
  extraDomains: number;
  running: number;
  total: number;
  latest?: Deployment;
};

export type WorkspaceSnapshotData = {
  theme: Theme;
  workspaceName: "Acme Studio";
  workspaceInitial: "A";
  accountName: "Alex Morgan";
  projects: SnapshotProject[];
  running: number;
  attention: number;
  sleeping: number;
  recentDeployments: (Deployment & Pick<SnapshotProject, "name" | "icon">)[];
};

export type WorkspaceSnapshotInput = {
  theme: Theme;
  projects: readonly Project[];
  containers: readonly Container[];
  /** Dashboard releases in newest-first order. */
  releases: readonly Release[];
  routesByProject: ReadonlyMap<string, readonly DomainRoute[] | undefined>;
};

export function buildSanitizedSnapshot({
  projects,
  containers,
  releases,
  routesByProject,
  theme,
}: WorkspaceSnapshotInput): WorkspaceSnapshotData {
  const indexes = new Map(
    projects.map((project, index) => [project.id, index]),
  );
  const owned = projects.map((): Container[] => []);
  for (const container of containers) {
    const index = indexes.get(container.project_id);
    if (index !== undefined && container.active_deployment)
      owned[index].push(container);
  }
  const latest = new Map<number, Release>();
  const recentDeployments: WorkspaceSnapshotData["recentDeployments"] = [];
  const makeDeployment = (
    release: Release,
    index: number,
    position: number,
  ): Deployment => ({
    status:
      projects[index].sleeping &&
      release.id === projects[index].active_deployment
        ? "sleeping"
        : (releaseStatuses.find((status) => status === release.status) ??
          "unknown"),
    commit: ((0x2b119d + Math.imul(position, 0x9e3779)) & 0xffffff)
      .toString(16)
      .padStart(7, "0"),
    time: `Jun 12, ${String(14 - Math.floor((position % 45) / 5)).padStart(2, "0")}:${String(45 - (position % 5) * 10).padStart(2, "0")}`,
  });
  const identity = (index: number) => ({
    name: projectNames[index] ?? `Service ${index + 1}`,
    icon: projectIcons[index % projectIcons.length],
  });
  const latestDeployments = new Map<number, Deployment>();
  let position = 0;
  for (const release of releases) {
    const index = indexes.get(release.project_id);
    if (index === undefined) continue;
    if (!release.preview_id && !latest.has(index)) {
      latest.set(index, release);
      latestDeployments.set(index, makeDeployment(release, index, position));
    }
    if (recentDeployments.length < 5) {
      recentDeployments.push({
        ...identity(index),
        ...makeDeployment(release, index, position),
      });
    }
    position++;
  }
  const sanitized = projects.map((project, index): SnapshotProject => {
    const label = identity(index);
    const slug = label.name.toLowerCase().replace(/ /g, "-");
    const sourceKind = project.source_archive
      ? "archive"
      : project.github?.repository || project.git_url
        ? "git"
        : "none";
    const hosts = new Set(
      routesByProject
        .get(project.id)
        ?.map((route) => route.host)
        .filter(Boolean),
    );
    return {
      ...label,
      health: projectHealth(project, owned[index], latest.get(index)),
      sleeping: !!project.sleeping,
      sourceKind,
      source:
        sourceKind === "archive"
          ? "release-bundle.zip"
          : sourceKind === "git"
            ? `acme/${slug}`
            : "No source connected",
      sourceDetail:
        sourceKind === "archive"
          ? "."
          : sourceKind === "git"
            ? "main"
            : "No branch selected",
      hasDomain: hosts.size > 0,
      domain: hosts.size ? `${slug}.example.dev` : "No domain connected",
      extraDomains: Math.max(0, hosts.size - 1),
      running: owned[index].filter(
        (container) => container.status === "running",
      ).length,
      total: owned[index].length,
      latest: latestDeployments.get(index),
    };
  });
  return {
    theme: theme === "light" ? "light" : "dark",
    workspaceName: "Acme Studio",
    workspaceInitial: "A",
    accountName: "Alex Morgan",
    projects: sanitized,
    running: containers.filter((container) => {
      const index = indexes.get(container.project_id);
      return (
        index !== undefined &&
        !projects[index].sleeping &&
        container.status === "running"
      );
    }).length,
    attention: sanitized.filter((project) => project.health === "attention")
      .length,
    sleeping: sanitized.filter((project) => project.sleeping).length,
    recentDeployments,
  };
}

const palettes = {
  dark: {
    backdrop: "#1a1c1b",
    capsule: "#242725",
    card: "#343934",
    inset: "#252925",
    edge: "#ffffff0d",
    border: "#ffffff12",
    strong: "#ffffff26",
    field: "#242824",
    text: "#eeeff1",
    muted: "#d0d6ce",
    faint: "#bdc6ba",
    selected: "#eef1ea",
    selectedText: "#242923",
    primary: "#3e4d31",
    primaryText: "#d3e5b4",
    attention: "#453a26",
    attentionText: "#f5dba6",
    resting: "#383348",
    restingText: "#dfd4fa",
    mint: "#2a4037",
    blue: "#2c3e52",
    blueText: "#c5e0ff",
    lavender: "#3c3450",
    lavenderText: "#e1d2ff",
    success: "#b7e58a",
    successBg: "#b7e58a12",
    error: "#f2a59c",
    errorBg: "#f2a59c12",
    brand: "#bef264",
    brandEnd: "#bef264",
  },
  light: {
    backdrop: "#e4e6e3",
    capsule: "#f0f1ee",
    card: "#fff",
    inset: "#fff",
    edge: "#ffffffb3",
    border: "#242e2410",
    strong: "#242e2429",
    field: "#f6f7f3",
    text: "#242a25",
    muted: "#51594e",
    faint: "#5f685b",
    selected: "#292e29",
    selectedText: "#fff",
    primary: "#e8f2d8",
    primaryText: "#4c602d",
    attention: "#fff0cf",
    attentionText: "#70501b",
    resting: "#ece5fb",
    restingText: "#625080",
    mint: "#e2f3e9",
    blue: "#e1efff",
    blueText: "#355b83",
    lavender: "#eee5fc",
    lavenderText: "#65458b",
    success: "#40621c",
    successBg: "#e6f5ce",
    error: "#ad4135",
    errorBg: "#c34c4010",
    brand: "#4d7c0f",
    brandEnd: "#242a25",
  },
};

const iconPaths = {
  globe:
    "M22 12a10 10 0 1 0-20 0 10 10 0 0 0 20 0ZM2 12h20M12 2a15 15 0 0 1 0 20 15 15 0 0 1 0-20Z",
  code: "m8 6-6 6 6 6m8-12 6 6-6 6",
  rocket:
    "M4.5 16.5C3 17.8 2 22 2 22s4.2-1 5.5-2.5M12 15l-3-3c3-7 8-10 13-10 0 5-3 10-10 13ZM9 12H4l-2 5h5m5-2v5l5-2v-5m-1-5h.01",
  database:
    "M20 5a8 3 0 1 0-16 0 8 3 0 1 0 16 0ZM4 5v14c0 4 16 4 16 0V5M4 12c0 4 16 4 16 0",
  layers: "m12 2 10 5-10 5L2 7Zm10 10-10 5-10-5m20 5-10 5-10-5",
  terminal: "m4 6 6 6-6 6m8 0h8",
  box: "m12 2 9 5v10l-9 5-9-5V7Zm0 10 9-5m-9 5L3 7m9 5v10",
  activity: "M2 12h5l3-9 4 18 3-9h5",
  search: "M16 10a6 6 0 1 0-12 0 6 6 0 0 0 12 0Zm-2 5 6 6",
  chevron: "m6 9 6 6 6-6",
  next: "M4 12h15m-6-6 6 6-6 6",
  grid: "M3 3h7v7H3zm11 0h7v7h-7ZM3 14h7v7H3zm11 0h7v7h-7Z",
  app: "M3 4h18v16H3Zm0 5h18",
  branch:
    "M6 7v10m12-10a6 6 0 0 1-6 6H6M8 5a2 2 0 1 0-4 0 2 2 0 0 0 4 0Zm0 14a2 2 0 1 0-4 0 2 2 0 0 0 4 0ZM20 5a2 2 0 1 0-4 0 2 2 0 0 0 4 0Z",
  folder: "M3 5h6l2 3h10v11H3Z",
  archive: "M3 4h18v5H3Zm2 5v11h14V9m-9 4h4",
  map: "m3 6 6-3 6 3 6-3v15l-6 3-6-3-6 3Zm6-3v15m6-12v15",
  history: "M3 12a9 9 0 1 1 3 7m-3-12v5h5m4-5v5l3 2",
  plus: "M12 5v14M5 12h14",
  camera: "M3 7h4l2-3h6l2 3h4v13H3Zm13 6a4 4 0 1 0-8 0 4 4 0 0 0 8 0Z",
  sidebar: "M3 4h18v16H3Zm6 0v16m7-12-4 4 4 4",
  key: "M13 9a5 5 0 1 0-8 4l-3 3v5h5l3-3v-3l2-2m-5-4h.01",
  server: "M3 3h18v7H3zm0 11h18v7H3ZM7 6.5h.01M7 17.5h.01",
  users:
    "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2m20 0v-2a4 4 0 0 0-3-4m-5-7a5 5 0 1 0-10 0 5 5 0 0 0 10 0Zm3-5a5 5 0 0 1 0 10",
  storage: "M3 13l3-8h12l3 8v6H3Zm0 0h18m-13 3h.01m4 0h.01",
  settings: "M4 6h16M4 12h16M4 18h16M8 4v4m8 2v4m-6 2v4",
} as const;

function escapeXml(value: string | number) {
  return String(value).replace(
    /[&<>"']/g,
    (c) =>
      ({
        "&": "&amp;",
        "<": "&lt;",
        ">": "&gt;",
        '"': "&quot;",
        "'": "&apos;",
      })[c]!,
  );
}

export function renderWorkspaceSnapshotSvg(snapshot: WorkspaceSnapshotData) {
  const p = palettes[snapshot.theme];
  const width = 1440,
    bodyX = 228,
    contentX = 258,
    contentWidth = 1134;
  const top = 354,
    statGap = 14,
    gap = 28,
    railWidth = 280,
    directoryWidth = contentWidth - gap - railWidth;
  const railX = contentX + directoryWidth + gap,
    rowHeight = 184,
    rowsY = top + 70;
  const directoryHeight =
    70 + Math.max(1, snapshot.projects.length) * rowHeight;
  const activityY = top + 288;
  const activityHeight = Math.max(
    100,
    49 + snapshot.recentDeployments.length * 62,
  );
  const mapY = activityY + activityHeight + 20;
  const height = Math.max(860, top + directoryHeight + 32, mapY + 64);
  const rect = (
    x: number,
    y: number,
    w: number,
    h: number,
    r: number,
    fill: string,
    border = "none",
    stroke = 1,
  ) =>
    `<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="${r}" fill="${fill}" stroke="${border}" stroke-width="${stroke}"/>`;
  const text = (
    x: number,
    y: number,
    value: string | number,
    size = 13,
    fill: string = p.text,
    weight = 400,
    anchor = "start",
  ) =>
    `<text x="${x}" y="${y}" fill="${fill}" font-size="${size}" font-weight="${weight}" text-anchor="${anchor}">${escapeXml(value)}</text>`;
  const icon = (
    name: keyof typeof iconPaths,
    x: number,
    y: number,
    size: number,
    color: string = p.muted,
  ) =>
    `<path d="${iconPaths[name]}" transform="translate(${x} ${y}) scale(${size / 24})" fill="none" stroke="${color}" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round"/>`;
  const line = (x: number, y: number, w: number) =>
    `<path d="M${x} ${y}h${w}" stroke="${p.border}"/>`;
  const iconTile = (
    name: keyof typeof iconPaths,
    x: number,
    y: number,
    size: number,
    fill: string,
    color: string,
  ) =>
    rect(x, y, size, size, Math.min(size / 3, 14), fill) +
    icon(name, x + size / 4, y + size / 4, size / 2, color);
  const statusColors = (status: ReleaseStatus | Health) =>
    status === "running"
      ? [p.successBg, p.success]
      : status === "failed" || status === "unhealthy" || status === "attention"
        ? [p.errorBg, p.error]
        : status === "sleeping"
          ? [p.resting, p.restingText]
          : status === "deploying"
            ? [p.attention, p.attentionText]
            : [p.card, p.muted];
  const badge = (
    x: number,
    y: number,
    label: string,
    status: ReleaseStatus | Health,
    arrow = false,
  ) => {
    const [fill, color] = statusColors(status);
    const w = 20 + label.length * 6.4 + (arrow ? 15 : 0);
    return {
      w,
      markup:
        rect(x, y, w, 25, 13, fill, p.border) +
        text(
          x + (w - (arrow ? 13 : 0)) / 2,
          y + 16,
          label,
          11,
          color,
          500,
          "middle",
        ) +
        (arrow ? icon("next", x + w - 20, y + 7, 11, color) : ""),
    };
  };
  const glow = (name: string, color: string) =>
    `<radialGradient id="${name}" cx="0" cy="0" r="0.85" gradientTransform="scale(.95 .95)"><stop stop-color="${color}"/><stop offset="1" stop-color="${color}" stop-opacity="0"/></radialGradient>`;
  const surface = (
    x: number,
    y: number,
    w: number,
    h: number,
    radius: number,
    tint?: string,
  ) =>
    rect(x, y, w, h, radius, p.card, p.edge) +
    (tint ? rect(x, y, w, h, radius, `url(#${tint})`) : "");

  const sidebarItem = (key: keyof typeof iconPaths, label: string, y: number) =>
    icon(key, 21, y - 12, 15) + text(45, y, label, 12, p.muted);
  const sidebar = [
    `<g transform="translate(20 22) scale(.065)" shape-rendering="crispEdges" fill="${p.brand}">
      <path d="M149 0h66v43h-66z M111 43h142v38h-142z M111 81h38v39h-38z M215 81h38v39h-38z M74 120h75v39h-75z M215 120h75v39h-75z M37 159h112v38h-112z M215 159h112v38h-112z M0 197h74v39h-74z M149 197h66v39h-66z M290 197h74v39h-74z M0 236h37v38h-37z M149 236h66v38h-66z M327 236h37v38h-37z"/>
      <path fill-opacity=".37" d="M74 81h37v39h-37z M253 81h37v39h-37z M74 197h37v39h-37z M253 197h37v39h-37z M37 236h37v38h-37z M290 236h37v38h-37z M158 274h48v46h-48z"/>
    </g>`,
    text(49, 39, "startship", 18, p.brandEnd, 700),
    icon("sidebar", 191, 23, 16),
    rect(10, 60, 168, 46, 11, p.field, p.border),
    rect(19, 70, 26, 26, 8, p.lavender),
    text(32, 88, snapshot.workspaceInitial, 12, p.lavenderText, 600, "middle"),
    text(55, 79, "Workspace", 10, p.faint),
    text(55, 94, snapshot.workspaceName, 12, p.text, 550),
    icon("chevron", 154, 77, 13),
    rect(182, 65, 36, 36, 18, p.card),
    icon("search", 191, 74, 18),
    text(20, 145, "Workspace", 11, p.faint, 500),
    rect(10, 158, 208, 36, 18, p.selected),
    icon("grid", 21, 168, 15, p.selectedText),
    text(45, 180, "Projects", 12, p.selectedText, 550),
    sidebarItem("map", "Map", 217),
    sidebarItem("app", "Apps", 254),
    sidebarItem("database", "Services", 291),
    sidebarItem("key", "Env Groups", 328),
    text(20, 375, "Workflows", 11, p.faint, 500),
    sidebarItem("layers", "Build Bot", 410),
    text(20, 455, "Infrastructure", 11, p.faint, 500),
    sidebarItem("activity", "Networks", 493),
    sidebarItem("storage", "Volumes", 530),
    sidebarItem("history", "Backups", 567),
    sidebarItem("globe", "Domains", 604),
    sidebarItem("key", "Certificates", 641),
    text(20, 687, "Manage", 11, p.faint, 500),
    sidebarItem("users", "Members", 724),
    sidebarItem("settings", "Workspace settings", 761),
    line(10, height - 57, 208),
    rect(17, height - 44, 26, 26, 13, p.blue),
    text(30, height - 27, "A", 12, p.blueText, 600, "middle"),
    text(51, height - 27, snapshot.accountName, 12),
    icon("chevron", 157, height - 37, 13),
    icon("server", 194, height - 38, 15),
  ].join("");

  const statWidth = (contentWidth - 3 * statGap) / 4;
  const stats = (
    [
      ["Projects", snapshot.projects.length, "primary", p.primaryText],
      ["Running containers", snapshot.running, undefined, p.muted],
      [
        "Needs attention",
        snapshot.attention,
        snapshot.attention ? "attention" : undefined,
        snapshot.attention ? p.attentionText : p.muted,
      ],
      [
        "Sleeping",
        snapshot.sleeping,
        snapshot.sleeping ? "resting" : undefined,
        snapshot.sleeping ? p.restingText : p.muted,
      ],
    ] as const
  )
    .map(([label, number, tint, color], index) => {
      const x = contentX + index * (statWidth + statGap);
      return (
        surface(x, 216, statWidth, 114, 20, tint) +
        text(x + 22, 249, label, 13, color, 500) +
        text(x + 22, 300, number, 34, p.text, index === 0 ? 500 : 400)
      );
    })
    .join("");

  const projects = snapshot.projects
    .map((project, index) => {
      const x = contentX + 10,
        y = rowsY + index * rowHeight,
        w = directoryWidth - 20,
        deployX = x + 304,
        runtimeX = x + 552;
      const health = badge(
        0,
        y + 31,
        healthLabels[project.health],
        project.health,
        true,
      );
      const domain = project.extraDomains
        ? `${project.domain}   +${project.extraDomains}`
        : project.domain;
      const deployment = project.latest;
      const deploymentBadge =
        deployment &&
        badge(
          deployX,
          y + 131,
          deployment.status.replace(/_/g, " "),
          deployment.status,
        );
      const runtime = project.sleeping
        ? "Stopped while idle"
        : project.total
          ? `${project.running} / ${project.total} running`
          : project.health === "running"
            ? "Static deployment"
            : "No runtime containers";
      return (
        rect(x, y, w, rowHeight - 12, 16, p.inset, p.border) +
        iconTile(project.icon, x + 20, y + 20, 46, p.lavender, p.lavenderText) +
        text(x + 78, y + 38, project.name, 16, p.text, 600) +
        icon("globe", x + 78, y + 48, 13) +
        text(x + 97, y + 59, domain, 12, p.muted) +
        `<g transform="translate(${x + w - health.w - 20} 0)">${health.markup}</g>` +
        line(x + 20, y + 84, w - 40) +
        text(x + 20, y + 103, "Source", 11, p.muted) +
        icon(
          project.sourceKind === "archive" ? "archive" : "code",
          x + 20,
          y + 111,
          14,
        ) +
        text(x + 40, y + 123, project.source, 13, p.text, 550) +
        icon(
          project.sourceKind === "archive" ? "folder" : "branch",
          x + 20,
          y + 136,
          13,
        ) +
        text(x + 39, y + 147, project.sourceDetail, 11, p.faint) +
        text(deployX, y + 103, "Latest deployment", 11, p.muted) +
        icon("rocket", deployX, y + 111, 14) +
        text(
          deployX + 20,
          y + 123,
          deployment?.commit ?? "Not deployed yet",
          13,
          p.text,
          550,
        ) +
        (deployment && deploymentBadge
          ? deploymentBadge.markup +
            text(
              deployX + 8 + deploymentBadge.w,
              y + 147,
              deployment.time,
              11,
              p.faint,
            )
          : text(
              deployX,
              y + 147,
              "Your first release will appear here",
              11,
              p.faint,
            )) +
        text(runtimeX, y + 103, "Runtime", 11, p.muted) +
        icon("box", runtimeX, y + 111, 14) +
        text(runtimeX + 20, y + 123, runtime, 13, p.text, 550) +
        (project.total
          ? text(
              runtimeX,
              y + 147,
              `${project.total} ${project.total === 1 ? "container" : "containers"}`,
              11,
              p.faint,
            )
          : "")
      );
    })
    .join("");

  const searchX = contentX + directoryWidth - 236;
  const directory =
    surface(contentX, top, directoryWidth, directoryHeight, 22) +
    rect(contentX + 16, top + 20, 109, 28, 14, p.selected) +
    text(
      contentX + 28,
      top + 38,
      `All projects   ${snapshot.projects.length}`,
      12,
      p.selectedText,
      500,
    ) +
    text(
      contentX + 140,
      top + 38,
      `Needs attention   ${snapshot.attention}`,
      12,
      p.muted,
    ) +
    text(
      contentX + 260,
      top + 38,
      `Sleeping   ${snapshot.sleeping}`,
      12,
      p.muted,
    ) +
    rect(searchX, top + 16, 220, 36, 10, p.inset, p.strong) +
    icon("search", searchX + 11, top + 26, 16) +
    text(searchX + 36, top + 39, "Find a project", 13, p.faint) +
    (projects ||
      iconTile(
        "box",
        contentX + directoryWidth / 2 - 19,
        top + 88,
        38,
        p.blue,
        p.blueText,
      ) +
        text(
          contentX + directoryWidth / 2,
          top + 151,
          "No projects yet",
          15,
          p.text,
          600,
          "middle",
        ) +
        text(
          contentX + directoryWidth / 2,
          top + 174,
          "Connect a repository to ship your first project.",
          12,
          p.muted,
          400,
          "middle",
        ));

  const rail =
    surface(railX, top, railWidth, 260, 22, "mint") +
    text(railX + 20, top + 33, "Infrastructure", 15, p.text, 550) +
    (
      [
        ["database", "Services", "Databases & caches"],
        ["app", "Apps", "Ready-to-run software"],
        ["globe", "Domains", "Routes & hostnames"],
      ] as const
    )
      .map(([key, label, subtitle], index) => {
        const y = top + 60 + 63 * index;
        return (
          iconTile(
            key,
            railX + 20,
            y + 5,
            34,
            index === 1 ? p.lavender : p.blue,
            index === 1 ? p.lavenderText : p.blueText,
          ) +
          text(railX + 66, y + 19, label, 13, p.text, 550) +
          text(railX + 66, y + 35, subtitle, 11, p.muted) +
          icon("next", railX + 245, y + 14, 14) +
          (index < 2 ? line(railX + 20, y + 48, 240) : "")
        );
      })
      .join("") +
    surface(railX, activityY, railWidth, activityHeight, 22, "lavender") +
    text(railX + 20, activityY + 33, "Recent deployments", 15, p.text, 550) +
    icon("activity", railX + 244, activityY + 21, 16) +
    (snapshot.recentDeployments.length
      ? snapshot.recentDeployments
          .map((item, index) => {
            const y = activityY + 49 + index * 62;
            const status = badge(
              0,
              y + 8,
              item.status.replace(/_/g, " "),
              item.status,
            );
            return (
              iconTile(item.icon, railX + 20, y + 6, 28, p.blue, p.blueText) +
              text(railX + 56, y + 15, item.name, 12, p.text, 550) +
              text(
                railX + 56,
                y + 32,
                `${item.commit} · ${item.time}`,
                10,
                p.faint,
              ) +
              `<g transform="translate(${railX + railWidth - status.w - 13} 0)">${status.markup}</g>` +
              (index + 1 < snapshot.recentDeployments.length
                ? line(railX + 20, y + 50, 240)
                : "")
            );
          })
          .join("")
      : text(
          railX + 20,
          activityY + 65,
          "Your first release starts with a deploy.",
          11,
          p.muted,
        )) +
    icon("map", railX + 4, mapY + 5, 17) +
    text(railX + 32, mapY + 15, "Workspace map", 13, p.text, 550) +
    text(
      railX + 32,
      mapY + 32,
      "Explore resources and connections",
      11,
      p.muted,
    ) +
    icon("next", railX + 252, mapY + 8, 14);

  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" font-family="system-ui, sans-serif">
    <title>Private workspace snapshot</title>
    <defs>${glow("primary", p.primary)}${glow("attention", p.attention)}${glow("resting", p.resting)}${glow("mint", p.mint)}${glow("lavender", p.lavender)}</defs>
    ${rect(0, 0, width, height, 0, p.backdrop)}
    ${rect(bodyX, 8, width - bodyX - 8, height - 16, 26, p.capsule, p.edge, 2)}
    ${sidebar}
    ${rect(contentX, 54, 44, 44, 15, p.blue)}
    ${text(contentX + 22, 81, snapshot.workspaceInitial, 18, p.blueText, 600, "middle")}
    ${text(contentX + 54, 55, snapshot.workspaceName.toUpperCase(), 10, p.faint, 650)}
    ${text(contentX + 54, 97, "Projects", 32, p.text, 450)}
    ${rect(1014, 58, 134, 36, 18, p.capsule, p.strong)}
    ${icon("camera", 1026, 68, 16)}${text(1048, 81, "Share snapshot", 13, p.text, 500)}
    ${rect(1156, 58, 96, 36, 18, p.capsule, p.strong)}
    ${icon("layers", 1167, 68, 16)}${text(1189, 81, "Blueprint", 13, p.text, 500)}
    ${rect(1260, 58, 132, 36, 18, "#bef264")}${icon("plus", 1276, 68, 16, "#242923")}
    ${text(1298, 81, "New project", 13, "#242923", 600)}
    ${rect(contentX, 138, 230, 54, 27, p.card, p.border)}
    ${rect(contentX + 5, 143, 96, 44, 22, p.selected)}
    ${icon("grid", contentX + 19, 158, 14, p.selectedText)}${text(contentX + 40, 170, "Projects", 12, p.selectedText, 500)}
    ${icon("history", contentX + 118, 158, 14)}${text(contentX + 139, 170, "Audit Activity", 12, p.muted)}
    ${stats}${directory}${rail}
  </svg>`;
  return { svg, width, height };
}

export async function renderWorkspaceSnapshotPng(
  snapshot: WorkspaceSnapshotData,
  scale = 2,
): Promise<Blob> {
  if (!Number.isFinite(scale) || scale <= 0)
    throw new Error("Invalid snapshot scale");
  const { svg, width, height } = renderWorkspaceSnapshotSvg(snapshot);
  const rasterScale = Math.min(
    scale,
    16384 / Math.max(width, height),
    Math.sqrt(16_000_000 / (width * height)),
  );
  const url = URL.createObjectURL(
    new Blob([svg], { type: "image/svg+xml;charset=utf-8" }),
  );
  try {
    const image = new Image();
    await new Promise<void>((resolve, reject) => {
      image.onload = () => resolve();
      image.onerror = () =>
        reject(new Error("Could not load the snapshot image"));
      image.src = url;
    });
    const canvas = document.createElement("canvas");
    canvas.width = Math.max(1, Math.floor(width * rasterScale));
    canvas.height = Math.max(1, Math.floor(height * rasterScale));
    const context = canvas.getContext("2d");
    if (!context) throw new Error("Canvas unavailable");
    context.drawImage(image, 0, 0, canvas.width, canvas.height);
    return await new Promise((resolve, reject) => {
      canvas.toBlob((blob) => {
        if (blob) resolve(blob);
        else reject(new Error("Could not encode the snapshot image"));
      }, "image/png");
    });
  } finally {
    URL.revokeObjectURL(url);
  }
}
