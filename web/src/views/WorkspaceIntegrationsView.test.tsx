import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { WorkspaceIntegrationsView } from "./WorkspaceIntegrationsView";

const feed = vi.hoisted(() => ({ data: undefined as unknown }));
vi.mock("../providers/LiveProvider", () => ({
  useLiveFeed: () => ({ data: feed.data, status: "connected" }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ user: { platform_admin: false } }),
}));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn(), dialog: vi.fn() }),
}));

function view(data: unknown) {
  feed.data = data;
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={["/workspace/w1/integrations"]}>
        <Routes>
          <Route
            path="/workspace/:workspaceId/integrations"
            element={<WorkspaceIntegrationsView />}
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

it("shows workspace-owned installations with status and remediation", () => {
  view({
    configured: true,
    can_manage: true,
    integrations: [
      {
        id: "i1",
        account_login: "my-org",
        account_type: "Organization",
        status: "suspended",
        connected_actor: "alice",
        repositories: 3,
        unavailable_repositories: 1,
        projects: 2,
        remediation: "Unsuspend the App installation on GitHub.",
        manage_url:
          "https://github.com/organizations/my-org/settings/installations/20",
      },
    ],
  });
  expect(screen.getByText("my-org")).toBeVisible();
  expect(screen.getByText("Suspended on GitHub")).toBeVisible();
  expect(
    screen.getByText("Unsuspend the App installation on GitHub."),
  ).toBeVisible();
  expect(screen.getByText("1 no longer accessible")).toBeVisible();
  expect(screen.getByRole("button", { name: "Connect GitHub" })).toBeVisible();
  expect(screen.getByRole("button", { name: "Disconnect" })).toBeVisible();
});

it("hides management for viewers and explains an unregistered App", () => {
  view({ configured: false, can_manage: false, integrations: [] });
  expect(screen.getByText("GitHub App not registered")).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Connect GitHub" }),
  ).not.toBeInTheDocument();
});
