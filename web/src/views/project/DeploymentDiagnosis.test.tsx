import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ApiError, request } from "../../services/api";
import { DeploymentDiagnosis } from "./DeploymentDiagnosis";

vi.mock("../../services/api", async (original) => ({
  ...(await original<typeof import("../../services/api")>()),
  request: vi.fn(),
}));

const changes = [
  { field: "deploy.artifact", current: "build", proposed: "dist" },
];
const report = {
  explanation: "Astro built to dist.",
  evidence: ["/app/build was not found"],
  confidence: "high",
  changes,
  can_apply: true,
};

function showDiagnosis() {
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <DeploymentDiagnosis release="failed" />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.mocked(request).mockReset());

it("previews settings without writing and submits only the shown diff on Apply", async () => {
  vi.mocked(request)
    .mockResolvedValueOnce(report)
    .mockResolvedValueOnce({ applied: true });
  showDiagnosis();
  fireEvent.click(await screen.findByRole("button", { name: "Preview fix" }));
  const table = screen.getByRole("table", { name: "Project pipeline changes" });
  expect(within(table).getAllByRole("columnheader")).toHaveLength(2);
  const change = within(table).getByRole("cell", {
    name: "Current: build. Proposed: dist.",
  });
  expect(within(change).getByText("→")).toBeInTheDocument();
  expect(within(change).getByText("build").closest("del")).toBeInTheDocument();
  expect(
    within(change).getByText("dist").closest("strong"),
  ).toBeInTheDocument();
  expect(request).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("button", { name: "Apply fix" }));
  expect(await screen.findByRole("status")).toHaveTextContent(
    "No deployment was started",
  );
  expect(request).toHaveBeenLastCalledWith("releases/failed/diagnosis", {
    changes,
  });
});

it("shows evidence for an inconclusive result without offering a fix", async () => {
  vi.mocked(request).mockResolvedValueOnce({
    explanation: "Could not identify a correction.",
    confidence: "inconclusive",
    evidence: ["Dependency request timed out"],
    can_apply: false,
  });
  showDiagnosis();
  expect(
    await screen.findByText("Dependency request timed out"),
  ).toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: /fix/i }),
  ).not.toBeInTheDocument();
});

it("labels both long values without truncating them and keeps the arrow with the proposed value", async () => {
  const current = "node ./scripts/" + "old-release-".repeat(8) + "start.mjs";
  const proposed = "node ./scripts/" + "new-release-".repeat(8) + "start.mjs";
  vi.mocked(request).mockResolvedValueOnce({
    ...report,
    changes: [{ field: "deploy.command", current, proposed }],
  });
  showDiagnosis();
  fireEvent.click(await screen.findByRole("button", { name: "Preview fix" }));
  const change = screen.getByRole("cell", {
    name: `Current: ${current}. Proposed: ${proposed}.`,
  });
  const previous = within(change)
    .getByText(current)
    .closest("del")?.parentElement;
  expect(previous).toHaveTextContent("Current");
  expect(previous).toHaveTextContent(current);
  const next = within(change)
    .getByText(proposed)
    .closest("strong")?.parentElement;
  expect(next).toHaveTextContent(/→/);
  expect(next).toHaveTextContent("Proposed");
  expect(next).toHaveTextContent(proposed);
});

it("flags a stale preview and does not offer to apply it again", async () => {
  vi.mocked(request)
    .mockResolvedValueOnce(report)
    .mockRejectedValueOnce(
      new ApiError("The pipeline changed; review the current settings", 409),
    );
  showDiagnosis();
  fireEvent.click(await screen.findByRole("button", { name: "Preview fix" }));
  fireEvent.click(screen.getByRole("button", { name: "Apply fix" }));
  expect(await screen.findByText(/pipeline changed/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Apply fix" })).toBeDisabled();
  expect(
    screen.getByRole("button", { name: "Close and refresh" }),
  ).toBeInTheDocument();
});
