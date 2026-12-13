import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  Link,
  MemoryRouter,
  Route,
  Routes,
  useLocation,
  useNavigate,
} from "react-router-dom";
import { useLiveFeed } from "../providers/LiveProvider";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { ObservabilitySettings } from "../components/ObservabilitySettings";
import { NotificationSettings } from "./workspace/NotificationSettings";
import { GitOpsSettings } from "./workspace/GitOpsSettings";
import { WorkspaceSettingsView } from "./WorkspaceSettingsView";

const session = vi.hoisted(() => ({
  permissions: new Set<string>(),
  workspace: { id: "ws", name: "Team" },
}));

vi.mock("../services/api", () => ({ request: vi.fn() }));
vi.mock("../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: session.workspace }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({
    can: (permission: string) => session.permissions.has(permission),
  }),
}));
vi.mock("../providers/LiveProvider", () => ({
  useLiveFeed: vi.fn(() => ({
    data: { enabled: false, slug: "team", title: "Team status", projects: [] },
  })),
  useLiveSubscription: vi.fn(),
}));
vi.mock("../components/ObservabilitySettings", () => ({
  ObservabilitySettings: vi.fn(() => <h2>Retention settings</h2>),
}));
vi.mock("./workspace/NotificationSettings", () => ({
  NotificationSettings: vi.fn(() => (
    <label>
      Channel draft
      <input />
    </label>
  )),
}));
vi.mock("./workspace/GitOpsSettings", () => ({
  GitOpsSettings: vi.fn(() => <h2>Repository sync</h2>),
}));

let client: QueryClient;
beforeEach(() => {
  vi.clearAllMocks();
  session.permissions = new Set([
    "workspace.manage",
    "observability.manage",
    "integrations.view",
  ]);
  session.workspace = { id: "ws", name: "Team" };
  vi.mocked(request).mockResolvedValue([]);
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
});
afterEach(() => {
  cleanup();
  client.clear();
});

function Navigation() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output aria-label="Current location">
        {location.pathname}
        {location.search}
      </output>
      <button onClick={() => navigate(-1)}>Back</button>
      <Link to="/workspace/other/settings">Other workspace</Link>
    </>
  );
}

function settings(entry = "/workspace/ws/settings") {
  return render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <MemoryRouter initialEntries={[entry]}>
          <Navigation />
          <Routes>
            <Route
              path="/workspace/:workspaceId/settings"
              element={<WorkspaceSettingsView />}
            />
          </Routes>
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );
}

it("keeps General focused and does not load unopened settings", () => {
  settings();
  const navigation = screen.getByRole("navigation", {
    name: "Workspace settings sections",
  });
  expect(within(navigation).getAllByRole("link")).toHaveLength(5);
  expect(
    within(navigation).getByRole("link", { name: "General" }),
  ).toHaveAttribute("aria-current", "page");
  expect(screen.getByRole("textbox", { name: "Workspace name" })).toHaveValue(
    "Team",
  );
  expect(screen.getAllByRole("region")).toHaveLength(1);
  expect(ObservabilitySettings).not.toHaveBeenCalled();
  expect(NotificationSettings).not.toHaveBeenCalled();
  expect(GitOpsSettings).not.toHaveBeenCalled();
  expect(useLiveFeed).not.toHaveBeenCalled();
  expect(request).not.toHaveBeenCalled();
});

it("preserves separate drafts while navigating sections and browser history", async () => {
  const user = userEvent.setup();
  settings("/workspace/ws/settings?from=search");
  const name = screen.getByRole("textbox", { name: "Workspace name" });
  await user.clear(name);
  await user.type(name, "New team");
  await user.click(screen.getByRole("link", { name: "Notifications" }));
  expect(screen.getByLabelText("Current location")).toHaveTextContent(
    "?from=search&section=notifications",
  );
  expect(name).not.toBeVisible();
  await user.type(
    screen.getByRole("textbox", { name: "Channel draft" }),
    "Unfinished channel",
  );
  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByRole("textbox", { name: "Workspace name" })).toHaveValue(
    "New team",
  );
  await user.click(screen.getByRole("link", { name: "Notifications" }));
  expect(screen.getByRole("textbox", { name: "Channel draft" })).toHaveValue(
    "Unfinished channel",
  );
  await user.click(screen.getByRole("link", { name: "General" }));
  expect(screen.getByLabelText("Current location")).toHaveTextContent(
    "/workspace/ws/settings?from=search",
  );
  expect(screen.getAllByRole("region")).toHaveLength(1);
  expect(request).not.toHaveBeenCalled();
});

it.each([
  ["gitops", "Repository sync"],
  ["observability", "Retention settings"],
  ["status-page", "Status page"],
])("opens the %s section directly", async (section, heading) => {
  settings(`/workspace/ws/settings?section=${section}`);
  expect(
    await screen.findByRole("heading", { name: heading }),
  ).toBeInTheDocument();
  expect(
    screen.queryByRole("textbox", { name: "Workspace name" }),
  ).not.toBeInTheDocument();
  expect(screen.getAllByRole("region")).toHaveLength(1);
  if (section === "status-page") {
    expect(useLiveFeed).toHaveBeenCalledWith({
      topic: "status_page",
      workspace_id: "ws",
    });
    expect(screen.getByLabelText("Page title")).toHaveValue("Team status");
  }
});

it("saves the name without submitting any other settings", async () => {
  const user = userEvent.setup();
  const invalidate = vi.spyOn(client, "invalidateQueries");
  settings();
  await user.clear(screen.getByLabelText("Workspace name"));
  await user.type(screen.getByLabelText("Workspace name"), "Renamed team");
  await user.click(screen.getByRole("button", { name: "Save changes" }));
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      "workspaces/ws",
      { name: "Renamed team" },
      "PATCH",
    ),
  );
  expect(invalidate).toHaveBeenCalledWith(
    expect.objectContaining({ queryKey: ["workspaces"] }),
  );
  expect(await screen.findByText("Workspace saved")).toBeInTheDocument();
  expect(request).toHaveBeenCalledTimes(1);
});

it("allows observability-only access without exposing manager sections or subscriptions", () => {
  session.permissions = new Set(["observability.manage"]);
  settings("/workspace/ws/settings?section=gitops");
  const navigation = screen.getByRole("navigation", {
    name: "Workspace settings sections",
  });
  expect(within(navigation).getAllByRole("link")).toHaveLength(2);
  expect(
    within(navigation).queryByRole("link", { name: "GitOps" }),
  ).not.toBeInTheDocument();
  expect(screen.getByLabelText("Workspace name")).toBeDisabled();
  expect(useLiveFeed).not.toHaveBeenCalled();
  expect(GitOpsSettings).not.toHaveBeenCalled();
});

it("allows an observability-only user to deep link to retention settings", () => {
  session.permissions = new Set(["observability.manage"]);
  settings("/workspace/ws/settings?section=observability");
  expect(
    screen.getByRole("heading", { name: "Retention settings" }),
  ).toBeInTheDocument();
  expect(NotificationSettings).not.toHaveBeenCalled();
  expect(useLiveFeed).not.toHaveBeenCalled();
});

it("falls back to General for an unknown section", () => {
  settings("/workspace/ws/settings?section=unknown");
  expect(screen.getByRole("link", { name: "General" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  expect(screen.getByLabelText("Workspace name")).toBeInTheDocument();
});

it("does not carry drafts into a different workspace", async () => {
  const user = userEvent.setup();
  settings();
  await user.type(screen.getByLabelText("Workspace name"), " draft");
  await user.click(screen.getByRole("link", { name: "Notifications" }));
  await user.type(screen.getByLabelText("Channel draft"), "Private draft");
  session.workspace = { id: "other", name: "Other team" };
  await user.click(screen.getByRole("link", { name: "Other workspace" }));
  expect(screen.getByLabelText("Workspace name")).toHaveValue("Other team");
  await user.click(screen.getByRole("link", { name: "Notifications" }));
  expect(screen.getByLabelText("Channel draft")).toHaveValue("");
});
