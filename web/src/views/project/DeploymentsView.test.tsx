import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { DeploymentsView } from "./DeploymentsView";
const state = vi.hoisted(() => ({
  sleeping: false,
  preview: false,
  canDeploy: true,
  staging: false,
  request: vi.fn(async () => ({})),
  refresh: vi.fn(),
  notify: vi.fn(),
  useLog: vi.fn(() => ({
    data: { log: "Build output", status: "running", redeployable: true },
    isFetching: false,
    error: null,
  })),
}));
vi.mock("../../components/LogPanel", () => ({
  useLog: state.useLog,
  LogPanel: () => <pre>Build output</pre>,
}));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: ({ actions }: { actions: ReactNode }) => (
    <header>
      <h1>Deployments</h1>
      {actions}
    </header>
  ),
}));
vi.mock("../../services/api", () => ({ request: state.request }));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: {
      id: "p1",
      git_url: "https://example.com/repo.git",
      sleeping: state.sleeping,
      active_deployment: "newest",
    },
    releases: [
      {
        id: "newest",
        preview_id: state.preview ? "pv" : undefined,
        branch: "feature-x",
        status: "running",
        created: "2026-11-17",
        container_releases: [{ id: "c1" }],
      },
      { id: "older", status: "failed", created: "2026-11-16" },
    ],
    refresh: state.refresh,
    environment: state.staging
      ? { id: "stage", kind: "persistent", state: "enabled" }
      : undefined,
  }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => state.canDeploy }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({
    run: (action: () => Promise<unknown>) => action(),
    notify: state.notify,
  }),
}));
beforeEach(() => {
  vi.clearAllMocks();
  state.canDeploy = true;
  state.sleeping = false;
  state.preview = false;
  state.staging = false;
});
afterEach(cleanup);
describe("deployment history", () => {
  it("deploys and rolls back only the selected persistent environment", async () => {
    state.staging = true;
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    try {
      render(
        <MemoryRouter>
          <DeploymentsView />
        </MemoryRouter>,
      );
      fireEvent.click(
        screen.getByRole("button", { name: "Roll back selected" }),
      );
      expect(state.request).not.toHaveBeenCalled();
      confirm.mockReturnValue(true);
      fireEvent.click(
        screen.getByRole("button", { name: "Roll back selected" }),
      );
      await waitFor(() =>
        expect(state.request).toHaveBeenCalledWith(
          "projects/p1/environments/stage/deployments/newest/rollback",
          { confirm_compatibility: true },
        ),
      );
      const deploy = screen.getByRole("button", { name: "Deploy" });
      await waitFor(() => expect(deploy).toBeEnabled());
      fireEvent.click(deploy);
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1/environments/stage/deployments",
        { no_cache: true },
      );
      const cached = screen.getByRole("button", {
        name: "Re-deploy from cache",
      });
      await waitFor(() => expect(cached).toBeEnabled());
      fireEvent.click(cached);
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1/environments/stage/deployments",
        { no_cache: false },
      );
    } finally {
      confirm.mockRestore();
    }
  });
  it("tags preview releases and hides redeploy even if the log marks it redeployable", () => {
    state.preview = true;
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(screen.getByText("Preview · feature-x")).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Redeploy selected" }),
    ).toBeNull();
  });
  it("shows only the sleeping active release with the sleeping badge", () => {
    state.sleeping = true;
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(
      screen
        .getByRole("button", { name: /newest/ })
        .querySelector(".badge.sleeping"),
    ).toHaveTextContent("sleeping");
    expect(
      screen
        .getByRole("button", { name: /older/ })
        .querySelector(".badge.failed"),
    ).toHaveTextContent("failed");
  });
  it("opens the selected deployment linked from the overview and supports selection", () => {
    render(
      <MemoryRouter initialEntries={["/project/p1/deployments?release=older"]}>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(state.useLog).toHaveBeenLastCalledWith("older");
    expect(screen.queryByText("Project releases")).toBeNull();
    expect(screen.getByText("1 container")).toBeTruthy();
    expect(screen.getByText("0 containers")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /newest/ }));
    expect(state.useLog).toHaveBeenLastCalledWith("newest");
  });
  it("falls back to the latest deployment for a removed bookmark", () => {
    render(
      <MemoryRouter
        initialEntries={["/project/p1/deployments?release=removed"]}
      >
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(state.useLog).toHaveBeenLastCalledWith("newest");
  });
  it.each([
    ["Deploy", true],
    ["Re-deploy from cache", false],
  ])("keeps %s in the header and sends no_cache: %s", async (name, noCache) => {
    render(
      <MemoryRouter initialEntries={["/project/p1/deployments?release=older"]}>
        <DeploymentsView />
      </MemoryRouter>,
    );
    const header = screen.getByRole("banner");
    const button = within(header).getByRole("button", { name });
    fireEvent.click(button);
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith("projects/p1/deploy", {
        no_cache: noCache,
      }),
    );
    await waitFor(() => expect(state.refresh).toHaveBeenCalled());
    await waitFor(() => expect(button).not.toBeDisabled());
    expect(
      screen.getByRole("region", { name: "Deployment history" }),
    ).not.toContainElement(button);
  });
  it("redeploys the selected release instead of starting a new build", async () => {
    render(
      <MemoryRouter initialEntries={["/project/p1/deployments?release=older"]}>
        <DeploymentsView />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Redeploy selected" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith("projects/p1/redeploy", {
        deployment_id: "older",
      }),
    );
    await waitFor(() =>
      expect(state.notify).toHaveBeenCalledWith("Project deployment queued"),
    );
  });
  it("preserves read-only deployment permissions after moving the controls", () => {
    state.canDeploy = false;
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(screen.getByRole("button", { name: "Deploy" })).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Redeploy selected" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Re-deploy from cache" }),
    ).toBeDisabled();
  });
});
