import {
  QueryClient,
  QueryClientProvider,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { Heading } from "../components/Heading";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import { DashboardLayout } from "./DashboardLayout";
import { ProjectLayout } from "./ProjectLayout";
import { WorkspacesView } from "../views/WorkspacesView";
import type { Project, Workspace } from "../services/types";

vi.mock("../services/api", () => ({ request: vi.fn() }));

const session = vi.hoisted(() => ({ platformAdmin: false }));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({
    user: { username: "member", platform_admin: session.platformAdmin },
    can: (permission: string) => permission === "audit.view",
  }),
}));
vi.mock("../providers/UIProvider", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("../providers/UIProvider")>();
  return {
    ...actual,
    useUI: () =>
      actual.useUI() ?? { navigationOpen: false, setNavigation: vi.fn() },
  };
});
vi.mock("../providers/LiveProvider", () => ({
  useLiveStatus: () => "connected",
  useLiveSubscription: vi.fn(),
}));

const dialogClose = HTMLDialogElement.prototype.close;
const dialogShowModal = HTMLDialogElement.prototype.showModal;
afterEach(() => {
  session.platformAdmin = false;
  HTMLDialogElement.prototype.close = dialogClose;
  HTMLDialogElement.prototype.showModal = dialogShowModal;
  vi.unstubAllGlobals();
});

it("exposes the routed context to UI outside the shell and removes it on exit", async () => {
  HTMLDialogElement.prototype.close = vi.fn();
  const client = new QueryClient();
  client.setQueryData(queries.workspaces().queryKey, []);
  render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <MemoryRouter initialEntries={["/workspaces"]}>
          <Routes>
            <Route element={<DashboardLayout />}>
              <Route
                path="/workspaces"
                element={<Link to="/system/appearance">Open System</Link>}
              />
              <Route
                path="/system/appearance"
                element={<Link to="/outside">Leave dashboard</Link>}
              />
            </Route>
            <Route path="/outside" element={<div>Outside</div>} />
          </Routes>
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );

  const modal = document.getElementById("modal")!;
  expect(modal).toBeInTheDocument();
  expect(modal.closest(".sidebar-layout")).toBeNull();
  const root = document.documentElement;
  expect(root).toHaveAttribute("data-dashboard-context", "workspace");
  const keyboard = userEvent.setup();
  await keyboard.click(screen.getByRole("link", { name: "Open System" }));
  expect(root).toHaveAttribute("data-dashboard-context", "system");
  await keyboard.click(screen.getByRole("link", { name: "Leave dashboard" }));
  expect(root).not.toHaveAttribute("data-dashboard-context");
});

it("closes an open mobile navigation drawer when the viewport becomes desktop", async () => {
  const desktop = Object.assign(new EventTarget(), { matches: false });
  const matchMedia = vi.fn(() => desktop);
  vi.stubGlobal("matchMedia", matchMedia);
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  HTMLDialogElement.prototype.close = function () {
    this.open = false;
  };

  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.workspaces().queryKey, []);
  client.setQueryData(queries.updates().queryKey, {
    current: "0.1.0",
    commit: "abc",
    development: false,
    self_update: false,
    update_available: false,
  });
  render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <MemoryRouter initialEntries={["/workspaces"]}>
          <Routes>
            <Route element={<DashboardLayout />}>
              <Route
                path="/workspaces"
                element={<Heading title="Workspaces" />}
              />
            </Route>
          </Routes>
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );

  const keyboard = userEvent.setup();
  const openNavigation = screen.getByRole("button", {
    name: "Open navigation",
  });
  await keyboard.click(openNavigation);
  const drawer = screen.getByRole("dialog", { name: "Navigation" });
  expect(drawer).toHaveAttribute("open");
  expect(matchMedia).toHaveBeenCalledWith("(min-width: 761px)");

  function resize(matches: boolean) {
    act(() => {
      desktop.matches = matches;
      desktop.dispatchEvent(Object.assign(new Event("change"), { matches }));
    });
  }
  resize(true);
  expect(drawer).not.toHaveAttribute("open");
  expect(drawer).toBeEmptyDOMElement();

  resize(false);
  expect(drawer).not.toHaveAttribute("open");
  await keyboard.click(openNavigation);
  expect(drawer).toHaveAttribute("open");
});

it("shows workspaces skeletons instead of an empty state until the list resolves", async () => {
  HTMLDialogElement.prototype.close = vi.fn();
  let resolve: (workspaces: Workspace[]) => void = () => {};
  vi.mocked(request).mockImplementation(
    (path) =>
      (path === "workspaces"
        ? new Promise<Workspace[]>((done) => (resolve = done))
        : Promise.resolve({})) as ReturnType<typeof request>,
  );
  const client = new QueryClient();
  const { container } = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/workspaces"]}>
        <Routes>
          <Route element={<DashboardLayout />}>
            <Route path="/workspaces" element={<WorkspacesView />} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );

  expect(
    screen.getByRole("status", { name: "Loading workspaces…" }),
  ).toBeVisible();
  expect(container.querySelectorAll(".skeleton-card")).toHaveLength(3);
  expect(screen.queryByText("No workspaces yet")).not.toBeInTheDocument();
  await act(async () => resolve([]));
  expect(await screen.findByText("No workspaces yet")).toBeVisible();
});

it("keeps the dashboard sidebar visible when outlet data suspends", async () => {
  HTMLDialogElement.prototype.close = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.workspaces().queryKey, []);
  client.setQueryData(queries.updates().queryKey, {
    current: "0.1.0",
    commit: "abc",
    development: false,
    self_update: false,
    update_available: false,
  });
  let finish: (value: string) => void = () => {};
  const pending = new Promise<string>((resolve) => (finish = resolve));
  function WorkspaceContent() {
    const { data } = useSuspenseQuery({
      queryKey: ["delayed"],
      queryFn: () => pending,
    });
    return <h1>{data}</h1>;
  }
  const { container } = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/workspace/studio"]}>
        <Routes>
          <Route element={<DashboardLayout />}>
            <Route
              path="/workspace/:workspaceId"
              element={<WorkspaceContent />}
            />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );

  expect(
    screen.getByRole("complementary", { name: "Dashboard sidebar" }),
  ).toBeVisible();
  expect(container.querySelector(".sidebar-layout")).toHaveAttribute(
    "data-context",
    "workspace",
  );
  const brand = screen.getByRole("link", { name: "Startship" });
  expect(brand).toHaveClass("dashboard-brand");
  const fold = screen.getByRole("button", { name: "Collapse sidebar" });
  try {
    const keyboard = userEvent.setup();
    await keyboard.tab();
    expect(brand).toHaveFocus();
    await keyboard.tab();
    expect(fold).toHaveFocus();
    await keyboard.keyboard("{Enter}");
    expect(screen.queryByRole("link", { name: "Startship" })).toBeNull();
    expect(screen.getByRole("button", { name: "Expand sidebar" })).toBe(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    await keyboard.tab();
    expect(fold).not.toHaveFocus();
    await keyboard.tab({ shift: true });
    expect(fold).toHaveFocus();
    expect(fold).toHaveAttribute("aria-expanded", "false");
    await keyboard.keyboard(" ");
    expect(screen.getByRole("button", { name: "Collapse sidebar" })).toBe(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("link", { name: "Startship" })).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    fireEvent.click(screen.getByRole("button", { name: "Expand sidebar" }));
    expect(fold).toHaveAttribute("aria-expanded", "true");
  } finally {
    localStorage.removeItem("startship-sidebar-collapsed");
  }
  expect(screen.getByRole("status", { name: "Loading…" })).toBeVisible();
  expect(container.querySelectorAll(".skeleton-stat")).toHaveLength(3);
  await act(async () => finish("Projects"));
  expect(
    await screen.findByRole("heading", { name: "Projects" }),
  ).toBeVisible();
});

it.each([
  ["overview", "Overview", true],
  ["activity", undefined, true],
  ["deployments", "Deployments", false],
  ["logs/container-1", "Logs", false],
] as const)(
  "keeps project navigation in place while %s is loading",
  async (section, activeLink, showsTabs) => {
    HTMLDialogElement.prototype.close = vi.fn();
    const project: Project = {
      id: "api",
      workspace_id: "studio",
      name: "Production API",
      git_url: "https://github.com/example/api",
      branch: "main",
      sleeping: true,
      permissions: [],
    };
    let resolve: (value: Project) => void = () => {};
    const pending = new Promise<Project>((done) => (resolve = done));
    vi.mocked(request).mockImplementation(
      (path) =>
        (path === "projects/api" ? pending : Promise.resolve([])) as ReturnType<
          typeof request
        >,
    );
    const client = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity } },
    });
    client.setQueryData(queries.workspaces().queryKey, [
      { id: "other", name: "Other workspace" },
      { id: "studio", name: "Studio" },
    ]);
    const { container } = render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/project/api/${section}`]}>
          <Routes>
            <Route element={<DashboardLayout />}>
              <Route path="/project/:projectId" element={<ProjectLayout />}>
                <Route path="*" element={<div>Project ready</div>} />
              </Route>
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const nav = screen.getByRole("navigation", { name: "Project navigation" });
    expect(nav.closest(".sidebar-layout")).toHaveAttribute(
      "data-context",
      "project",
    );
    expect(document.documentElement).toHaveAttribute(
      "data-dashboard-context",
      "project",
    );
    const overview = within(nav).getByRole("link", { name: "Overview" });
    expect(overview).toHaveAttribute("href", "/project/api/overview");
    if (activeLink)
      expect(
        within(nav).getByRole("link", { name: activeLink }),
      ).toHaveAttribute("aria-current", "page");
    expect(within(nav).queryByRole("link", { name: "Roles" })).toBeNull();
    const sidebar = within(
      screen.getByRole("complementary", { name: "Dashboard sidebar" }),
    );
    expect(
      sidebar.getByRole("status", { name: "Loading project name" }),
    ).toBeVisible();
    expect(sidebar.getByTitle("Project")).toHaveTextContent("Project");
    expect(
      sidebar.queryByRole("button", { name: /^Workspace:/ }),
    ).not.toBeInTheDocument();
    expect(!!container.querySelector(".project-skeleton-tabs")).toBe(showsTabs);
    expect(screen.getByRole("main")).toHaveClass("project-main");
    await act(async () => resolve(project));
    expect(await screen.findByText("Project ready")).toBeVisible();
    expect(within(nav).queryByRole("link", { name: "Traffic" })).toBeNull();
    expect(
      sidebar.getByRole("button", { name: "Project: Production API" }),
    ).toBeVisible();
    expect(within(nav).queryByRole("link", { name: "main" })).toBeNull();
    expect(within(nav).getByText("sleeping")).toBeVisible();
    expect(within(nav).getByRole("link", { name: "Source" })).toHaveAttribute(
      "href",
      "/project/api/source",
    );
    expect(
      within(nav).getByRole("link", { name: "Back to workspace" }),
    ).toHaveAttribute("href", "/workspace/studio");
    expect(within(nav).getByRole("link", { name: "Overview" })).toBe(overview);
  },
);

it.each([true, false])(
  "shows the account menu with System shortcuts only for Platform Admins (admin: %s)",
  (platformAdmin) => {
    session.platformAdmin = platformAdmin;
    HTMLDialogElement.prototype.close = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity } },
    });
    client.setQueryData(queries.workspaces().queryKey, [
      { id: "studio", name: "Studio" },
      { id: "team", name: "Team" },
    ]);
    client.setQueryData(queries.updates().queryKey, {
      current: "0.1.0",
      commit: "abc",
      development: false,
      self_update: true,
      update_available: true,
    });

    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/studio"]}>
          <DashboardLayout />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    expect(
      screen.queryByText("Live updates connected"),
    ).not.toBeInTheDocument();
    expect(screen.getByText("Current").closest("a")).toHaveAttribute(
      "aria-current",
      "true",
    );
    const selector = within(
      screen.getByRole("button", { name: "Workspace: Studio" }),
    );
    expect(selector.getByText("Workspace", { exact: true })).toBeVisible();
    expect(selector.getByText("Studio")).toBeVisible();
    const account = screen.getByRole("button", { name: "Account: member" });
    const menu = document.getElementById(
      account.getAttribute("aria-controls")!,
    )!;
    const docs = screen.getByRole("link", { name: "Documentation" });
    expect(menu).toContainElement(docs);
    expect(docs).toHaveAttribute("href", "https://docs.startship.sh/");
    const shortcut = account.parentElement!.querySelector(
      "a[title='System settings']",
    );
    const systemItem = within(menu).queryByRole("link", {
      name: "System settings",
    });
    if (platformAdmin) {
      expect(shortcut).toHaveAttribute("aria-label", "System settings");
      expect(shortcut).toHaveAttribute("href", "/system/overview");
      expect(shortcut).not.toHaveAttribute("aria-current");
      expect(systemItem).toHaveAttribute("href", "/system/overview");
      expect(systemItem).toHaveTextContent(
        "System settings · Update available",
      );
    } else {
      expect(shortcut).toBeNull();
      expect(systemItem).toBeNull();
    }
  },
);

it("renders the synced GitHub avatar for a workspace and falls back to initial on error", () => {
  HTMLDialogElement.prototype.close = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.workspaces().queryKey, [
    {
      id: "studio",
      name: "Studio",
      avatar_url: "https://avatars.githubusercontent.com/u/7?v=4",
    },
    { id: "team", name: "Team" },
  ]);
  client.setQueryData(queries.updates().queryKey, {
    current: "0.1.0",
    commit: "abc",
    development: false,
    self_update: false,
    update_available: false,
  });

  const { container } = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/workspaces"]}>
        <Routes>
          <Route element={<DashboardLayout />}>
            <Route path="/workspaces" element={<WorkspacesView />} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );

  const sidebarImg = container.querySelector(
    ".workspace-selector .workspace-avatar-img",
  );
  expect(sidebarImg).toHaveAttribute(
    "src",
    "https://avatars.githubusercontent.com/u/7?v=4",
  );
  const cardImg = container.querySelector(".card-icon .workspace-avatar-img");
  expect(cardImg).toHaveAttribute(
    "src",
    "https://avatars.githubusercontent.com/u/7?v=4",
  );

  fireEvent.error(sidebarImg!);
  expect(
    container.querySelector(".workspace-selector .workspace-avatar-img"),
  ).not.toBeInTheDocument();
  expect(
    container.querySelector(".workspace-selector .workspace-initial"),
  ).toHaveTextContent("S");
});

function renderSidebar(
  path: string,
  sidebar: { favorites: string[]; hidden: string[] },
) {
  HTMLDialogElement.prototype.close = vi.fn();
  vi.mocked(request).mockReset().mockResolvedValue({ sidebar });
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.workspaces().queryKey, [
    { id: "studio", name: "Studio" },
  ]);
  client.setQueryData(queries.project("api").queryKey, {
    id: "api",
    name: "API",
    workspace_id: "studio",
  } as Project);
  client.setQueryData(queries.preferences().queryKey, { sidebar });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <DashboardLayout />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return within(
    screen.getByRole("complementary", { name: "Dashboard sidebar" }),
  );
}

const linkNames = (nav: HTMLElement) =>
  within(nav)
    .getAllByRole("link")
    .flatMap((link) => link.getAttribute("aria-label") ?? []);

it("pins favorites, reorders them and hides items from the context menu", async () => {
  const sidebar = renderSidebar("/workspace/studio", {
    favorites: ["workspace:volumes", "project:logs", "workspace:map"],
    hidden: ["workspace:backups"],
  });
  const nav = sidebar.getByRole("navigation", { name: "Workspace navigation" });
  expect(
    within(nav)
      .getAllByText(/^(Favorites|Workspace)$/)
      .map((n) => n.textContent),
  ).toEqual(["Favorites", "Workspace"]);
  expect(linkNames(nav).slice(0, 3)).toEqual(["Volumes", "Map", "Projects"]);
  expect(within(nav).queryByRole("link", { name: "Backups" })).toBeNull();
  expect(sidebar.getByText("Hidden items")).toBeInTheDocument();

  fireEvent.contextMenu(within(nav).getByRole("link", { name: "Map" }), {
    clientX: 40,
    clientY: 80,
  });
  const menu = within(sidebar.getByRole("menu", { name: "Map options" }));
  expect(
    menu.getByRole("menuitem", { name: "Open in new tab" }),
  ).toHaveAttribute("href", "/workspace/studio/map");
  expect(
    menu.getByRole("menuitem", { name: "Open in new tab" }),
  ).toHaveAttribute("target", "_blank");
  expect(menu.getByRole("menuitem", { name: "Move down" })).toBeDisabled();
  fireEvent.click(menu.getByRole("menuitem", { name: "Move up" }));
  expect(request).toHaveBeenLastCalledWith(
    "me/preferences",
    {
      sidebar: {
        favorites: ["workspace:map", "project:logs", "workspace:volumes"],
        hidden: ["workspace:backups"],
      },
    },
    "PUT",
  );
  expect(linkNames(nav).slice(0, 2)).toEqual(["Map", "Volumes"]);
  expect(sidebar.queryByRole("menu")).toBeNull();

  fireEvent.contextMenu(within(nav).getByRole("link", { name: "Apps" }));
  fireEvent.click(sidebar.getByRole("menuitem", { name: "Hide from sidebar" }));
  expect(within(nav).queryByRole("link", { name: "Apps" })).toBeNull();
  fireEvent.click(sidebar.getByRole("button", { name: "Show Backups" }));
  expect(request).toHaveBeenLastCalledWith(
    "me/preferences",
    {
      sidebar: {
        favorites: ["workspace:map", "project:logs", "workspace:volumes"],
        hidden: ["workspace:apps"],
      },
    },
    "PUT",
  );
  expect(
    await within(nav).findByRole("link", { name: "Backups" }),
  ).toBeInTheDocument();
});

it("opens the item menu with a long press and shows project favorites", () => {
  vi.useFakeTimers();
  try {
    const sidebar = renderSidebar("/project/api/overview", {
      favorites: ["workspace:map", "project:logs"],
      hidden: [],
    });
    const nav = sidebar.getByRole("navigation", { name: "Project navigation" });
    expect(linkNames(nav).slice(0, 2)).toEqual(["Back to workspace", "Logs"]);
    expect(sidebar.queryByText("Hidden items")).toBeNull();
    expect(within(nav).queryByRole("link", { name: "Map" })).toBeNull();

    const deployments = within(nav).getByRole("link", { name: "Deployments" });
    fireEvent.touchStart(deployments, {
      touches: [{ clientX: 20, clientY: 30 }],
    });
    act(() => vi.advanceTimersByTime(500));
    expect(fireEvent.click(deployments)).toBe(false);
    fireEvent.click(
      sidebar.getByRole("menuitem", { name: "Add to favorites" }),
    );
    expect(request).toHaveBeenLastCalledWith(
      "me/preferences",
      {
        sidebar: {
          favorites: ["workspace:map", "project:logs", "project:deployments"],
          hidden: [],
        },
      },
      "PUT",
    );
    expect(linkNames(nav).slice(0, 3)).toEqual([
      "Back to workspace",
      "Logs",
      "Deployments",
    ]);
  } finally {
    vi.useRealTimers();
  }
});

it("switches between projects of the same workspace from the project header", () => {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  HTMLDialogElement.prototype.close = vi.fn();
  vi.mocked(request).mockReset().mockResolvedValue([]);
  client.setQueryData(queries.workspaces().queryKey, [
    { id: "studio", name: "Studio" },
  ]);
  client.setQueryData(queries.project("api").queryKey, {
    id: "api",
    name: "API",
    workspace_id: "studio",
  } as Project);
  client.setQueryData(queries.projects("studio").queryKey, [
    { id: "web", name: "Website", workspace_id: "studio" },
    { id: "api", name: "API", workspace_id: "studio" },
  ] as Project[]);
  client.setQueryData(queries.preferences().queryKey, {
    sidebar: { favorites: [], hidden: [] },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/project/api/logs"]}>
        <DashboardLayout />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  const sidebar = within(
    screen.getByRole("complementary", { name: "Dashboard sidebar" }),
  );
  const trigger = sidebar.getByRole("button", { name: "Project: API" });
  const menu = document.getElementById(trigger.getAttribute("aria-controls")!)!;
  const links = within(menu).getAllByRole("link", { hidden: true });
  expect(links.map((link) => link.textContent)).toEqual([
    "APICurrent",
    "Website",
  ]);
  expect(links[0]).toHaveAttribute("aria-current", "true");
  expect(links[1]).toHaveAttribute("href", "/project/web/logs");
});
