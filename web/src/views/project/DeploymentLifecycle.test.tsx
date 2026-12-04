import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { ConfigSync } from "./DeploymentLifecycle";

const state = vi.hoisted(() => ({
  request: vi.fn(),
  refresh: vi.fn(),
  notify: vi.fn(),
}));

vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "api" },
    environment: { id: "prod", version: 2 },
    environments: [
      { id: "stage", name: "Staging", kind: "persistent", state: "enabled" },
      { id: "preview", name: "Preview", kind: "preview", state: "enabled" },
    ],
    refresh: state.refresh,
  }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({
    run: (fn: () => Promise<void>) => fn(),
    notify: state.notify,
  }),
}));
vi.mock("../../services/api", () => ({ request: state.request }));

it("previews public input changes and applies the exact versions shown", async () => {
  const path = "projects/api/environments/prod/config-sync";
  state.request.mockResolvedValue({
    source_environment_id: "stage",
    source_version: 9,
    target_version: 2,
    changes: [{ phase: "runtime", name: "LABEL", before: "old", after: "new" }],
  });
  render(<ConfigSync />);
  expect(
    screen.getByRole("button", { name: "Preview changes" }),
  ).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Source environment" }));
  expect(
    screen.queryByRole("option", { name: "Preview" }),
  ).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("option", { name: "Staging" }));
  fireEvent.click(screen.getByRole("button", { name: "Preview changes" }));
  await screen.findByText("LABEL");
  expect(state.request).toHaveBeenCalledWith(path + "/preview", {
    source_environment_id: "stage",
  });
  fireEvent.click(screen.getByRole("button", { name: "Apply configuration" }));
  await waitFor(() => expect(state.refresh).toHaveBeenCalled());
  expect(state.request).toHaveBeenLastCalledWith(path, {
    source_environment_id: "stage",
    source_version: 9,
    target_version: 2,
  });
});
