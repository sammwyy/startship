import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { WorkspaceIntegrationsView } from "./WorkspaceIntegrationsView";

const feed = vi.hoisted(() => ({ data: undefined as unknown, admin: false }));
vi.mock("../providers/LiveProvider", () => ({
  useLiveFeed: () => ({ data: feed.data, status: "connected" }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ user: { platform_admin: feed.admin } }),
}));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn(), dialog: vi.fn() }),
}));

function view(data: unknown, admin = false) {
  feed.data = data;
  feed.admin = admin;
  const client = new QueryClient();
  client.setQueryData(["workspaces/w1/integrations"], data);
  return render(
    <QueryClientProvider client={client}>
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
  expect(
    screen.queryByRole("button", { name: "Create GitHub App" }),
  ).not.toBeInTheDocument();
});

it("posts the manifest to GitHub in one click for a platform admin", async () => {
  const response = {
    url: "https://github.com/settings/apps/new?state=fixture-state",
    manifest: {
      url: "https://startship.example",
      default_permissions: { contents: "read" },
    },
  };
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async (url) =>
      Response.json(
        url === "/api/system/github-app/manifest"
          ? response
          : { configured: false, can_manage: true, integrations: [] },
      ),
    );
  const submit = vi
    .spyOn(HTMLFormElement.prototype, "submit")
    .mockImplementation(function (this: HTMLFormElement) {
      expect(this.action).toBe(response.url);
      expect(this.method).toBe("post");
      expect(new FormData(this).get("manifest")).toBe(
        JSON.stringify(response.manifest),
      );
    });
  try {
    view({ configured: false, can_manage: true, integrations: [] }, true);
    expect(
      screen.getByRole("link", { name: "System settings" }),
    ).toHaveAttribute("href", "/system/github?workspace=w1");
    fireEvent.click(screen.getByRole("button", { name: "Create GitHub App" }));
    await waitFor(() => expect(submit).toHaveBeenCalledOnce());
    expect(fetch).toHaveBeenCalledWith(
      "/api/system/github-app/manifest",
      expect.objectContaining({
        body: JSON.stringify({ workspace_id: "w1" }),
        method: "POST",
      }),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    fetch.mockRestore();
    submit.mockRestore();
  }
});
