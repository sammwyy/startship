import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { CronSnapshot } from "../../services/types";
import { CronView } from "./CronView";

const mockRequest = vi.fn();
const mockNotify = vi.fn();
let mockSnapshot: CronSnapshot;
let mockLog = "cleaning complete\n";

vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "proj-1", name: "API", workspace_id: "ws-1" },
  }),
}));

vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({
    can: () => true,
  }),
}));

vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({
    notify: mockNotify,
    run: (fn: () => Promise<void>) => fn(),
  }),
}));

vi.mock("../../providers/LiveProvider", () => ({
  useLiveFeed: () => ({
    data: mockSnapshot,
    error: undefined,
    status: "connected",
  }),
  useLiveSubscription: () => null,
  useLiveStatus: () => "connected",
}));

vi.mock("../../services/api", () => ({
  request: (...args: unknown[]) => mockRequest(...args),
}));

vi.mock("../../components/LogPanel", () => ({
  useCronRunLog: (_projectId?: string, runId?: string) => ({
    data: runId ? { log: mockLog } : undefined,
    error: null,
    isFetching: false,
  }),
  LogPanel: ({
    title,
    log,
    status,
  }: {
    title?: string;
    log?: string;
    status?: string;
  }) => (
    <div data-testid="cron-log-panel">
      <span>{title}</span>
      <span>{status}</span>
      <pre>{log}</pre>
    </div>
  ),
}));

function renderView() {
  const client = new QueryClient();
  return render(
    <QueryClientProvider client={client}>
      <CronView />
    </QueryClientProvider>,
  );
}

describe("CronView", () => {
  beforeEach(() => {
    mockRequest.mockReset();
    mockNotify.mockReset();
    mockLog = "cleaning complete\n";
    mockSnapshot = {
      has_active_image: true,
      can_manage: true,
      can_run: true,
      containers: [{ id: "c1", name: "web", image: "startship/api:latest" }],
      jobs: [
        {
          id: "job-1",
          project_id: "proj-1",
          name: "Nightly cleanup",
          schedule: "0 3 * * *",
          schedule_description: "Every day at 03:00",
          command: "echo cleaning",
          timezone: "UTC",
          timeout_seconds: 300,
          enabled: true,
          created_at: "2026-12-04T00:00:00Z",
          updated_at: "2026-12-04T00:00:00Z",
          next_run_at: "2026-12-05T03:00:00Z",
          next_run_human: "in 4h 12m",
          running: false,
          last_run: {
            id: "run-1",
            job_id: "job-1",
            project_id: "proj-1",
            trigger: "manual",
            status: "succeeded",
            exit_code: 0,
            started_at: "2026-12-04T01:00:00Z",
            finished_at: "2026-12-04T01:00:01Z",
            duration_ms: 420,
            command: "echo cleaning",
          },
        },
      ],
      runs: [
        {
          id: "run-1",
          job_id: "job-1",
          project_id: "proj-1",
          trigger: "manual",
          status: "succeeded",
          exit_code: 0,
          started_at: "2026-12-04T01:00:00Z",
          finished_at: "2026-12-04T01:00:01Z",
          duration_ms: 420,
          command: "echo cleaning",
        },
      ],
    };
  });

  it("renders jobs, human-readable schedule, run history, and live logs", () => {
    renderView();
    expect(screen.getByText("Scheduled Jobs")).toBeInTheDocument();
    expect(screen.getAllByText("Nightly cleanup").length).toBeGreaterThan(0);
    expect(screen.getByText(/Every day at 03:00/)).toBeInTheDocument();
    expect(screen.getAllByText(/in 4h 12m/).length).toBeGreaterThan(0);
    expect(screen.getByText("exit 0")).toBeInTheDocument();
    expect(screen.getByTestId("cron-log-panel")).toHaveTextContent(
      "cleaning complete",
    );
  });

  it("shows scheduled runs as paused during maintenance", () => {
    mockSnapshot = { ...mockSnapshot, paused_by_maintenance: true };
    renderView();
    expect(screen.getByText("Paused")).toBeInTheDocument();
    expect(screen.getByText(/Paused for maintenance/)).toBeInTheDocument();
    expect(screen.queryByText(/in 4h 12m/)).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      "paused while Production is in maintenance mode",
    );
  });

  it("creates a scheduled job from the form", async () => {
    mockRequest.mockResolvedValueOnce({ id: "job-2" });
    renderView();
    fireEvent.click(screen.getByRole("button", { name: /New job/i }));
    fireEvent.change(screen.getByLabelText("Job name"), {
      target: { value: "Hourly sync" },
    });
    fireEvent.change(screen.getByLabelText("Cron schedule"), {
      target: { value: "0 * * * *" },
    });
    fireEvent.change(screen.getByLabelText("Command"), {
      target: { value: "node sync.js" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create job" }));

    await waitFor(() => {
      expect(mockRequest).toHaveBeenCalledWith(
        "projects/proj-1/cron",
        expect.objectContaining({
          name: "Hourly sync",
          schedule: "0 * * * *",
          command: "node sync.js",
          enabled: true,
        }),
        "POST",
      );
    });
  });

  it("triggers Run now and toggles enabled state", async () => {
    mockRequest
      .mockResolvedValueOnce({ id: "run-2", status: "running" })
      .mockResolvedValueOnce({ id: "job-1", enabled: false });
    renderView();

    fireEvent.click(screen.getByRole("button", { name: /Run now/i }));
    await waitFor(() => {
      expect(mockRequest).toHaveBeenCalledWith(
        "projects/proj-1/cron/job-1/run",
        undefined,
        "POST",
      );
    });

    fireEvent.click(
      screen.getByRole("switch", { name: "Toggle Nightly cleanup" }),
    );
    await waitFor(() => {
      expect(mockRequest).toHaveBeenCalledWith(
        "projects/proj-1/cron/job-1",
        { enabled: false },
        "PATCH",
      );
    });
  });

  it("switches log viewer to the newly triggered run when an older run is selected", async () => {
    mockRequest.mockResolvedValueOnce({ id: "run-2", status: "running" });
    const client = new QueryClient();
    const { rerender } = render(
      <QueryClientProvider client={client}>
        <CronView />
      </QueryClientProvider>,
    );

    expect(screen.getByTestId("cron-log-panel")).toHaveTextContent(
      "cleaning complete",
    );

    fireEvent.click(screen.getByRole("button", { name: /Run now/i }));
    await waitFor(() => {
      expect(mockRequest).toHaveBeenCalledWith(
        "projects/proj-1/cron/job-1/run",
        undefined,
        "POST",
      );
    });

    mockLog = "second run output\n";
    mockSnapshot = {
      ...mockSnapshot,
      runs: [
        {
          id: "run-2",
          job_id: "job-1",
          project_id: "proj-1",
          trigger: "manual",
          status: "running",
          started_at: "2026-12-04T02:00:00Z",
          duration_ms: 0,
          command: "echo cleaning",
        },
        ...mockSnapshot.runs,
      ],
    };

    rerender(
      <QueryClientProvider client={client}>
        <CronView />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("cron-log-panel")).toHaveTextContent(
        "second run output",
      );
    });
  });
});
