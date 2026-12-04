import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { EnvironmentView } from "./EnvironmentView";

const state = vi.hoisted(() => ({
  request: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: () => null,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "project", workspace_id: "workspace" },
    environment: { id: "stage", kind: "persistent", version: 5, limits: {} },
    refresh: state.refresh,
  }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({
    can: (permission: string) => permission === "environment.access.manage",
  }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn() }),
}));
vi.mock("../../services/api", () => ({ request: state.request }));

it("replaces only the selected environment's deny rules with its current version", async () => {
  const path = "projects/project/environments/stage/access";
  state.request.mockImplementation(async (endpoint: string) =>
    endpoint === "permissions"
      ? {
          permissions: [
            { scope: "project", key: "project.view", label: "View projects" },
          ],
        }
      : { version: 5, denies: [] },
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <EnvironmentView />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Permissions" }));
  await screen.findByText(
    "These rules restrict existing project access. They cannot grant access.",
  );
  fireEvent.change(await screen.findByLabelText("Assigned user or role ID"), {
    target: { value: "user-id" },
  });
  const add = screen.getByRole("button", { name: "Add restriction" });
  await waitFor(() => expect(add).toBeEnabled());
  fireEvent.click(add);
  fireEvent.click(
    await screen.findByRole("button", { name: "Save restrictions" }),
  );
  await waitFor(() =>
    expect(state.request).toHaveBeenCalledWith(
      path,
      {
        version: 5,
        denies: [
          {
            subject_type: "user",
            subject_id: "user-id",
            permission: "project.view",
          },
        ],
      },
      "PUT",
    ),
  );
});
