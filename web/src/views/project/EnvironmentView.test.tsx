import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, expect, it, vi } from "vitest";
import { EnvironmentView } from "./EnvironmentView";

const state = vi.hoisted(() => ({
  request: vi.fn(),
  refresh: vi.fn(),
  can: vi.fn(),
  kind: "persistent",
}));

vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: () => null,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    project: { id: "project", workspace_id: "workspace" },
    environment: { id: "stage", kind: state.kind, version: 5, limits: {} },
    environments: [{ id: "prod", name: "Production", kind: "persistent" }],
    refresh: state.refresh,
  }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: state.can }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn() }),
}));
vi.mock("../../services/api", () => ({ request: state.request }));

beforeEach(() => {
  state.kind = "persistent";
  state.can.mockImplementation(
    (permission: string) => permission === "environment.access.manage",
  );
});

it("replaces only the selected environment's deny rules with its current version", async () => {
  const path = "projects/project/environments/stage/access";
  state.request.mockImplementation(async (endpoint: string) =>
    endpoint === "permissions"
      ? {
          permissions: [
            { scope: "project", key: "project.view", label: "View projects" },
          ],
        }
      : { version: 5, denies: [] },
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <EnvironmentView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("tab", { name: "Permissions" }));
  await screen.findByText(
    "These rules restrict existing project access. They cannot grant access.",
  );
  fireEvent.change(await screen.findByLabelText("Assigned user or role ID"), {
    target: { value: "user-id" },
  });
  const add = screen.getByRole("button", { name: "Add restriction" });
  await waitFor(() => expect(add).toBeEnabled());
  fireEvent.click(add);
  fireEvent.click(
    await screen.findByRole("button", { name: "Save restrictions" }),
  );
  await waitFor(() =>
    expect(state.request).toHaveBeenCalledWith(
      path,
      {
        version: 5,
        denies: [
          {
            subject_type: "user",
            subject_id: "user-id",
            permission: "project.view",
          },
        ],
      },
      "PUT",
    ),
  );
});

it("separates settings from variables and keeps an unsaved variables draft when switching tabs", async () => {
  state.can.mockImplementation((permission: string) =>
    ["project.environment", "environment.secrets.manage"].includes(permission),
  );
  state.request.mockImplementation(async (path: string) => {
    if (path.endsWith("/inputs")) {
      return { version: 5, build: { MODE: "stage" }, runtime: {} };
    }
    if (path.endsWith("/env-groups")) {
      return { available: [], linked: [], variables: [], can_link: false };
    }
    return [];
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <EnvironmentView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  const settings = screen.getByRole("tab", {
    name: "Settings",
    selected: true,
  });
  const variables = screen.getByRole("tab", {
    name: "Variables",
    selected: false,
  });
  expect(screen.queryByRole("tab", { name: "Permissions" })).toBeNull();
  expect(
    screen.getByRole("heading", { name: "Target settings" }),
  ).toBeVisible();
  expect(screen.queryByRole("heading", { name: "Variables" })).toBeNull();
  const options = screen.getByRole("group", { name: "Deployment options" });
  expect(options).toHaveClass("check-options");
  expect(within(options).getAllByRole("checkbox")).toHaveLength(2);

  settings.focus();
  await userEvent.keyboard("{ArrowRight}");
  expect(screen.getByRole("tab", { name: "Resources" })).toHaveFocus();
  await userEvent.keyboard("{ArrowRight}");
  expect(variables).toHaveFocus();
  expect(variables).toHaveAttribute("aria-selected", "true");
  expect(screen.queryByRole("heading", { name: "Target settings" })).toBeNull();
  expect(screen.getByRole("tabpanel", { name: "Variables" })).toBeVisible();
  const build = await screen.findByLabelText("Build variables");
  expect(build).toHaveValue("MODE=stage");
  await userEvent.type(build, "{Enter}NEW_KEY=value");
  expect(
    screen.getByRole("heading", { name: "Runtime secrets" }),
  ).toBeVisible();
  expect(
    screen.getByRole("heading", { name: "Service bindings" }),
  ).toBeVisible();
  await userEvent.click(settings);
  await userEvent.click(variables);
  expect(build).toHaveValue("MODE=stage\nNEW_KEY=value");
  await userEvent.click(screen.getByRole("button", { name: "Save variables" }));
  await waitFor(() =>
    expect(state.request).toHaveBeenCalledWith(
      "projects/project/environments/stage/inputs",
      { version: 5, build: { MODE: "stage", NEW_KEY: "value" }, runtime: {} },
      "PUT",
    ),
  );
});

it("does not show persistent tabs for a preview environment", () => {
  state.kind = "preview";
  state.can.mockReturnValue(true);
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <EnvironmentView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(screen.queryByRole("tablist")).toBeNull();
  expect(screen.getByText(/Preview environments do not receive/)).toBeVisible();
});

it("shows the effective-variable diff without revealing a secret", async () => {
  state.can.mockImplementation(
    (permission: string) => permission === "project.environment",
  );
  state.request.mockImplementation(async (path: string) => {
    if (path.includes("/diff?"))
      return [
        {
          name: "TOKEN",
          scope: "runtime",
          left: { secret: true, value: "do-not-show" },
          right: null,
          status: "missing_right",
        },
      ];
    if (path.endsWith("/env-groups")) {
      return { available: [], linked: [], variables: [], can_link: false };
    }
    return [];
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <EnvironmentView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  await userEvent.click(screen.getByRole("tab", { name: "Variables" }));
  await userEvent.click(screen.getByRole("button", { name: "Compare" }));
  expect(
    await screen.findByRole("heading", { name: "Environment Diff" }),
  ).toBeVisible();
  expect(await screen.findByText("Missing in Production")).toBeVisible();
  expect(screen.getByLabelText("Masked secret")).toBeVisible();
  expect(screen.queryByText("do-not-show")).toBeNull();
});
