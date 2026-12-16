import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { WorkspaceIntegrationsView } from "./WorkspaceIntegrationsView";

const feed = vi.hoisted(() => ({ data: undefined as unknown, admin: false }));
const dialog = vi.hoisted(() => vi.fn());
vi.mock("../providers/LiveProvider", () => ({
  useLiveFeed: () => ({ data: feed.data, status: "connected" }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ user: { platform_admin: feed.admin } }),
}));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn(), dialog }),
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

it("starts OAuth for the entered existing installation and surfaces API errors", async () => {
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (url) =>
    String(url).endsWith("installation_id=20")
      ? Response.json({ url: "#github-oauth" })
      : String(url).includes("/github/connect?")
        ? Response.json(
            { error: "Enter a valid installation ID" },
            { status: 400 },
          )
        : Response.json({
            configured: true,
            can_manage: true,
            integrations: [],
          }),
  );
  try {
    view({ configured: true, can_manage: true, integrations: [] });
    fireEvent.click(
      screen.getByRole("button", { name: "Connect existing installation" }),
    );
    const options = dialog.mock.lastCall?.[0];
    expect(options.title).toBe("Connect existing installation");
    render(options.fields);
    expect(screen.getByLabelText("Installation ID")).toBeRequired();
    const form = new FormData();
    form.set("installation_id", "");
    await expect(options.onSubmit(form)).rejects.toThrow(
      "Enter a valid installation ID",
    );
    form.set("installation_id", "20");
    await options.onSubmit(form);
    expect(window.location.hash).toBe("#github-oauth");
    expect(fetch).toHaveBeenCalledWith(
      "/api/workspaces/w1/integrations/github/connect?installation_id=20",
      expect.objectContaining({ method: "POST" }),
    );
  } finally {
    window.history.replaceState(null, "", window.location.pathname);
    fetch.mockRestore();
  }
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

it("renders the GitHub HUD stats, avatar, workspace logo badge, and expandable repositories", async () => {
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async (url) =>
    Response.json(
      String(url).includes("/integrations/i1")
        ? {
            integration: { id: "i1" },
            can_manage: true,
            repositories: [
              {
                integration_id: "i1",
                repository_id: 1,
                full_name: "acme/api",
                default_branch: "main",
                private: true,
                available: true,
              },
              {
                integration_id: "i1",
                repository_id: 2,
                full_name: "acme/web",
                default_branch: "trunk",
                private: false,
                available: false,
              },
            ],
          }
        : { configured: true, can_manage: true, integrations: [] },
    ),
  );
  try {
    const { container } = view(
      {
        configured: true,
        can_manage: true,
        app_slug: "startship-acme",
        avatar_integration_id: "i1",
        integrations: [
          {
            id: "i1",
            workspace_id: "w1",
            installation_id: 42,
            account_id: 7,
            account_login: "acme",
            account_type: "Organization",
            account_avatar_url: "https://avatars.githubusercontent.com/u/7?v=4",
            account_url: "https://github.com/acme",
            status: "active",
            connected_at: 1700000000,
            connected_actor: "alice",
            repository_selection: "all",
            repositories: 2,
            unavailable_repositories: 0,
            projects: 1,
            manage_url:
              "https://github.com/organizations/acme/settings/installations/42",
          },
        ],
      },
      true,
    );
    expect(screen.getByText("Workspace logo")).toBeVisible();
    expect(
      screen.getByText("Connected account · startship-acme"),
    ).toBeVisible();
    expect(screen.getByRole("link", { name: "App settings" })).toHaveAttribute(
      "href",
      "/system/github?workspace=w1",
    );
    const img = container.querySelector(".integration-avatar img");
    expect(img).toHaveAttribute(
      "src",
      "https://avatars.githubusercontent.com/u/7?v=4",
    );
    fireEvent.click(screen.getByRole("button", { name: /Repositories/i }));
    expect(await screen.findByRole("link", { name: "acme/api" })).toBeVisible();
    expect(screen.getByText("Private")).toBeVisible();
    expect(screen.getByText("Unavailable")).toBeVisible();
  } finally {
    fetch.mockRestore();
  }
});
