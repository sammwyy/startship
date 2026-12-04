import { fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";
import type { Traffic } from "../../services/types";
import { ObservabilityHistory } from "../../components/ObservabilityHistory";
import { TrafficContent, TrafficView } from "./TrafficView";
import { useProject } from "../../layouts/ProjectLayout";

vi.mock("../../layouts/ProjectLayout", () => ({ useProject: vi.fn() }));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: () => <h1>Traffic</h1>,
}));
function fixture(): Traffic {
  return {
    total: {
      requests: 10,
      errors: 2,
      client_errors: 1,
      average_ms: 125,
      max_ms: 300,
    },
    containers: [
      {
        name: "api",
        cpu_percent: 12.5,
        memory_bytes: 48 * 1048576,
        limit_bytes: 512 * 1048576,
      },
    ],
    resource_status: "ok",
    sampled_at: "2026-11-17T12:00:00Z",
    interval_seconds: 5,
    recent: [
      {
        at: "2026-11-17T12:00:00Z",
        method: "GET",
        route: "api.local/<script>",
        status: 503,
        duration_ms: 300,
      },
    ],
    buckets: Array.from({ length: 60 }, (_, i) => ({
      at: 1794916500 + i * 5,
      requests: i === 59 ? 10 : 0,
      errors: i === 59 ? 2 : 0,
      average_ms: i === 59 ? 125 : 0,
      cpu_percent: i === 59 ? 12.5 : null,
      memory_bytes: i === 59 ? 48 * 1048576 : null,
    })),
  };
}
describe("traffic dashboard", () => {
  it("shows a no-access state without a metrics query, range selector or export", () => {
    vi.mocked(useProject).mockReturnValue({
      project: { id: "p", permissions: ["traffic.view"] },
      environment: { id: "e", traffic_view: false },
    } as ReturnType<typeof useProject>);
    const fetch = vi.spyOn(window, "fetch");
    try {
      render(<TrafficView />);
      expect(screen.getByText("No access to traffic")).toBeVisible();
      expect(screen.queryByRole("group", { name: /time range/i })).toBeNull();
      expect(screen.queryByText(/Export|Disconnected/)).toBeNull();
      expect(fetch).not.toHaveBeenCalled();
    } finally {
      fetch.mockRestore();
    }
  });

  it("keeps older successes visible when the most recent six requests failed", () => {
    const data = fixture();
    data.recent = [
      ...Array.from({ length: 6 }, () => ({ ...data.recent[0], status: 404 })),
      { ...data.recent[0], status: 200 },
    ];
    render(<TrafficContent data={data} />);
    expect(screen.getAllByText("404")).toHaveLength(6);
    expect(screen.getByText("200")).toBeVisible();
  });
  it("renders real Docker byte fields and safely displays route text", () => {
    const { container } = render(<TrafficContent data={fixture()} />);
    expect(screen.getByText("48.0 MiB / 512.0 MiB")).toBeInTheDocument();
    expect(screen.getByText("12.5% CPU")).toBeInTheDocument();
    expect(screen.getByText("20.0%")).toBeInTheDocument();
    expect(container.querySelector("script")).toBeNull();
    expect(container.textContent).not.toMatch(/NaN|undefined/);
  });
  it("keeps missing resource telemetry unavailable instead of inventing zero usage", () => {
    const data = fixture();
    data.resource_status = "unavailable";
    data.containers = [];
    data.buckets.forEach((b) => {
      b.cpu_percent = null;
      b.memory_bytes = null;
    });
    const { container } = render(<TrafficContent data={data} />);
    expect(
      screen.getAllByText(/Container metrics unavailable/).length,
    ).toBeGreaterThan(0);
    expect(screen.getAllByText("Waiting for samples")).toHaveLength(2);
    expect(container.textContent).not.toMatch(/NaN|undefined|0\.0 MiB/);
  });
  it("queries a selected range explicitly and exports at the selected resolution", async () => {
    const fetch = vi.spyOn(window, "fetch").mockResolvedValue(
      new Response(
        JSON.stringify({
          from: 3600,
          to: 7200,
          step: 3600,
          deployments: [{ deployment_id: "d1", at: 5400, state: "failed" }],
          points: [
            {
              at: 3600,
              metric: "http.requests",
              labels: { status_class: "2xx" },
              count: 4,
              sum: 4,
              partial: false,
            },
          ],
        }),
      ),
    );
    try {
      render(
        <QueryClientProvider client={new QueryClient()}>
          <ObservabilityHistory
            kind="traffic"
            path="projects/p/environments/e/metrics"
            subscription={{
              topic: "metrics",
              project_id: "p",
              environment_id: "e",
            }}
          />
        </QueryClientProvider>,
      );
      expect(fetch).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole("button", { name: "7 days" }));
      expect(
        await screen.findByRole("img", { name: "Requests trend" }),
      ).toBeInTheDocument();
      for (const name of ["Requests trend", "Response time trend"]) {
        const chart = screen.getByRole("img", { name });
        expect(chart.closest(".observability-plots")).toHaveClass(
          "observability-plots-expanded",
        );
        const marker = chart.querySelector(".observability-marker.failed");
        expect(marker).toHaveAttribute("x1", "50");
        expect(marker).toHaveAttribute("x2", "50");
      }
      expect(fetch).toHaveBeenCalledTimes(1);
      expect(fetch.mock.calls[0][0]).toMatch(
        /\/api\/projects\/p\/environments\/e\/metrics\?.*step=3600/,
      );
      expect(screen.getByText("Latest bucket")).toBeVisible();
      expect(
        screen
          .getByRole("img", { name: "Requests trend" })
          .querySelector(".observability-sample"),
      ).toBeVisible();
      fetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ error: "Export forbidden" }), {
          status: 403,
        }),
      );
      fireEvent.click(screen.getByRole("button", { name: "Export CSV" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Export forbidden",
      );
      expect(fetch.mock.calls[1][0]).toMatch(
        /metrics\/export\?.*step=3600&format=csv/,
      );
      expect(screen.getByRole("img", { name: "Requests trend" })).toBeVisible();
    } finally {
      fetch.mockRestore();
    }
  });
});
