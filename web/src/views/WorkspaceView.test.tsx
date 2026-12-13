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
import { SourceFields } from "../components/SourceFields";

const state = vi.hoisted(() => ({
  sleeping: false,
  dialog: vi.fn(),
  request: vi.fn(),
}));
beforeEach(() => {
  state.sleeping = false;
  state.dialog.mockReset();
  state.request.mockReset();
});
afterEach(cleanup);

vi.mock("@tanstack/react-query", async (original) => ({
  ...(await original<typeof import("@tanstack/react-query")>()),
  useSuspenseQueries: () => [
    {
      data: [
        {
          id: "one",
          name: "Storefront",
          workspace_id: "w1",
          sleeping: state.sleeping,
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
        },
      ],
    },
    { data: [] },
  ],
}));
vi.mock("../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { id: "w1", name: "Team" } }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => true }),
}));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ dialog: state.dialog, notify: vi.fn() }),
}));
vi.mock("../services/api", () => ({ request: state.request }));

describe("project directory", () => {
  it("previews a Git pipeline and queues the first deployment from only the URL", async () => {
    const client = new QueryClient();
    state.request.mockImplementation(async (path) => {
      if (path === "detect/git") return [{ root_dir: ".", name: "Astro" }];
      if (path === "projects") return { id: "new" };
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
    const { fields, onSubmit } = state.dialog.mock.calls[0][0];
    const form = render(<form>{fields}</form>);
    fireEvent.change(screen.getByLabelText("Repository URL"), {
      target: { value: "https://example.com/team/website.git" },
    });
    expect(await screen.findByText("Astro")).toBeInTheDocument();
    await onSubmit(new FormData(form.container.querySelector("form")!));
    expect(state.request.mock.calls.slice(1)).toEqual([
      [
        "projects",
        {
          workspace_id: "w1",
          name: "website",
          git_url: "https://example.com/team/website.git",
          github: null,
          branch: "main",
        },
      ],
      ["projects/new/deploy", {}],
    ]);
    expect(await screen.findByText("First deployment")).toBeInTheDocument();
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
        screen.getByText("Running containers").closest(".stat") as HTMLElement,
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
    expect(screen.getByText(/0 containers ·/)).toBeTruthy();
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
