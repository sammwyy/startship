import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ContainersView } from "./ContainersView";
import { EnvironmentResources } from "./ResourceLimits";

const state = vi.hoisted(() => ({
  request: vi.fn(),
  traffic: undefined as unknown,
  oom: [] as unknown[],
}));
const kill = {
  id: 1,
  project_id: "p1",
  environment_id: "stage",
  app_id: "api",
  deployment_id: "d1",
  container: "startship-api-1",
  exit_code: 137,
  memory_limit_bytes: 268435456,
  finished_at: "2026-12-10T05:00:00Z",
  detected_at: 1796880000,
};
vi.mock("../../services/api", () => ({ request: state.request }));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveFeed: (spec: { topic: string } | null) => ({
    data:
      spec?.topic === "oom"
        ? { events: state.oom }
        : spec?.topic === "traffic"
          ? state.traffic
          : undefined,
  }),
}));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: () => null,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "p1" },
    environment: { id: "stage", kind: "persistent", traffic_view: true },
    containers: [
      { id: "api", name: "api", project_id: "p1", port: 8080 },
      { id: "worker", name: "worker", project_id: "p1", port: 0 },
    ],
  }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => false }),
}));

const limits = (value: object) => ({
  environment_id: "stage",
  environment: "Staging",
  limits: value,
  defaults: { memory_mb: 512, cpus: 1, pids_limit: 512 },
  version: 3,
});
function wrap(children: React.ReactNode) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>,
  );
}
beforeEach(() => {
  vi.clearAllMocks();
  state.oom = [];
  state.traffic = undefined;
});
afterEach(cleanup);

it("saves memory in GiB, CPU cores and PIDs, and clears every limit", async () => {
  const onSave = vi.fn();
  state.oom = [kill, { ...kill, id: 2, environment_id: "prod" }];
  state.request.mockImplementation(async (_: string, body?: object) =>
    limits(body ? { memory_mb: 2048, cpus: 1.5, pids_limit: 256 } : {}),
  );
  state.request.mockResolvedValueOnce(limits({ cpus: 0.5 }));
  wrap(
    <EnvironmentResources
      path="projects/p1/environments/stage"
      projectId="p1"
      environmentId="stage"
      editable
      onSave={onSave}
    />,
  );
  const memory = await screen.findByLabelText("Memory");
  expect(memory).toHaveAttribute("placeholder", "Platform default: 512 MiB");
  expect(screen.getByLabelText("CPU (cores)")).toHaveValue(0.5);
  fireEvent.change(memory, { target: { value: "2" } });
  fireEvent.change(screen.getByLabelText("Memory unit"), {
    target: { value: "GiB" },
  });
  fireEvent.change(screen.getByLabelText("CPU (cores)"), {
    target: { value: "1.5" },
  });
  fireEvent.change(screen.getByLabelText("Processes (PIDs)"), {
    target: { value: "256" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save limits" }));
  await waitFor(() =>
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/environments/stage/limits",
      { version: 3, memory_mb: 2048, cpus: 1.5, pids_limit: 256 },
      "PUT",
    ),
  );
  fireEvent.click(await screen.findByRole("button", { name: "Clear limits" }));
  await waitFor(() =>
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/environments/stage/limits",
      undefined,
      "DELETE",
    ),
  );
  const kills = screen.getByRole("region", { name: "Out-of-memory kills" });
  expect(within(kills).getAllByText("startship-api-1")).toHaveLength(1);
  expect(within(kills).getByText("Exit 137 · limit 256.0 MiB")).toBeVisible();
});

it("shows live usage against the environment limits and OOM kills per container", async () => {
  state.oom = [kill];
  state.request.mockImplementation(async (path: string) =>
    path.endsWith("/limits") ? limits({ cpus: 2, pids_limit: 100 }) : [],
  );
  state.traffic = {
    resource_status: "ok",
    containers: [
      {
        name: "api",
        app_id: "api",
        cpu_percent: 50,
        memory_bytes: 134217728,
        limit_bytes: 536870912,
        pids: 95,
      },
    ],
  };
  wrap(<ContainersView />);
  const cpu = await screen.findByRole("meter", { name: "CPU" });
  await waitFor(() =>
    expect(cpu).toHaveAttribute("aria-valuetext", "0.50 / 2 cores"),
  );
  expect(cpu).toHaveAttribute("aria-valuemax", "200");
  expect(screen.getByRole("meter", { name: "Memory" })).toHaveAttribute(
    "aria-valuetext",
    "128.0 MiB / 512.0 MiB",
  );
  const pids = screen.getByRole("meter", { name: "Processes" });
  expect(pids).toHaveAttribute("aria-valuetext", "95 / 100");
  expect(pids).toHaveClass("is-high");
  expect(screen.getAllByRole("meter")).toHaveLength(3);
  expect(
    screen.getByText(/Killed for running out of memory once/),
  ).toBeVisible();
});
