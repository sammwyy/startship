import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { GitOpsSettings } from "./GitOpsSettings";
import { request } from "../../services/api";
import { useLiveFeed } from "../../providers/LiveProvider";

vi.mock("../../services/api", () => ({
  request: vi.fn().mockResolvedValue({}),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn() }),
}));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveFeed: vi.fn(() => ({
    data: {
      config: {
        enabled: true,
        mode: "detect",
        repository_url: "https://example.test/infra.git",
        integration_id: "",
        repository_id: 0,
        branch: "main",
        path: "startship.yaml",
        interval_seconds: 300,
      },
      status: {
        result: "drift",
        drift: { create: 0, update: 1, delete: 0, conflicts: 0 },
      },
    },
  })),
}));

it("shows live drift and saves the selected mode before allowing a manual check", async () => {
  const user = userEvent.setup();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <GitOpsSettings id="team" github={false} />
    </QueryClientProvider>,
  );
  expect(useLiveFeed).toHaveBeenCalledWith({
    topic: "gitops",
    workspace_id: "team",
  });
  expect(screen.getByText("Drift detected")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Reconciliation mode" }));
  await user.click(
    screen.getByRole("option", { name: "Apply changes automatically" }),
  );
  await user.click(
    screen.getByRole("button", { name: "Save GitOps settings" }),
  );
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      "workspaces/team/gitops",
      expect.objectContaining({ enabled: true, mode: "apply", branch: "main" }),
      "PUT",
    ),
  );
  await user.click(screen.getByRole("button", { name: "Sync now" }));
  expect(request).toHaveBeenCalledWith("workspaces/team/gitops/sync", {});
});
