import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WorkspaceMapView } from "./WorkspaceMapView";

const state = vi.hoisted(() => ({
  empty: false,
  error: null as Error | null,
  pending: false,
  live: "connected",
  shared: false,
  isolated: false,
  expanded: false,
  viaNetwork: false,
}));
vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  const data = [
    {
      data: state.empty ? [] : [{ id: "p", name: "Website" }],
      error: state.error,
      isPending: state.pending,
    },
    { data: [{ project_id: "p", active_deployment: "r", status: "running" }] },
    { data: [{ project_id: "p", status: "running", created: "2026-01-01" }] },
  ];
  const empty: never[] = [];
  const sharedProjects = [
    { id: "p", name: "Website" },
    { id: "q", name: "Worker" },
  ];
  const isolatedProjects = [{ id: "alone", name: "Isolated" }];
  const emptyQuery = { data: undefined };
  const routeResults = {
    data: [[{ host: "website.example.com" }]],
    isPending: false,
  };
  const noRoutes = { data: [], isPending: false };
  const apps = {
    data: {
      apps: [
        {
          id: "app",
          name: "Wiki",
          recipe: { name: "Wiki.js" },
          status: "running",
          domains: [{ host: "wiki.example.com" }],
        },
      ],
    },
  };
  const domains = {
    data: { domains: [{ id: "other", name: "unused.example.com" }] },
  };
  return {
    ...actual,
    useQueries: ({ combine }: { combine?: unknown }) =>
      combine
        ? state.expanded
          ? routeResults
          : noRoutes
        : [
            {
              ...data[0],
              data: state.empty
                ? empty
                : state.isolated
                  ? isolatedProjects
                  : state.shared
                    ? sharedProjects
                    : data[0].data,
              error: state.error,
              isPending: state.pending,
            },
            data[1],
            data[2],
            state.expanded ? apps : emptyQuery,
            state.expanded ? domains : emptyQuery,
          ],
  };
});
vi.mock("../../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { name: "Studio" } }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ openNavigation: vi.fn() }),
}));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveProjects: vi.fn(),
  useLiveSubscription: () => null,
  useLiveStatus: () => state.live,
}));
vi.mock("../../services/services", () => {
  const hooks = {
    useServices: () => ({
      data: {
        services: state.empty
          ? []
          : [
              {
                id: "s",
                name: "Database",
                engine: "postgresql",
                version: "17",
                status: "running",
                volume_id: "v",
              },
              {
                id: "other",
                name: "Unattached",
                engine: "valkey",
                version: "8",
                status: "stopped",
              },
            ],
      },
    }),
    useVolumes: () => ({
      data: {
        volumes: state.empty
          ? []
          : [
              {
                id: "v",
                name: "Database data",
                size_bytes: 1024,
                size_updated: "2026-01-01",
              },
              {
                id: "mount",
                name: "Uploads",
                project_id: "p",
                mount_path: "/uploads",
                size_bytes: 2048,
                size_updated: "2026-01-01",
              },
              { id: "loose", name: "Loose volume", size_bytes: 0 },
            ],
      },
    }),
  };
  const services = hooks.useServices(),
    volumes = hooks.useVolumes(),
    link = (from: string, alias: string) => ({
      id: from,
      from: { kind: "project", id: from },
      to: { kind: "service", id: "s" },
      alias,
    }),
    connections = {
      data: { connections: [link("p", "db"), link("q", "shared-db")] },
    },
    emptyConnections = { data: { connections: [] } };
  const emptyServices = { data: { services: [] } },
    emptyVolumes = { data: { volumes: [] } };
  const emptyNetworks = { data: { networks: [] } };
  const sharedNetwork = {
    data: {
      networks: [
        {
          id: "shared",
          name: "Shared network",
          members: [
            { kind: "project", id: "p" },
            { kind: "service", id: "s" },
          ],
        },
      ],
    },
  };
  const networks = {
    data: {
      networks: [
        {
          id: "n",
          name: "Private bridge",
          members: [
            { kind: "app", id: "app" },
            { kind: "service", id: "s" },
          ],
        },
      ],
    },
  };
  return {
    useServices: () => (state.empty ? emptyServices : services),
    useVolumes: () => (state.empty ? emptyVolumes : volumes),
    useConnections: () =>
      state.empty || state.viaNetwork ? emptyConnections : connections,
    useNetworks: () =>
      state.viaNetwork
        ? sharedNetwork
        : state.expanded
          ? networks
          : emptyNetworks,
  };
});

beforeEach(() => {
  state.empty = false;
  state.error = null;
  state.pending = false;
  state.live = "connected";
  state.shared = false;
  state.isolated = false;
  state.expanded = false;
  state.viaNetwork = false;
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
});
afterEach(() => vi.restoreAllMocks());
function setup() {
  render(
    <MemoryRouter initialEntries={["/workspace/w/map"]}>
      <Routes>
        <Route
          path="/workspace/:workspaceId/map"
          element={<WorkspaceMapView />}
        />
      </Routes>
    </MemoryRouter>,
  );
  return userEvent.setup();
}
describe("workspace map view", () => {
  it("shows apps, networks and public route hosts with type and state indicators", () => {
    state.expanded = true;
    setup();
    const app = within(screen.getByRole("region", { name: "apps" })).getByRole(
      "link",
      { name: /^Wiki Wiki.js running/ },
    );
    expect(app).toHaveAttribute("href", "/workspace/w/apps/app");
    expect(within(app).getByText("App")).toBeVisible();
    const network = within(
      screen.getByRole("region", { name: "networks" }),
    ).getByRole("link", { name: /Private bridge/ });
    expect(within(network).getByText("2 visible members")).toBeVisible();
    expect(within(network).getByText("· configured")).toBeVisible();
    const domains = within(screen.getByRole("region", { name: "domains" }));
    expect(domains.getByText("website.example.com")).toHaveAttribute(
      "title",
      "website.example.com",
    );
    expect(
      domains.getByRole("link", { name: /^website.example.com.*routed/ }),
    ).toHaveAttribute("href", "/project/p/domains");
    expect(
      domains.getByRole("link", { name: /^wiki.example.com.*routed/ }),
    ).toHaveAttribute("href", "/workspace/w/apps/app");
    expect(
      domains.getByRole("link", { name: /^unused.example.com.*registered/ }),
    ).toHaveAttribute("href", "/workspace/w/domains");
  });
  it("highlights matches across types, focuses a result, and clears with Escape", async () => {
    state.expanded = true;
    const user = setup();
    const search = screen.getByRole("searchbox", {
      name: "Search map resources",
    });
    const domain = screen.getByRole("link", { name: /^wiki.example.com/ });
    await user.type(search, "WIKI");
    expect(screen.getByText("2 matches")).toBeVisible();
    expect(domain).toHaveClass("is-match");
    expect(
      screen.getByRole("link", { name: /^Database postgresql/ }),
    ).toHaveClass("is-dimmed");
    await user.click(
      screen.getByRole("button", { name: "wiki.example.com Domain" }),
    );
    expect(domain).toHaveFocus();
    expect(
      screen.queryByRole("list", { name: "Map search results" }),
    ).not.toBeInTheDocument();
    await user.clear(search);
    await user.type(search, "service DB{Enter}");
    expect(
      screen.getByRole("link", { name: /^Database postgresql/ }),
    ).toHaveFocus();
    await user.clear(search);
    await user.type(search, "no-such-resource");
    expect(screen.getByText("No resources match your search.")).toBeVisible();
    await user.keyboard("{Escape}");
    expect(search).toHaveValue("");
  });
  it("supports button and wheel zoom, drag panning and recentering", async () => {
    const user = setup();
    const frame = document.querySelector<HTMLDivElement>(".map-viewport")!;
    Object.defineProperties(frame, {
      clientWidth: { value: 600 },
      clientHeight: { value: 400 },
      setPointerCapture: { value: vi.fn() },
    });
    const zoom = screen.getByLabelText("Map zoom");
    await user.click(screen.getByRole("button", { name: "Zoom in" }));
    expect(zoom).toHaveTextContent("125%");
    await user.click(screen.getByRole("button", { name: "Zoom out" }));
    expect(zoom).toHaveTextContent("100%");
    fireEvent.wheel(frame, { deltaY: -100 });
    expect(zoom).toHaveTextContent("125%");
    frame.scrollLeft = 0;
    frame.scrollTop = 0;
    const pointer = (type: string, clientX: number, clientY: number) => {
      const event = new MouseEvent(type, { bubbles: true, clientX, clientY });
      Object.defineProperty(event, "pointerId", { value: 1 });
      fireEvent(frame, event);
    };
    pointer("pointerdown", 120, 100);
    pointer("pointermove", 60, 72);
    pointer("pointerup", 60, 72);
    expect(frame.scrollLeft).toBe(60);
    expect(frame.scrollTop).toBe(28);
    expect(frame).not.toHaveClass("is-dragging");
    await user.click(screen.getByRole("button", { name: "Recenter map" }));
    expect(zoom).toHaveTextContent("100%");
  });
  it("shows node statuses as text without a connected-updates indicator", () => {
    setup();
    const database = screen.getByRole("link", { name: /^Database postgresql/ });
    expect(within(database).getByText("· running")).toBeVisible();
    const uploads = screen.getByRole("link", { name: /Uploads/ });
    expect(within(uploads).getByText("· running")).toBeVisible();
    expect(screen.queryByText("Live updates")).not.toBeInTheDocument();
  });
  it("shows when map updates are disconnected", () => {
    state.live = "disconnected";
    setup();
    expect(screen.getByText("Updates disconnected")).toBeVisible();
  });
  it("includes connection aliases and mounts in card tooltips and accessible names", () => {
    setup();
    const project = screen.getByRole("link", { name: /Website/ });
    expect(project).toHaveAttribute(
      "title",
      expect.stringContaining("Connections: db, /uploads"),
    );
    expect(project).toHaveAccessibleName(
      expect.stringContaining("Connections: db, /uploads"),
    );
    expect(
      screen.getByRole("link", { name: /^Database postgresql/ }),
    ).toHaveAttribute("title", expect.stringContaining("Connections: db"));
    expect(
      screen.getByRole("link", { name: /Unattached/ }),
    ).not.toHaveAttribute("title", expect.stringContaining("Connections:"));
  });
  it("puts all volumes in Volumes and reserves an invisible service lane for mounts", () => {
    setup();
    const services = within(screen.getByRole("region", { name: "services" }));
    expect(
      services.getByRole("link", { name: /^Database postgresql/ }),
    ).toBeInTheDocument();
    expect(
      services.queryByRole("link", { name: /Uploads/ }),
    ).not.toBeInTheDocument();
    const volumes = within(screen.getByRole("region", { name: "volumes" }));
    expect(volumes.getByRole("link", { name: /Uploads/ })).toHaveAttribute(
      "title",
      expect.stringContaining("/uploads · 2.0 KB"),
    );
    expect(
      volumes.getByRole("link", { name: /Database data/ }),
    ).toBeInTheDocument();
    expect(document.querySelector('[data-map-key="lane:mount"]')).toHaveClass(
      "map-lane",
    );
    expect(document.querySelectorAll(".map-edge-label")).toHaveLength(2);
    expect(
      [...document.querySelectorAll(".map-edge-label title")].map(
        (title) => title.textContent,
      ),
    ).toContain("/uploads");
  });
  it("renders a compact per-project tree with aliases, nested data volumes and orphans on narrow screens", async () => {
    vi.spyOn(window, "getComputedStyle").mockReturnValue({
      getPropertyValue: () => "1",
    } as unknown as CSSStyleDeclaration);
    const user = setup();
    const project = within(screen.getByRole("region", { name: "Website" }));
    const database = project.getByRole("link", { name: /^db → Database/ });
    expect(database).toHaveAttribute("href", "/workspace/w/services/s");
    expect(
      within(database.closest("li")!).getByRole("link", {
        name: /Database data/,
      }),
    ).toBeInTheDocument();
    expect(
      project.getByRole("link", { name: /uploads → Uploads/ }),
    ).toHaveAttribute("href", "/workspace/w/volumes");
    const orphans = within(
      screen.getByRole("region", { name: "Not connected" }),
    );
    expect(
      orphans.getByRole("link", { name: /Unattached/ }),
    ).toBeInTheDocument();
    expect(
      orphans.getByRole("link", { name: /Loose volume/ }),
    ).toBeInTheDocument();
    expect(
      orphans.queryByRole("link", { name: /Database data/ }),
    ).not.toBeInTheDocument();
    expect(document.querySelector(".map-edges")).not.toBeInTheDocument();
    await user.tab();
    await user.tab();
    await user.tab();
    await user.tab();
    await user.tab();
    expect(database).toHaveFocus();
  });
  it("repeats shared services and their data under each owning project", () => {
    state.shared = true;
    vi.spyOn(window, "getComputedStyle").mockReturnValue({
      getPropertyValue: () => "1",
    } as unknown as CSSStyleDeclaration);
    setup();
    const website = within(screen.getByRole("region", { name: "Website" }));
    const worker = within(screen.getByRole("region", { name: "Worker" }));
    expect(
      website.getByRole("link", { name: /^db → Database/ }),
    ).toBeInTheDocument();
    expect(
      worker.getByRole("link", { name: /^shared-db → Database/ }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: /Database data/ })).toHaveLength(
      2,
    );
  });
  it("groups a service and its data as connected when the only path is a shared network", () => {
    state.viaNetwork = true;
    vi.spyOn(window, "getComputedStyle").mockReturnValue({
      getPropertyValue: () => "1",
    } as unknown as CSSStyleDeclaration);
    setup();
    const website = within(screen.getByRole("region", { name: "Website" }));
    expect(
      website.getByRole("link", { name: /^Shared network/ }),
    ).toBeInTheDocument();
    const connected = within(
      screen.getByRole("region", { name: "Connected resources" }),
    );
    const database = connected.getByRole("link", {
      name: /^Database postgresql/,
    });
    const databaseTree = within(database.closest("li")!);
    expect(
      databaseTree.getByRole("link", { name: /^Shared network/ }),
    ).toBeInTheDocument();
    expect(
      databaseTree.getByRole("link", { name: /^Database data/ }),
    ).toBeInTheDocument();
    const orphans = within(
      screen.getByRole("region", { name: "Not connected" }),
    );
    expect(
      orphans.queryByRole("link", { name: /^Database/ }),
    ).not.toBeInTheDocument();
    expect(
      orphans.getByRole("link", { name: /^Unattached/ }),
    ).toBeInTheDocument();
  });
  it("keeps disconnected project trees compact and nests orphan service data only once", () => {
    state.isolated = true;
    vi.spyOn(window, "getComputedStyle").mockReturnValue({
      getPropertyValue: () => "1",
    } as unknown as CSSStyleDeclaration);
    setup();
    expect(
      within(screen.getByRole("region", { name: "Isolated" })).getByText(
        "No connections yet",
      ),
    ).toBeInTheDocument();
    const orphans = within(
      screen.getByRole("region", { name: "Not connected" }),
    );
    const database = orphans.getByRole("link", {
      name: /^Database postgresql/,
    });
    expect(
      within(database.closest("li")!).getByRole("link", {
        name: /Database data/,
      }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: /Database data/ })).toHaveLength(
      1,
    );
  });
  it("renders resource links and traces connected nodes on keyboard focus", async () => {
    const user = setup();
    const project = screen.getByRole("link", { name: /Website/ });
    expect(project).toHaveAttribute("href", "/project/p");
    expect(
      screen.getByRole("link", { name: /^Database postgresql/ }),
    ).toHaveAttribute("href", "/workspace/w/services/s");
    expect(screen.getByRole("link", { name: /Database data/ })).toHaveAttribute(
      "href",
      "/workspace/w/volumes",
    );
    expect(screen.getByText("1.0 KB")).toBeInTheDocument();
    await user.tab();
    await user.tab();
    await user.tab();
    await user.tab();
    await user.tab();
    await user.tab();
    expect(project).toHaveFocus();
    expect(screen.getByRole("link", { name: /Unattached/ })).toHaveClass(
      "is-dimmed",
    );
    expect(screen.getByRole("link", { name: /Database data/ })).not.toHaveClass(
      "is-dimmed",
    );
    await user.unhover(project);
    expect(screen.getByRole("link", { name: /Unattached/ })).toHaveClass(
      "is-dimmed",
    );
  });
  it("shows an empty workspace", () => {
    state.empty = true;
    setup();
    expect(screen.getByText("Your workspace, connected")).toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });
  it("shows failures without presenting a failed request as an empty workspace", () => {
    state.empty = true;
    state.error = new Error("Access denied");
    setup();
    expect(screen.getByRole("alert")).toHaveTextContent("Access denied");
    expect(
      screen.queryByText("Your workspace, connected"),
    ).not.toBeInTheDocument();
  });
  it("shows loading and disconnected live states honestly", () => {
    state.pending = true;
    const { unmount } = render(
      <MemoryRouter>
        <WorkspaceMapView />
      </MemoryRouter>,
    );
    expect(screen.getByRole("status")).toHaveTextContent("Loading");
    unmount();
    state.pending = false;
    state.live = "disconnected";
    setup();
    expect(screen.getByText("Updates disconnected")).toBeInTheDocument();
  });
});
