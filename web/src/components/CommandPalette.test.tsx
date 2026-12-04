import { useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { CommandPalette } from "./CommandPalette";
import type { Project, Workspace } from "../services/types";

vi.mock("../services/api", () => ({ request: vi.fn() }));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({
    user: { username: "member" },
    can: (permission: string, scope?: { permissions?: string[] }) =>
      scope?.permissions?.includes(permission) ?? false,
  }),
}));
const workspace = { id: "design", name: "Design" };
const project = {
  id: "web",
  name: "Web Portal",
  workspace_id: workspace.id,
  git_url: "https://example.test/web",
  permissions: ["deploy", "logs.view"],
};
const { showModal, close } = HTMLDialogElement.prototype;

beforeEach(() => {
  HTMLDialogElement.prototype.showModal = function () {
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close = function () {
    this.removeAttribute("open");
  };
  vi.mocked(request)
    .mockReset()
    .mockImplementation(async (path) => {
      if (path === "projects?workspace_id=design") return [project];
      if (path === "projects/web/deploy") return { id: "new-release" };
      if (path.endsWith("/networks"))
        return { networks: [{ id: "net", name: "Private Mesh" }] };
      return [];
    });
});

afterEach(() => {
  HTMLDialogElement.prototype.showModal = showModal;
  HTMLDialogElement.prototype.close = close;
  delete document.documentElement.dataset.theme;
  delete document.documentElement.dataset.themePreference;
  delete document.documentElement.dataset.themeStyle;
  localStorage.clear();
});

function view(
  context: {
    workspace?: Workspace;
    project?: Project;
    workspaces?: Workspace[];
  } = {},
) {
  function Harness() {
    const [open, setOpen] = useState(false);
    const location = useLocation();
    return (
      <>
        <button onClick={() => setOpen(true)}>Open palette</button>
        <output aria-label="Location">
          {location.pathname}
          {location.search}
          {location.hash}
        </output>
        <CommandPalette
          open={open}
          setOpen={setOpen}
          workspaces={[workspace]}
          workspacesPending={false}
          workspacesError={false}
          {...context}
        />
      </>
    );
  }
  return render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <MemoryRouter>
        <UIProvider>
          <Harness />
        </UIProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

it("shows general, parent workspace, and project commands together and deduplicates destinations", async () => {
  const user = userEvent.setup();
  view({
    workspace,
    project: {
      ...project,
      permissions: [...project.permissions, "project.settings"],
    },
  });
  await user.keyboard("{Control>}k{/Control}");
  expect(screen.getByRole("group", { name: "General" })).toBeVisible();
  const projectGroup = screen.getByRole("group", {
    name: "Project · Web Portal",
  });
  const workspaceGroup = screen.getByRole("group", {
    name: "Workspace · Design",
  });
  expect(
    within(projectGroup).getByRole("option", { name: /Project settings/ }),
  ).toBeVisible();
  expect(
    within(workspaceGroup).getByRole("option", { name: /Workspace settings/ }),
  ).toBeVisible();
  await user.type(screen.getByRole("combobox"), "workspace settings");
  expect(
    screen.getAllByRole("option", { name: /Workspace settings/ }),
  ).toHaveLength(1);
  await user.keyboard("{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/workspace/design/settings",
  );
});

it("searches apps and services in another workspace even if one resource endpoint is forbidden", async () => {
  const user = userEvent.setup();
  vi.mocked(request).mockImplementation(async (path) => {
    if (path === "workspaces/operations/apps")
      return {
        apps: [{ id: "wiki", name: "Team Wiki", recipe: { containers: [] } }],
      };
    if (path === "workspaces/operations/services")
      return {
        services: [
          { id: "postgres", name: "Production database", status: "stopped" },
        ],
      };
    if (path === "workspaces/design/services") throw new Error("Forbidden");
    return [];
  });
  view({
    workspace,
    workspaces: [workspace, { id: "operations", name: "Operations" }],
  });
  await user.keyboard("{Control>}k{/Control}");
  await user.type(screen.getByRole("combobox"), "team wiki");
  expect(
    await screen.findByRole("option", { name: /Team Wiki Operations \/ App/ }),
  ).toBeVisible();
  await user.keyboard("{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/workspace/operations/apps/wiki",
  );
  await user.keyboard("{Control>}k{/Control}");
  await user.type(screen.getByRole("combobox"), "production database");
  expect(
    await screen.findByRole("option", {
      name: /Production database Operations \/ Service/,
    }),
  ).toBeVisible();
  await user.keyboard("{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/workspace/operations/services/postgres",
  );
});

it("focuses search on Ctrl+K and uses arrows and Enter to jump to a different workspace resource", async () => {
  const user = userEvent.setup();
  view();
  expect(request).not.toHaveBeenCalled();
  await user.keyboard("{Control>}k{/Control}");
  const input = screen.getByRole("combobox");
  expect(input).toHaveFocus();
  await user.type(input, "private msh");
  const network = await screen.findByRole("option", { name: /Private Mesh/ });
  expect(network).toHaveAttribute("aria-selected", "true");
  await user.keyboard("{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/workspace/design/networks#network-net",
  );
  expect(
    screen.queryByRole("dialog", { name: "Command palette" }),
  ).not.toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "Open palette" }));
  await user.type(screen.getByRole("combobox"), "web portal");
  const overview = await screen.findByRole("option", {
    name: /Web Portal Design \/ Project/,
  });
  expect(overview).toHaveAttribute("aria-selected", "true");
  await user.keyboard("{ArrowDown}");
  expect(overview).toHaveAttribute("aria-selected", "false");
  expect(screen.getByRole("option", { selected: true })).toBeVisible();
  await user.keyboard("{ArrowUp}{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/project/web/overview",
  );
});

it("supports Meta+K, a theme quick action, and dismissing the dialog", async () => {
  const user = userEvent.setup();
  view();
  await user.keyboard("{Meta>}k{/Meta}");
  await user.type(screen.getByRole("combobox"), "light mode");
  await user.keyboard("{Enter}");
  expect(document.documentElement.dataset.theme).toBe("light");
  await user.keyboard("{Meta>}k{/Meta}");
  await user.type(screen.getByRole("combobox"), "carbon");
  await user.keyboard("{Enter}");
  expect(document.documentElement.dataset.themeStyle).toBe("carbon");
  await user.keyboard("{Control>}k{/Control}");
  fireEvent(
    screen.getByRole("dialog", { name: "Command palette" }),
    new Event("cancel", { cancelable: true }),
  );
  expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
});

it("requires confirmation before deploying and then opens the queued release", async () => {
  const user = userEvent.setup();
  view();
  await user.keyboard("{Control>}k{/Control}");
  await user.type(screen.getByRole("combobox"), "deploy web portal");
  await screen.findByRole("option", { name: /Deploy Web Portal/ });
  await user.keyboard("{Enter}");
  expect(
    screen.getByRole("dialog", { name: "Deploy Web Portal?" }),
  ).toBeVisible();
  expect(request).not.toHaveBeenCalledWith(
    "projects/web/deploy",
    expect.anything(),
  );
  await user.click(screen.getByRole("button", { name: "Deploy" }));
  await screen.findByText("Project deployment queued");
  expect(request).toHaveBeenCalledWith("projects/web/deploy", {
    no_cache: false,
  });
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/project/web/deployments?release=new-release",
  );
});

it("navigates by the exact current project name instead of selecting its deploy action", async () => {
  const user = userEvent.setup();
  view({ workspace, project });
  await user.keyboard("{Control>}k{/Control}");
  await user.type(screen.getByRole("combobox"), "Web Portal");
  const result = await screen.findByRole("option", {
    name: /Web Portal Design \/ Project/,
  });
  expect(result).toHaveAttribute("aria-selected", "true");
  await user.keyboard("{Enter}");
  expect(screen.getByLabelText("Location")).toHaveTextContent(
    "/project/web/overview",
  );
  expect(
    screen.queryByRole("dialog", { name: "Deploy Web Portal?" }),
  ).not.toBeInTheDocument();
});
