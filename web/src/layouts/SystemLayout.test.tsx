import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { useSession } from "../providers/SessionProvider";
import { queries } from "../services/queries";
import { AuditView } from "../views/access/AuditView";
import { UsersView } from "../views/access/UsersView";
import { SystemLayout, SystemPage } from "./SystemLayout";

vi.mock("../providers/SessionProvider", () => ({ useSession: vi.fn() }));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ openNavigation: vi.fn() }),
}));
vi.mock("../views/access/ActivityView", () => ({
  ActivityFeed: () => <p>Platform audit feed</p>,
}));

function renderSystem(path: string, permissions: string[] = []) {
  vi.mocked(useSession).mockReturnValue({
    ...useSessionDefaults,
    can: (permission) => permissions.includes(permission),
  });
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.updates().queryKey, {
    current: "0.1.0",
    commit: "abc",
    development: false,
    self_update: false,
    update_available: false,
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/system" element={<SystemLayout />} />
          <Route path="/system/updates" element={<SystemLayout />} />
          <Route
            path="/system/roles/:roleId"
            element={<SystemPage title="Roles">Role details</SystemPage>}
          />
          <Route path="/system/users" element={<UsersView />} />
          <Route path="/system/audit" element={<AuditView />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return within(screen.getByRole("navigation", { name: "System navigation" }));
}

const useSessionDefaults: ReturnType<typeof useSession> = {
  login: vi.fn(),
  logout: vi.fn(),
  updateAccount: vi.fn(),
  loading: false,
  setupRequired: false,
  temporaryPassword: "",
  can: () => false,
  user: null,
  error: null,
};

it("identifies Updates as a dedicated System page", () => {
  const nav = renderSystem("/system/updates");
  expect(screen.getByRole("heading", { name: "Updates" })).toBeVisible();
  expect(
    nav.getByRole("link", { name: "Updates", current: "page" }),
  ).toBeVisible();
});

it("shows the platform access links and marks Roles active on a role detail", () => {
  const nav = renderSystem("/system/roles/platform-admin", [
    "users.manage",
    "audit.view",
  ]);
  expect(
    nav.getByRole("link", { name: "Roles", current: "page" }),
  ).toHaveAttribute("href", "/system/roles");
  expect(nav.getByRole("link", { name: "Users" })).toHaveAttribute(
    "href",
    "/system/users",
  );
  expect(nav.getByRole("link", { name: "Audit log" })).toHaveAttribute(
    "href",
    "/system/audit",
  );
});

it.each([
  ["users", "You do not have permission to manage users."],
  ["audit", "You do not have permission to view the audit log."],
])(
  "gates the %s page and link without hiding read-only Roles",
  (path, message) => {
    const nav = renderSystem(`/system/${path}`);
    expect(nav.getByRole("link", { name: "Roles" })).toBeVisible();
    expect(nav.queryByRole("link", { name: "Users" })).not.toBeInTheDocument();
    expect(
      nav.queryByRole("link", { name: "Audit log" }),
    ).not.toBeInTheDocument();
    expect(screen.getByText(message)).toBeVisible();
    expect(screen.queryByText("Platform audit feed")).not.toBeInTheDocument();
  },
);
