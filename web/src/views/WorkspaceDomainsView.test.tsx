import { Suspense } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { WorkspaceDomainsView } from "./WorkspaceDomainsView";

vi.mock("../services/api", () => ({ request: vi.fn(), remove: vi.fn() }));
let canManage = true;
beforeEach(() => {
  vi.clearAllMocks();
  canManage = true;
  vi.mocked(request).mockImplementation(async () => ({
    can_manage: canManage,
    domains: [
      {
        id: "d1",
        name: "example.com",
        apex: true,
        subdomains: true,
        policies: { apex: "restricted", descendants: "restricted" },
        routes: 2,
      },
    ],
  }));
});
function renderView() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  });
  render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <MemoryRouter initialEntries={["/workspace/team/domains"]}>
          <Suspense fallback="Loading…">
            <Routes>
              <Route
                path="/workspace/:workspaceId/domains"
                element={<WorkspaceDomainsView />}
              />
            </Routes>
          </Suspense>
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );
}
describe("workspace domains", () => {
  it("lists and registers allowed domains in the current workspace, separate from settings", async () => {
    renderView();
    await screen.findByRole("heading", { name: "Domains" });
    expect(request).toHaveBeenCalledWith("workspaces/team/domains");
    expect(
      screen.getByText("example.com", { selector: ".domain-name > span" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("Workspace name")).not.toBeInTheDocument();
    await userEvent.type(
      screen.getByRole("textbox", { name: "Domain" }),
      "new.example.com",
    );
    await userEvent.click(screen.getByRole("button", { name: "Add domain" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith("workspaces/team/domains", {
        name: "new.example.com",
        subdomains: false,
        policies: { apex: "restricted" },
      }),
    );
  });
  it("registers root and subdomain access in one save when all projects are selected", async () => {
    renderView();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "https://NEW.example.com/",
    );
    await userEvent.click(
      screen.getByLabelText("Also allow subdomains, such as app.example.com"),
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Project access" }),
    );
    await userEvent.click(screen.getByRole("option", { name: "All projects" }));
    await userEvent.click(screen.getByRole("button", { name: "Add domain" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith("workspaces/team/domains", {
        name: "new.example.com",
        subdomains: true,
        policies: { apex: "all", descendants: "all" },
      }),
    );
  });
  it("only sets descendant policy for a wildcard and keeps destructive options opt-in", async () => {
    renderView();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "*.new.example.com",
    );
    expect(
      screen.queryByLabelText("Also allow subdomains, such as app.example.com"),
    ).not.toBeInTheDocument();
    await userEvent.click(screen.getByText("Advanced options"));
    await userEvent.click(
      screen.getByLabelText(
        "Detach public routes that would no longer be allowed under this more-specific domain",
      ),
    );
    await userEvent.click(screen.getByRole("button", { name: "Add domain" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/team/domains?detach=true",
        {
          name: "*.new.example.com",
          subdomains: true,
          policies: { descendants: "restricted" },
        },
      ),
    );
  });
  it("opens project assignments immediately after adding a restricted domain", async () => {
    let added = false;
    const domain = {
      id: "new",
      name: "new.example.com",
      apex: true,
      policies: { apex: "restricted" },
      routes: 0,
    };
    vi.mocked(request).mockImplementation(async (path, body) => {
      if (path === "projects?workspace_id=team") return [];
      if (body) {
        added = true;
        return domain;
      }
      return { can_manage: true, domains: added ? [domain] : [] };
    });
    renderView();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "new.example.com",
    );
    await userEvent.click(screen.getByRole("button", { name: "Add domain" }));
    expect(
      await screen.findByRole("heading", { name: "Project assignments" }),
    ).toBeInTheDocument();
  });
  it("keeps domains visible without exposing management controls to read-only members", async () => {
    canManage = false;
    renderView();
    await screen.findByRole("heading", { name: "Domains" });
    expect(
      screen.getByText("example.com", { selector: ".domain-name > span" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Add domain" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Remove" }),
    ).not.toBeInTheDocument();
  });
  it("sets apex policy and explicitly detaches affected routes", async () => {
    vi.mocked(request).mockImplementation(async (path) => {
      if (path === "projects?workspace_id=team") return [];
      return {
        can_manage: true,
        domains: [
          {
            id: "d1",
            name: "example.com",
            apex: true,
            policies: { apex: "restricted" },
            routes: 2,
          },
        ],
      };
    });
    renderView();
    await userEvent.click(
      await screen.findByRole("button", { name: "Manage access" }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Apex policy" }));
    await userEvent.click(
      within(screen.getByRole("listbox", { name: "Apex policy" })).getByRole(
        "option",
        { name: "Selected projects" },
      ),
    );
    await userEvent.click(
      screen.getByLabelText(
        "Detach public routes that would no longer be allowed",
      ),
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Save policies" }),
    );
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/team/domains/d1?detach=true",
        { policies: { apex: "selected", descendants: "" } },
        "PATCH",
      ),
    );
  });
});
