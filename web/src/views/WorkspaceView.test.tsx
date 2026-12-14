import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { WorkspaceView } from "./WorkspaceView";
import { ProjectOnboarding } from "../components/ProjectOnboarding";
import { SourceFields } from "../components/SourceFields";
import type { DomainRoute, Release } from "../services/types";

const state = vi.hoisted(() => ({
  sleeping: false,
  releases: [] as Release[],
  routes: {} as Record<string, DomainRoute[]>,
  dialog: vi.fn(),
  request: vi.fn(),
}));
const showModal = HTMLDialogElement.prototype.showModal;
beforeEach(() => {
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  state.sleeping = false;
  state.releases = [];
  state.routes = {};
  state.dialog.mockReset();
  state.request.mockReset();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  HTMLDialogElement.prototype.showModal = showModal;
});

vi.mock("@tanstack/react-query", async (original) => {
  const actual = await original<typeof import("@tanstack/react-query")>();
  return {
    ...actual,
    useQuery: (options: { queryKey: readonly unknown[] }) => {
      const path = String(options.queryKey[0]);
      return path.startsWith("routes?project_id=")
        ? { data: state.routes[path.split("=")[1]] || [], isError: false }
        : actual.useQuery(options);
    },
    useSuspenseQueries: () => [
      {
        data: [
          {
            id: "one",
            name: "Storefront",
            workspace_id: "w1",
            sleeping: state.sleeping,
            active_deployment: "release-1",
            project_icon: { type: "favicon", revision: "icon-1" },
            git_url: "https://github.com/team/storefront.git",
            branch: "production",
          },
          { id: "two", name: "Documentation", workspace_id: "w1" },
        ],
      },
      {
        data: [
          {
            id: "c1",
            project_id: "one",
            status: "running",
            active_deployment: "release-1",
            port: 8080,
          },
        ],
      },
      { data: state.releases },
    ],
  };
});
vi.mock("../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { id: "w1", name: "Team" } }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({
    can: (permission: string) => permission !== "workspace.domains",
  }),
}));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ dialog: state.dialog, notify: vi.fn() }),
}));
vi.mock("../services/api", () => ({ request: state.request }));

describe("project directory", () => {
  it("shows only the active sleeping release as sleeping in recent activity", () => {
    state.sleeping = true;
    state.releases = [
      {
        id: "release-1",
        project_id: "one",
        status: "running",
        created: "2026-12-14T10:00:00Z",
        commit: "current",
      },
      {
        id: "release-0",
        project_id: "one",
        status: "running",
        created: "2026-12-13T10:00:00Z",
        commit: "history",
      },
    ] as Release[];
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const activity = within(
      screen
        .getByRole("heading", { name: "Recent deployments" })
        .closest("section")!,
    );
    expect(
      activity.getByRole("link", { name: /current.*sleeping/i }),
    ).toBeTruthy();
    expect(
      activity.getByRole("link", { name: /history.*running/i }),
    ).toBeTruthy();
    client.clear();
  });
  it("shows the detected favicon, project domain, source and runtime context", () => {
    state.routes.one = [
      { id: "route", host: "shop.example.com" },
    ] as DomainRoute[];
    const client = new QueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(
      screen.getByRole("link", { name: "Storefront shop.example.com" }),
    ).toHaveAttribute("href", "/project/one");
    expect(
      view.container.querySelector(".workspace-project-avatar img"),
    ).toHaveAttribute(
      "src",
      expect.stringContaining("/api/projects/one/icon?"),
    );
    expect(
      screen.getByRole("link", { name: /Source team\/storefront production/ }),
    ).toHaveAttribute("href", "/project/one/source");
    expect(
      screen.getByRole("link", {
        name: /Runtime 1 \/ 1 running 1 container · :8080/,
      }),
    ).toHaveAttribute("href", "/project/one/containers");
    expect(
      screen.getByRole("link", { name: "Documentation No domain connected" }),
    ).toBeTruthy();
    client.clear();
  });
  it("combines health filters with search and clears an empty result", () => {
    state.sleeping = true;
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /Sleeping/ }));
    expect(screen.getByRole("link", { name: /Storefront/ })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Documentation/ })).toBeNull();
    fireEvent.change(
      screen.getByRole("searchbox", { name: "Search projects" }),
      { target: { value: "docs" } },
    );
    expect(screen.getByText("No projects match your search.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(screen.getByRole("link", { name: /Documentation/ })).toBeTruthy();
    client.clear();
  });
  it("previews a Git pipeline, saves the selected template, domains and environment, then queues deployment", async () => {
    const client = new QueryClient();
    state.request.mockImplementation(async (path) => {
      if (path === "detect/git")
        return [{ root_dir: ".", name: "Astro", template: "astro" }];
      if (path === "pipeline/templates")
        return [
          {
            id: "astro",
            name: "Astro",
            description: "Static Astro site",
            icon: "astro",
            category: "Frontend",
            pipeline: {},
          },
        ];
      if (path === "projects") return { id: "new" };
      if (path === "routes") return {};
      if (path === "projects/new/environments")
        return [{ id: "prod", production: true }];
      if (path === "projects/new/environments/prod/inputs")
        return { version: 1, build: {}, runtime: {} };
      if (path === "projects/new/deploy") return { id: "release" };
      throw new Error(path);
    });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
            <Route
              path="/project/new/deployments"
              element={<p>First deployment</p>}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "New project" }));
    fireEvent.change(screen.getByLabelText("Repository URL"), {
      target: { value: "https://example.com/team/website.git" },
    });
    expect(await screen.findByText("Astro")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Detected");
    expect(screen.getByText("Advanced").closest("details")).not.toHaveAttribute(
      "open",
    );
    fireEvent.click(screen.getByRole("button", { name: "Change pipeline" }));
    fireEvent.click(await screen.findByRole("button", { name: "Use Astro" }));
    expect(screen.getByRole("status")).toHaveTextContent("Selected");
    expect(
      screen.queryByText("Detected pipeline:", { exact: false }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByLabelText("Root directory").closest("details"),
    ).not.toHaveAttribute("open");
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(screen.getByRole("button", { name: "Add domain" }));
    fireEvent.change(screen.getByLabelText("Hostname"), {
      target: { value: "website.example.test" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(screen.getByRole("button", { name: "Paste .env" }));
    fireEvent.change(screen.getByLabelText("Paste variables"), {
      target: { value: "API_URL=example" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Import variables" }));
    expect(screen.getByLabelText("Value")).toHaveAttribute("type", "password");
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      screen.queryByText("example", { exact: true }),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Create project" }));
    expect(await screen.findByText("First deployment")).toBeInTheDocument();
    expect(state.request.mock.calls.slice(2)).toEqual([
      [
        "projects",
        {
          workspace_id: "w1",
          name: "website",
          git_url: "https://example.com/team/website.git",
          github: null,
          branch: "main",
          build_type: "astro",
          root_dir: ".",
        },
      ],
      [
        "routes",
        {
          project_id: "new",
          host: "website.example.test",
          path_prefix: "/",
          force_https: true,
          root_dir: ".",
        },
      ],
      ["projects/new/environments"],
      ["projects/new/environments/prod/inputs"],
      [
        "projects/new/environments/prod/inputs",
        { version: 1, build: {}, runtime: { API_URL: "example" } },
        "PUT",
      ],
      ["projects/new/deploy", {}],
    ]);
    client.clear();
  });

  it("preserves the onboarding draft when navigating back without exposing secret text", async () => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        disconnect() {}
      },
    );
    const client = new QueryClient();
    const url = "https://example.com/team/storefront.git";
    const host = "storefront.example.test";
    const secret = "onboarding-test-secret";
    state.request.mockImplementation(async (path) => {
      if (path === "detect/git")
        return [{ root_dir: ".", name: "Astro", template: "astro" }];
      if (path === "pipeline/templates")
        return [
          {
            id: "sveltekit",
            name: "SvelteKit",
            description: "Build a SvelteKit app",
            icon: "svelte",
            category: "Frontend",
            pipeline: {},
          },
        ];
      if (path === "workspaces/w1/domains") return { domains: [] };
      if (path === "workspaces/w1/certificates")
        return {
          certificates: [
            {
              id: "cert-1",
              domains: [host],
              source: "upload",
              status: "active",
            },
          ],
        };
      throw new Error(path);
    });
    render(
      <QueryClientProvider client={client}>
        <ProjectOnboarding
          workspaceId="w1"
          canDeploy
          canDomains
          canCertificates
          canVariables
          canSecrets
          onClose={vi.fn()}
          onCreated={vi.fn()}
        />
      </QueryClientProvider>,
    );
    const button = (name: string) => screen.getByRole("button", { name });
    const field = (label: string) => screen.getByLabelText(label);
    const fill = (label: string, value: string) =>
      fireEvent.change(field(label), { target: { value } });
    const next = () => fireEvent.click(button("Continue"));
    const back = () => fireEvent.click(button("Back"));
    const dialog = screen.getByRole("dialog", { name: "New project" });

    fill("Project name", "Acme Shop");
    fill("Repository URL", url);
    fill("Branch", "preview");
    expect(await screen.findByText("Astro")).toBeInTheDocument();
    fireEvent.click(button("Change pipeline"));
    fireEvent.click(
      await screen.findByRole("button", { name: "Use SvelteKit" }),
    );
    next();
    fireEvent.click(button("Add domain"));
    fill("Hostname", host);
    fireEvent.click(screen.getByRole("switch", { name: "Force HTTPS" }));
    fireEvent.click(await screen.findByRole("option", { name: /Uploaded/ }));
    next();
    fireEvent.click(button("Add variable"));
    fill("Key", "SERVICE_TOKEN");
    fill("Value", secret);
    fireEvent.click(screen.getByRole("option", { name: "Runtime secret" }));

    const assertEnvironment = () => {
      expect(field("Key")).toHaveValue("SERVICE_TOKEN");
      expect(field("Value")).toHaveValue(secret);
      expect(field("Value")).toHaveAttribute("type", "password");
      expect(button("Scope")).toHaveTextContent("Runtime secret");
      expect(dialog.innerHTML).not.toContain(secret);
    };
    const assertDomain = () => {
      expect(field("Hostname")).toHaveValue(host);
      expect(
        screen.getByRole("switch", { name: "Force HTTPS" }),
      ).not.toBeChecked();
      expect(button("Certificate")).toHaveTextContent(host);
    };
    const assertReview = () => {
      expect(screen.getByText("SERVICE_TOKEN")).toBeVisible();
      expect(dialog.innerHTML).not.toContain(secret);
    };
    assertEnvironment();
    next();
    assertReview();
    back();
    assertEnvironment();
    back();
    assertDomain();
    back();
    expect(field("Project name")).toHaveValue("Acme Shop");
    expect(field("Repository URL")).toHaveValue(url);
    expect(field("Branch")).toHaveValue("preview");
    const pipeline = within(screen.getByRole("status"));
    expect(pipeline.getByText("SvelteKit")).toBeVisible();
    expect(pipeline.getByText("Selected")).toBeVisible();
    next();
    assertDomain();
    next();
    assertEnvironment();
    next();
    assertReview();
    client.clear();
  });

  it("does not display stale results after editing the repository URL", async () => {
    let resolve!: (value: { root_dir: string; name: string }[]) => void;
    state.request.mockImplementationOnce(
      () =>
        new Promise((done) => {
          resolve = done;
        }),
    );
    state.request.mockResolvedValueOnce([{ root_dir: ".", name: "Go" }]);
    render(<SourceFields workspaceId="w1" previewPipeline />);
    const url = screen.getByLabelText("Repository URL");
    fireEvent.change(url, { target: { value: "https://example.com/old" } });
    await waitFor(() => expect(state.request).toHaveBeenCalledTimes(1));
    fireEvent.change(url, { target: { value: "https://example.com/new" } });
    expect(await screen.findByText("Go")).toBeInTheDocument();
    resolve([{ root_dir: ".", name: "Astro" }]);
    expect(state.request.mock.calls[0][3].aborted).toBe(true);
    expect(screen.queryByText("Astro")).not.toBeInTheDocument();
  });

  it("excludes sleeping projects from the running container count", () => {
    state.sleeping = true;
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(
      within(
        screen
          .getByText("Running containers")
          .closest(".workspace-stat") as HTMLElement,
      ).getByText("0"),
    ).toBeTruthy();
    client.clear();
  });
  it("has one page heading and filters the entire project list through the standalone search", () => {
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/workspace/w1"]}>
          <Routes>
            <Route path="/workspace/:workspaceId" element={<WorkspaceView />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getAllByRole("heading", { name: /^Projects/ })).toHaveLength(
      1,
    );
    const search = screen.getByRole("searchbox", { name: "Search projects" });
    expect(screen.getByText(/1 container ·/)).toBeTruthy();
    expect(screen.getByText("No runtime yet")).toBeTruthy();
    fireEvent.change(search, { target: { value: "  STORE  " } });
    expect(screen.getByRole("link", { name: /Storefront/ })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Documentation/ })).toBeNull();
    fireEvent.change(search, { target: { value: "missing" } });
    expect(screen.getByText("No projects match your search.")).toBeTruthy();
    fireEvent.change(search, { target: { value: "" } });
    expect(screen.getByRole("link", { name: /Documentation/ })).toBeTruthy();
    client.clear();
  });
});
