import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useSession } from "../providers/SessionProvider";
import { queries } from "../services/queries";
import { SystemPoliciesView } from "../views/SystemPoliciesView";
import { AuditView } from "../views/access/AuditView";
import { UsersView } from "../views/access/UsersView";
import { SystemLayout, SystemPage } from "./SystemLayout";
import { DashboardLayout } from "./DashboardLayout";
import {
  SystemAppearanceView,
  SystemObservabilityView,
} from "../views/SystemSettingsViews";

vi.mock("../providers/SessionProvider", () => ({ useSession: vi.fn() }));
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ openNavigation: vi.fn(), setNavigation: vi.fn() }),
}));
vi.mock("../views/access/ActivityView", () => ({
  ActivityFeed: () => <p>Platform audit feed</p>,
}));

const dialogClose = HTMLDialogElement.prototype.close;
beforeEach(() => {
  HTMLDialogElement.prototype.close = vi.fn();
});
afterEach(() => {
  HTMLDialogElement.prototype.close = dialogClose;
  localStorage.removeItem("workspace");
});

function renderSystem(
  path: string,
  permissions: string[] = [],
  platformAdmin = false,
) {
  vi.mocked(useSession).mockReturnValue({
    ...useSessionDefaults,
    user: {
      id: "member",
      username: "member",
      platform_roles: [],
      platform_admin: platformAdmin,
    },
    can: (permission) => permissions.includes(permission),
  });
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.workspaces().queryKey, [
    { id: "studio", name: "Studio", permissions: ["firewall.view"] },
  ]);
  client.setQueryData(queries.updates().queryKey, {
    current: "0.1.0",
    commit: "abc",
    development: false,
    self_update: false,
    update_available: false,
  });
  client.setQueryData(queries.policies().queryKey, {
    security: { require_totp: false },
    git_source: { allow_local: false, allow_private_network: false },
    domains: {
      require_dns_verification: true,
      restrict_project_domains: true,
      admin_bypass: false,
    },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route element={<DashboardLayout />}>
            <Route element={<SystemLayout />}>
              <Route path="/system/updates" element={null} />
              <Route path="/system/host-firewall" element={null} />
              <Route path="/system/policies" element={<SystemPoliciesView />} />
              <Route
                path="/system/appearance"
                element={<SystemAppearanceView />}
              />
              <Route
                path="/system/observability"
                element={<SystemObservabilityView />}
              />
            </Route>
            <Route
              path="/system/roles/:roleId"
              element={<SystemPage title="Roles">Role details</SystemPage>}
            />
            <Route path="/system/users" element={<UsersView />} />
            <Route path="/system/audit" element={<AuditView />} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return within(screen.getByRole("navigation", { name: "System navigation" }));
}

const useSessionDefaults: ReturnType<typeof useSession> = {
  totp: null,
  completeTOTP: vi.fn(),
  login: vi.fn(),
  logout: vi.fn(),
  updateAccount: vi.fn(),
  loading: false,
  setupRequired: false,
  tokenRequired: false,
  onboardingActive: false,
  startOnboarding: vi.fn(),
  refreshSession: vi.fn(),
  completeOnboarding: vi.fn(),
  temporaryPassword: "",
  can: () => false,
  user: null,
  error: null,
};

it("uses one grouped sidebar and keeps appearance separate from platform settings", () => {
  const nav = renderSystem("/system/appearance");
  expect(screen.getByRole("main").closest(".sidebar-layout")).toHaveAttribute(
    "data-context",
    "system",
  );
  const sidebar = within(
    screen.getByRole("complementary", { name: "Dashboard sidebar" }),
  );
  expect(
    sidebar.getByTitle(`System settings: ${window.location.hostname}`),
  ).toHaveTextContent("System settings");
  expect(sidebar.getByText(window.location.hostname)).toBeVisible();
  expect(
    sidebar.queryByRole("button", { name: /^Workspace:/ }),
  ).not.toBeInTheDocument();
  expect(sidebar.queryByTitle("System settings")).not.toBeInTheDocument();
  expect(nav.getByText("Platform")).toBeVisible();
  expect(nav.getByText("Preferences")).toBeVisible();
  expect(nav.getByRole("link", { name: "Back to workspace" })).toHaveAttribute(
    "href",
    "/workspace/studio",
  );
  expect(
    nav.getByRole("link", { name: "Appearance", current: "page" }),
  ).toBeVisible();
  expect(
    nav.queryByRole("link", { name: "Observability" }),
  ).not.toBeInTheDocument();
  expect(
    nav.queryByRole("link", { name: "Host firewall" }),
  ).not.toBeInTheDocument();
  const main = within(screen.getByRole("main"));
  expect(main.queryByRole("navigation")).not.toBeInTheDocument();
  expect(
    main.getByRole("button", { name: /Switch to .* theme/ }),
  ).toBeVisible();
  expect(
    main.queryByRole("region", { name: "Router" }),
  ).not.toBeInTheDocument();
});

it("marks the Platform Admin's System shortcut as the current area", () => {
  renderSystem("/system/appearance", [], true);
  expect(screen.getByTitle("System settings")).toHaveAttribute(
    "aria-current",
    "location",
  );
});

it("lets a member without platform roles open and read Policies without editing", async () => {
  const nav = renderSystem("/system/appearance");
  await userEvent.click(nav.getByRole("link", { name: "Policies" }));

  expect(
    nav.getByRole("link", { name: "Policies", current: "page" }),
  ).toBeVisible();
  const main = within(screen.getByRole("main"));
  expect(main.getByRole("heading", { name: "Policies" })).toBeVisible();
  expect(main.getByRole("checkbox", { name: /Require DNS TXT/ })).toBeChecked();
  const controls = main.getAllByRole("checkbox");
  expect(controls).toHaveLength(6);
  controls.forEach((control) => expect(control).toBeDisabled());
  expect(
    main.queryByRole("button", { name: "Save policies" }),
  ).not.toBeInTheDocument();
});

it("cross-links the host firewall to the accessible workspace WAF", () => {
  const nav = renderSystem("/system/host-firewall", [
    "network.firewall",
    "firewall.view",
  ]);
  expect(nav.getByText("Security")).toBeVisible();
  expect(
    screen.getByText(/on the server itself, across all workspaces/),
  ).toBeVisible();
  expect(
    screen.getByRole("link", { name: "Workspace firewall" }),
  ).toHaveAttribute("href", "/workspace/studio/firewall");
});

it("does not expose platform observability settings without permission", () => {
  const nav = renderSystem("/system/observability");
  expect(
    nav.queryByRole("link", { name: "Observability" }),
  ).not.toBeInTheDocument();
  expect(screen.getByText("Observability access required")).toBeVisible();
  expect(
    screen.queryByRole("region", { name: "Observability settings" }),
  ).not.toBeInTheDocument();
});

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
