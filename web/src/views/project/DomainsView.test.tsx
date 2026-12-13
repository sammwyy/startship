import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { UIProvider } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { DomainsView } from "./DomainsView";

const context = vi.hoisted(() => ({
  admin: false,
  refresh: vi.fn(),
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "project", name: "Website", workspace_id: "team" },
    environment: { id: "production", name: "Production", kind: "persistent" },
    environments: [{ id: "production", name: "Production" }],
    containers: [{ id: "web", name: "website", port: 3000 }],
    routes: [],
    refresh: context.refresh,
  }),
}));
vi.mock("../../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { id: "team" } }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({
    user: { platform_admin: context.admin },
    can: () => true,
  }),
}));
vi.mock("../../services/certificates", async (original) => ({
  ...(await original<typeof import("../../services/certificates")>()),
  useCertificates: () => ({}),
}));
vi.mock("../../services/api", () => ({ request: vi.fn(), remove: vi.fn() }));

function renderView() {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <UIProvider>
        <MemoryRouter>
          <DomainsView />
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  context.admin = false;
  vi.mocked(request).mockResolvedValue([]);
});

describe("project domain setup", () => {
  it("lets platform admins connect a hostname without leaving the project to register it first", async () => {
    context.admin = true;
    renderView();
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    const editor = await screen.findByRole("region", {
      name: "Connect a domain",
    });
    await user.type(
      within(editor).getByLabelText("Hostname"),
      "https://APP.example.com/",
    );
    await user.click(
      within(editor).getByRole("button", { name: "Connect domain" }),
    );
    expect(request).toHaveBeenCalledWith(
      "projects/project/environments/production/routes",
      {
        project_id: "project",
        host: "app.example.com",
        container_id: "web",
        path_prefix: "/",
        port: 0,
        strip_prefix: false,
        certificate_id: "",
        force_https: false,
      },
      "POST",
    );
    expect(context.refresh).toHaveBeenCalled();
  });
  it("keeps domain delegation required for members without eligible hostnames", async () => {
    renderView();
    await userEvent.click(
      screen.getByRole("button", { name: "Connect domain" }),
    );
    const editor = await screen.findByRole("region", {
      name: "Connect a domain",
    });
    expect(
      screen.getByRole("link", { name: "Workspace Domains" }),
    ).toHaveAttribute("href", "/workspace/team/domains");
    await userEvent.type(
      within(editor).getByLabelText("Hostname"),
      "app.example.com",
    );
    expect(
      within(editor).getByRole("button", { name: "Connect domain" }),
    ).toBeDisabled();
  });
});
