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
async function openForm() {
  await userEvent.click(
    await screen.findByRole("button", { name: "Add domain" }),
  );
}
describe("workspace domains", () => {
  it("lists and registers allowed domains in the current workspace, separate from settings", async () => {
    renderView();
    await screen.findByRole("heading", { name: "Domains" });
    expect(request).toHaveBeenCalledWith("workspaces/team/domains");
    expect(
      screen.getByRole("heading", { name: "example.com" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("Workspace name")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("textbox", { name: "Domain" }),
    ).not.toBeInTheDocument();
    await openForm();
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
    await openForm();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "https://NEW.example.com/",
    );
    await userEvent.click(screen.getByLabelText("Include all subdomains"));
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
    await openForm();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "*.new.example.com",
    );
    expect(
      screen.queryByLabelText("Include all subdomains"),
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
    await openForm();
    await userEvent.type(
      await screen.findByRole("textbox", { name: "Domain" }),
      "new.example.com",
    );
    await userEvent.click(screen.getByRole("button", { name: "Add domain" }));
    expect(
      await screen.findByRole("heading", { name: "Project assignments" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: "new.example.com project access" }),
    ).toHaveFocus();
    expect(
      screen.queryByRole("textbox", { name: "Domain" }),
    ).not.toBeInTheDocument();
  });
  it("keeps domains visible without exposing management controls to read-only members", async () => {
    canManage = false;
    renderView();
    await screen.findByRole("heading", { name: "Domains" });
    expect(
      screen.getByRole("heading", { name: "example.com" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Add domain" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Remove example.com" }),
    ).not.toBeInTheDocument();
  });
  it("discards a cancelled draft and restores focus to the add action", async () => {
    renderView();
    await openForm();
    const hostname = screen.getByRole("textbox", { name: "Domain" });
    expect(hostname).toHaveFocus();
    await userEvent.type(hostname, "draft.example.com");
    await userEvent.keyboard("{Escape}");
    expect(
      screen.queryByRole("textbox", { name: "Domain" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add domain" })).toHaveFocus();
    await openForm();
    expect(screen.getByRole("textbox", { name: "Domain" })).toHaveValue("");
  });
  it("searches domains and combines DNS status filters without changing their policies", async () => {
    vi.mocked(request).mockResolvedValue({
      can_manage: true,
      domains: [
        {
          id: "verified",
          name: "example.com",
          apex: true,
          verified: true,
          policies: { apex: "all" },
          routes: 2,
        },
        {
          id: "pending",
          name: "apps.example.net",
          subdomains: true,
          verified: false,
          policies: { descendants: "restricted" },
          routes: 0,
        },
      ],
    });
    renderView();
    await screen.findByRole("article", { name: "example.com" });
    await userEvent.click(screen.getByRole("button", { name: "Needs DNS 1" }));
    expect(
      screen.queryByRole("article", { name: "example.com" }),
    ).not.toBeInTheDocument();
    expect(
      within(
        screen.getByRole("article", { name: "apps.example.net" }),
      ).getByText("Restricted"),
    ).toBeInTheDocument();
    await userEvent.type(
      screen.getByRole("textbox", { name: "Search domains" }),
      "MISSING",
    );
    expect(
      screen.getByRole("heading", { name: "No matching domains" }),
    ).toBeInTheDocument();
    await userEvent.click(
      screen.getByRole("button", { name: "Clear filters" }),
    );
    expect(screen.getAllByRole("article")).toHaveLength(2);
    expect(request).toHaveBeenCalledTimes(1);
  });
  it("shows the DNS record on demand and verifies the specific domain", async () => {
    vi.mocked(request).mockResolvedValue({
      can_manage: true,
      domains: [
        {
          id: "pending",
          name: "pending.example.com",
          apex: true,
          routes: 0,
          verification_record: "_startship.pending.example.com",
          verification_token: "public-dns-proof",
        },
      ],
    });
    renderView();
    await userEvent.click(await screen.findByText("DNS setup instructions"));
    expect(screen.getByText("_startship.pending.example.com")).toBeVisible();
    expect(screen.getByText("public-dns-proof")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "Verify DNS" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/team/domains/pending/verify",
        undefined,
        "POST",
      ),
    );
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
