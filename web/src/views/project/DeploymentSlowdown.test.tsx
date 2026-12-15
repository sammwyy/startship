import { useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LogPanel, type LogAnchor } from "../../components/LogPanel";
import { request } from "../../services/api";
import { DeploymentSlowdown } from "./DeploymentSlowdown";

vi.mock("../../services/api", () => ({ request: vi.fn() }));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ run: vi.fn(), notify: vi.fn() }),
}));
afterEach(cleanup);

const heading = "--- Build & test ---";
const log = `Preparing sources…\n${heading}\nFinished.\n`;
const slower = {
  status: "slower",
  sample_size: 3,
  slowest: {
    stage: "Build & test",
    actual_ms: 27500,
    median_ms: 7500,
    extra_ms: 20000,
    log_line: 1,
    log_heading: heading,
  },
};

function Fixture({ output }: { output: string }) {
  const [jump, setJump] = useState<LogAnchor>();
  const [client] = useState(() => new QueryClient());
  return (
    <QueryClientProvider client={client}>
      <DeploymentSlowdown release="slow" log={output} onJump={setJump} />
      <LogPanel log={output} status="running" jumpTo={jump} />
    </QueryClientProvider>
  );
}

describe("deployment stage timing comparison", () => {
  it("shows the measured difference and focuses the exact stage log without changing the output", async () => {
    vi.mocked(request).mockResolvedValue(slower);
    render(<Fixture output={log} />);
    const jump = await screen.findByRole("button", { name: "View stage logs" });
    expect(screen.getByText("+20 s vs. usual")).toBeVisible();
    expect(
      screen.getByText("27.5 s vs. 7.5 s median · 3 successful runs"),
    ).toBeVisible();
    fireEvent.click(jump);
    expect(screen.getByText(heading)).toHaveFocus();
    expect(screen.getByRole("checkbox", { name: "Follow" })).not.toBeChecked();
    expect(screen.getByLabelText("Project logs").textContent).toBe(log);
  });

  it("doesn't link to a stage whose log output no longer matches the anchor", async () => {
    vi.mocked(request).mockResolvedValue(slower);
    render(<Fixture output="Partial log\nFinished.\n" />);
    expect(await screen.findByText("Stage log unavailable")).toBeVisible();
    expect(
      screen.queryByRole("button", { name: "View stage logs" }),
    ).toBeNull();
  });

  it.each([
    [
      "missing_timings",
      "Complete stage timings weren’t recorded for this deploy.",
    ],
    [
      "insufficient_baseline",
      "Not enough comparable successful runs (need 3).",
    ],
    ["not_slower", "Timed stages were not slower overall."],
  ])("shows a clear fallback for %s", async (status, message) => {
    vi.mocked(request).mockResolvedValue({ status });
    render(<Fixture output={log} />);
    expect(await screen.findByText(message)).toBeVisible();
    expect(
      screen.queryByRole("button", { name: "View stage logs" }),
    ).toBeNull();
  });
});
