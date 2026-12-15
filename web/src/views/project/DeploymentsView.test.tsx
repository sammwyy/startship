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
import { MemoryRouter, useLocation } from "react-router-dom";
import { DeploymentsView } from "./DeploymentsView";
const state = vi.hoisted(() => ({
  sleeping: false,
  preview: false,
  canDeploy: true,
  staging: false,
  canary: undefined as unknown,
  oom: undefined as unknown,
  request: vi.fn(async () => ({})),
  refresh: vi.fn(),
  notify: vi.fn(),
  useLog: vi.fn(() => ({
    data: { log: "Build output", status: "running", redeployable: true },
    isFetching: false,
    error: null,
  })),
}));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveFeed: (spec: { topic: string } | null) => ({
    data: spec?.topic === "oom" ? state.oom : state.canary,
    status: "connected",
  }),
}));
vi.mock("../../components/LogPanel", () => ({
  useLog: state.useLog,
  LogPanel: () => <pre>Build output</pre>,
}));
vi.mock("./DeploymentSlowdown", () => ({
  DeploymentSlowdown: ({ release }: { release: string }) => (
    <span>Timing for {release}</span>
  ),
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
        container_releases: ["c1"],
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
  state.canary = undefined;
  state.oom = undefined;
});
afterEach(cleanup);
describe("deployment history", () => {
  it("shows stable traffic and setup together in the idle canary header", () => {
    state.staging = true;
    state.canary = {
      stable_deployment_id: "newest",
      can_manage: true,
      rollout: null,
      metrics: null,
    };
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    const panel = screen.getByRole("region", { name: "Canary rollout" });
    const header = within(panel).getByRole("heading").closest("header")!;
    expect(header).toHaveTextContent("Stable newest serves 100% of traffic.");
    expect(within(header).getByRole("code")).toHaveTextContent("newest");
    expect(
      within(header).getByRole("button", { name: "Set up canary" }),
    ).toBeEnabled();
  });

  it("compares live metrics and applies environment-scoped canary controls", async () => {
    state.staging = true;
    state.canary = {
      stable_deployment_id: "newest",
      can_manage: true,
      rollout: {
        deployment_id: "candidate",
        state: "running",
        policy: {
          weight: 20,
          sticky: false,
          header_override: false,
          guardrail: null,
        },
      },
      metrics: {
        stable: { requests: 164, error_rate: 0, p95_ms: 10 },
        canary: { requests: 38, error_rate: 2.63, p95_ms: 25 },
      },
    };
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    const panel = screen.getByRole("region", { name: "Canary rollout" });
    expect(within(panel).getByText("164")).toBeInTheDocument();
    expect(within(panel).getByText("2.63%")).toBeInTheDocument();
    expect(within(panel).getByText("25 ms")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Deploy" })).toBeDisabled();
    fireEvent.change(within(panel).getByRole("slider"), {
      target: { value: "35" },
    });
    fireEvent.click(within(panel).getByRole("button", { name: "Save split" }));
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/environments/stage/canary",
      {
        deployment_id: "candidate",
        policy: {
          weight: 35,
          sticky: false,
          header_override: false,
          guardrail: null,
        },
      },
      "PUT",
    );
    const promote = within(panel).getByRole("button", {
      name: "Promote canary",
    });
    await waitFor(() => expect(promote).toBeEnabled());
    fireEvent.click(promote);
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/environments/stage/canary/promote",
      { deployment_id: "candidate" },
    );
    const abort = within(panel).getByRole("button", { name: "Abort canary" });
    await waitFor(() => expect(abort).toBeEnabled());
    fireEvent.click(abort);
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/environments/stage/canary/abort",
      { deployment_id: "candidate" },
    );
  });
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
  it("marks only the deployment whose container was OOM killed", () => {
    state.oom = { events: [{ id: 1, app_id: "api", deployment_id: "c1" }] };
    render(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(screen.getByRole("button", { name: /newest/ })).toHaveTextContent(
      "Out of memory",
    );
    expect(screen.getByRole("button", { name: /older/ })).not.toHaveTextContent(
      "Out of memory",
    );
  });
  it("opens the selected deployment linked from the overview and supports selection", () => {
    function Search() {
      return <output>{useLocation().search}</output>;
    }
    render(
      <MemoryRouter
        initialEntries={[
          "/project/p1/deployments?release=older&environment=stage",
        ]}
      >
        <DeploymentsView />
        <Search />
      </MemoryRouter>,
    );
    expect(state.useLog).toHaveBeenLastCalledWith("older");
    expect(screen.queryByText("Project releases")).toBeNull();
    expect(screen.getByText("1 container")).toBeTruthy();
    expect(screen.getByText("0 containers")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /newest/ }));
    expect(state.useLog).toHaveBeenLastCalledWith("newest");
    expect(screen.getByText("Timing for newest")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      "?release=newest&environment=stage",
    );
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
  it("mounts the timing comparison when live release status changes to running", () => {
    state.useLog.mockReturnValueOnce({
      data: { log: "Build output", status: "starting", redeployable: false },
      isFetching: false,
      error: null,
    });
    const view = (
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>
    );
    const { rerender } = render(view);
    expect(screen.queryByText("Timing for newest")).toBeNull();
    rerender(
      <MemoryRouter>
        <DeploymentsView />
      </MemoryRouter>,
    );
    expect(screen.getByText("Timing for newest")).toBeVisible();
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
