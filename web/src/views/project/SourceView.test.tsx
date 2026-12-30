import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { SourceFields } from "../../components/SourceFields";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Project } from "../../services/types";
import { SourceView } from "./SourceView";

const state = vi.hoisted(() => ({
  project: {} as Project,
  editable: true,
  canManageEnvironments: true,
  refresh: vi.fn(),
  notify: vi.fn(),
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({ project: state.project, refresh: state.refresh }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({
    can: (permission: string) =>
      permission === "project.settings"
        ? state.editable
        : permission !== "environments.manage" || state.canManageEnvironments,
  }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: state.notify }),
}));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

beforeEach(() => {
  state.editable = true;
  state.canManageEnvironments = true;
  state.refresh.mockClear();
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const project = {
  id: "project-1",
  name: "Example",
  workspace_id: "workspace-1",
  webhook_secret: "fixture-secret",
};

function renderSource() {
  const client = new QueryClient();
  client.setQueryData(["workspaces/workspace-1/integrations"], {
    integrations: [],
    can_manage: true,
    configured: true,
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <SourceView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

it("shows the payload URL and revealable secret for a manual source", () => {
  state.project = project;
  renderSource();

  expect(screen.getByLabelText("Payload URL")).toHaveValue(
    `${location.origin}/api/webhooks/github/project-1`,
  );
  expect(screen.getByLabelText("Webhook secret")).toHaveAttribute(
    "type",
    "password",
  );
  fireEvent.click(screen.getByRole("button", { name: "Show secret" }));
  expect(screen.getByLabelText("Webhook secret")).toHaveAttribute(
    "type",
    "text",
  );
});

it("uses the server's public webhook URL for a manual source", async () => {
  state.project = project;
  const webhook_url =
    "https://hooks.example.com/_public/webhooks/github/project-1";
  vi.spyOn(globalThis, "fetch").mockImplementation(async (path) =>
    path === "/api/projects/project-1/source"
      ? Response.json({ kind: "git", webhook_url })
      : Response.json({ integrations: [] }),
  );
  renderSource();
  await waitFor(() =>
    expect(screen.getByLabelText("Payload URL")).toHaveValue(webhook_url),
  );
});

it("saves changed webhook filters and allows clearing default skip markers", async () => {
  state.project = { ...project, auto_deploy: true };
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => Response.json({}));
  renderSource();
  fireEvent.click(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  );
  fireEvent.change(screen.getByLabelText("Branches"), {
    target: { value: " main \n feature/**\n" },
  });
  fireEvent.change(screen.getByLabelText("Include paths"), {
    target: { value: "src/**" },
  });
  fireEvent.change(screen.getByLabelText("Skip markers"), {
    target: { value: "" },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Save automatic deployments" }),
  );
  await waitFor(() =>
    expect(fetch).toHaveBeenCalledWith(
      "/api/projects/project-1",
      expect.objectContaining({
        method: "PATCH",
        body: JSON.stringify({
          auto_deploy: false,
          webhook_filters: {
            branches: ["main", "feature/**"],
            include_paths: ["src/**"],
            exclude_paths: [],
            skip_markers: [],
          },
        }),
      }),
    ),
  );
  await waitFor(() => expect(state.refresh).toHaveBeenCalled());
});

it("reports an error saving automatic deployments without refreshing", async () => {
  state.project = project;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (_, options) =>
    options?.method === "PATCH"
      ? Response.json({ error: "Settings could not be saved" }, { status: 409 })
      : Response.json({}),
  );
  renderSource();
  fireEvent.click(
    screen.getByRole("button", { name: "Save automatic deployments" }),
  );
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "Settings could not be saved",
  );
  expect(state.refresh).not.toHaveBeenCalled();
});

it("compares saved and draft push rules without saving", async () => {
  state.project = {
    ...project,
    branch: "main",
    auto_deploy: true,
    webhook_filters: { include_paths: ["src/**"] },
  };
  const production = {
    eligible: false,
    summary: "Branch mismatch",
    detail: 'Production tracks "main", not "feature/docs".',
  };
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async (path) =>
      path === "/api/projects/project-1/source/push-preview"
        ? Response.json({
            saved: {
              filter: {
                allowed: false,
                summary: "Skipped by path filters",
                detail: "No changed files matched src/**.",
              },
              production,
              other_targets: [],
            },
            draft: {
              filter: {
                allowed: true,
                summary: "Matched deploy filters",
                detail: "A changed path matched.",
              },
              production,
              other_targets: [],
            },
            comparison: { summary: "Filters: skipped → matched" },
          })
        : Response.json({}),
    );
  renderSource();
  fireEvent.change(screen.getByLabelText("Include paths"), {
    target: { value: "  docs/** " },
  });
  fireEvent.click(screen.getByText("Test push rules"));
  expect(screen.getByLabelText("Push branch")).toHaveValue("main");
  fireEvent.change(screen.getByLabelText("Push branch"), {
    target: { value: "feature/docs" },
  });
  fireEvent.change(screen.getByLabelText("Changed paths (one per line)"), {
    target: { value: "  docs/guide.md \n\n" },
  });
  fireEvent.change(screen.getByLabelText("Commit message"), {
    target: { value: "Update guide" },
  });
  fireEvent.click(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Preview push" }));
  expect(await screen.findByText("Filters: skipped → matched")).toBeVisible();
  expect(fetch).toHaveBeenCalledWith(
    "/api/projects/project-1/source/push-preview",
    expect.objectContaining({
      method: "POST",
      body: JSON.stringify({
        branch: "feature/docs",
        changed_paths: ["docs/guide.md"],
        commit_message: "Update guide",
        draft: {
          auto_deploy: false,
          webhook_filters: {
            branches: [],
            include_paths: ["docs/**"],
            exclude_paths: [],
            skip_markers: ["[skip ci]", "[ci skip]"],
          },
        },
      }),
    }),
  );
  expect(
    fetch.mock.calls.some(([, options]) => options?.method === "PATCH"),
  ).toBe(false);
  expect(state.refresh).not.toHaveBeenCalled();
  const saved = within(screen.getByRole("article", { name: "Saved rules" }));
  const draft = within(screen.getByRole("article", { name: "Unsaved draft" }));
  expect(saved.getByText("No changed files matched src/**.")).toBeVisible();
  expect(saved.getAllByText("Skipped")).toHaveLength(2);
  expect(draft.getByText("Matched")).toBeVisible();
  expect(draft.getByText("Skipped")).toBeVisible();
  expect(draft.getByText(production.detail)).toBeVisible();

  fireEvent.change(screen.getByLabelText("Include paths"), {
    target: { value: "src/**" },
  });
  expect(
    screen.queryByRole("article", { name: "Unsaved draft" }),
  ).not.toBeInTheDocument();
  expect(
    screen.getByText("Inputs changed. Run the preview again."),
  ).toBeVisible();
});

it("allows a read-only viewer to test an empty push and surfaces preview failures", async () => {
  state.project = { ...project, branch: "main" };
  state.editable = false;
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async (path) =>
      path === "/api/projects/project-1/source/push-preview"
        ? Response.json(
            { error: "Could not evaluate this push" },
            { status: 500 },
          )
        : Response.json({}),
    );
  renderSource();
  fireEvent.click(screen.getByText("Test push rules"));
  fireEvent.click(screen.getByRole("button", { name: "Preview push" }));
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "Could not evaluate this push",
  );
  expect(fetch).toHaveBeenCalledWith(
    "/api/projects/project-1/source/push-preview",
    expect.objectContaining({
      method: "POST",
      body: JSON.stringify({
        branch: "main",
        changed_paths: [],
        commit_message: "",
        draft: {},
      }),
    }),
  );
  expect(
    screen.queryByRole("article", { name: "Saved rules" }),
  ).not.toBeInTheDocument();
});

it("shows automatic deployment settings read-only without project settings permission", () => {
  state.project = { ...project, auto_deploy: true };
  state.editable = false;
  renderSource();
  expect(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  ).toBeChecked();
  expect(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  ).toBeDisabled();
  expect(screen.getByLabelText("Branches")).toBeDisabled();
  expect(
    screen.getByRole("button", { name: "Save automatic deployments" }),
  ).toBeDisabled();
  expect(screen.getByRole("button", { name: "Save source" })).toBeEnabled();
});

it("lets settings editors save filters without permission to change auto-deploy", async () => {
  state.project = { ...project, auto_deploy: true };
  state.canManageEnvironments = false;
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => Response.json({}));
  renderSource();
  expect(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  ).toBeDisabled();
  fireEvent.change(screen.getByLabelText("Branches"), {
    target: { value: "main" },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Save automatic deployments" }),
  );
  await waitFor(() =>
    expect(fetch).toHaveBeenCalledWith(
      "/api/projects/project-1",
      expect.objectContaining({
        method: "PATCH",
        body: JSON.stringify({
          webhook_filters: {
            branches: ["main"],
            include_paths: [],
            exclude_paths: [],
            skip_markers: ["[skip ci]", "[ci skip]"],
          },
        }),
      }),
    ),
  );
});

it("hides manual webhook controls for a GitHub App source even if it has a secret", () => {
  state.project = {
    ...project,
    github: {
      integration_id: "integration-1",
      repository_id: 2,
      repository: "org/example",
    },
  };
  renderSource();

  expect(
    screen.getByText(/delivers signed events automatically/),
  ).toBeVisible();
  expect(screen.queryByLabelText("Payload URL")).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Webhook secret")).not.toBeInTheDocument();
  expect(
    screen.getByRole("checkbox", { name: "Auto-deploy on push" }),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Show secret" }),
  ).not.toBeInTheDocument();
});

it("previews applied fields, dashboard overrides, and unsupported features", async () => {
  state.project = { ...project, source_archive: "site.zip" };
  const fetch = vi.spyOn(globalThis, "fetch").mockResolvedValue(
    Response.json([
      {
        root_dir: "frontend",
        configs: [
          {
            file: "vercel.json",
            platform: "Vercel",
            fields: [
              {
                name: "outputDirectory",
                target: "deploy.artifact",
                source: "external",
                value: "dist",
              },
              {
                name: "outputDirectory",
                target: "deploy.static",
                source: "startship.yaml",
                value: false,
              },
              {
                name: "buildCommand",
                target: "build.build_command",
                source: "manual",
                value: "npm run release",
              },
            ],
            warnings: ["Unsupported field: functions"],
          },
        ],
      },
    ]),
  );
  renderSource();
  await userEvent.click(screen.getByRole("button", { name: "Check source" }));
  expect(await screen.findByText("frontend/vercel.json")).toBeVisible();
  expect(screen.getByText("Applied")).toBeVisible();
  expect(screen.getByText("dist")).toBeVisible();
  const artifactTarget = screen.getByText("deploy.artifact");
  const staticTarget = screen.getByText("deploy.static");
  expect(artifactTarget).toBeVisible();
  expect(staticTarget).toBeVisible();
  expect(artifactTarget.closest("dt")).toHaveTextContent("outputDirectory");
  expect(staticTarget.closest("dt")).toHaveTextContent("outputDirectory");
  expect(
    within(screen.getByText("false").closest("div")!).getByText(
      "deploy.static",
    ),
  ).toBeVisible();
  expect(screen.getByText("Dashboard override")).toBeVisible();
  expect(screen.getByText("npm run release")).toBeVisible();
  expect(screen.getByText("Unsupported field: functions")).toBeVisible();
  expect(fetch).toHaveBeenCalledWith(
    "/api/projects/project-1/source/external-config",
    expect.anything(),
  );
});

it("switches among ZIP, Git, and GitHub without mixing source fields", () => {
  state.project = { ...project, source_archive: "site.zip" };
  renderSource();
  expect(screen.getByRole("radio", { name: "ZIP file" })).toBeChecked();
  expect(screen.getByLabelText("Replace ZIP file")).toBeVisible();
  expect(screen.getByText(/Deploy ZIP updates/)).toBeVisible();
  expect(
    screen.queryByRole("heading", { name: "Deployments" }),
  ).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Payload URL")).not.toBeInTheDocument();
  expect(
    screen.queryByRole("checkbox", { name: "Auto-deploy on push" }),
  ).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("radio", { name: "Git" }));
  expect(screen.getByLabelText("Repository URL")).toBeVisible();
  expect(screen.queryByLabelText("Replace ZIP file")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("radio", { name: "GitHub" }));
  expect(screen.getByRole("link", { name: "Connect GitHub" })).toHaveAttribute(
    "href",
    "/workspace/workspace-1/integrations",
  );
  expect(screen.queryByLabelText("Repository URL")).not.toBeInTheDocument();
});

it("chooses and replaces a ZIP with the custom dropzone", async () => {
  state.project = { ...project, source_archive: "site.zip" };
  const { container } = renderSource();
  const zone = screen.getByRole("button", { name: "Replace ZIP file" });
  const input = container.querySelector<HTMLInputElement>(
    "input[name=archive]",
  )!;
  const click = vi.spyOn(input, "click");
  fireEvent.click(zone);
  expect(click).toHaveBeenCalledOnce();
  const picked = new File(["test"], "replacement.zip");
  await userEvent.upload(input, picked);
  expect(screen.getByText("replacement.zip")).toBeVisible();
  expect(screen.getByText("4 B")).toBeVisible();

  fireEvent.drop(zone, {
    dataTransfer: { files: [new File(["bad"], "site.txt")] },
  });
  expect(
    screen.getByText("Choose a ZIP file no larger than 512 MiB."),
  ).toBeVisible();
  expect(screen.getByText("replacement.zip")).toBeVisible();

  click.mockRestore();
});

it("forwards a dropped ZIP to the file input for upload", () => {
  state.project = { ...project, source_archive: "site.zip" };
  const { container } = renderSource();
  const zone = screen.getByRole("button", { name: "Replace ZIP file" });
  const input = container.querySelector<HTMLInputElement>(
    "input[name=archive]",
  )!;
  const setFiles = vi.spyOn(input, "files", "set").mockImplementation(() => {});
  const files = [new File(["archive"], "dropped.zip")];
  fireEvent.drop(zone, { dataTransfer: { files } });
  expect(screen.getByText("dropped.zip")).toBeVisible();
  expect(screen.getByText("7 B")).toBeVisible();
  expect(setFiles).toHaveBeenCalledWith(files);
  setFiles.mockRestore();
});

it("opens GitHub setup without unmounting a project creation draft", () => {
  const client = new QueryClient();
  client.setQueryData(["workspaces/workspace-1/integrations"], {
    integrations: [],
    can_manage: true,
    configured: true,
  });
  render(
    <QueryClientProvider client={client}>
      <SourceFields workspaceId="workspace-1" preserveDraft />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("radio", { name: "GitHub" }));
  const connect = screen.getByRole("link", { name: "Connect GitHub" });
  expect(connect).toHaveAttribute(
    "href",
    "/#/workspace/workspace-1/integrations",
  );
  expect(connect).toHaveAttribute("target", "_blank");
});

it("lists available repositories from active workspace integrations", async () => {
  const client = new QueryClient();
  client.setQueryData(["workspaces/workspace-1/integrations"], {
    integrations: [
      { id: "i1", account_login: "my-org", status: "active" },
      { id: "i2", account_login: "gone", status: "revoked" },
    ],
    can_manage: false,
    configured: true,
  });
  client.setQueryData(["workspaces/workspace-1/integrations/i1"], {
    repositories: [
      {
        integration_id: "i1",
        repository_id: 30,
        full_name: "my-org/api",
        default_branch: "trunk",
        private: true,
        available: true,
      },
      {
        integration_id: "i1",
        repository_id: 31,
        full_name: "my-org/lost",
        default_branch: "main",
        private: false,
        available: false,
      },
    ],
  });
  const { container } = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <SourceFields workspaceId="workspace-1" />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("radio", { name: "GitHub" }));
  expect(screen.getByText("1 GitHub integration")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "GitHub repository" }));
  expect(screen.queryByText("my-org/lost")).not.toBeInTheDocument();
  fireEvent.click(screen.getByText("my-org/api"));
  expect(
    container.querySelector<HTMLInputElement>("input[name=github_repository]")!
      .value,
  ).toBe(JSON.stringify(["i1", 30, "my-org/api"]));
  expect(screen.getByLabelText("Branch")).toHaveValue("trunk");
});

it("explains a branch mismatch skip for the latest GitHub push", () => {
  state.project = project;
  const client = new QueryClient();
  client.setQueryData(["workspaces/workspace-1/integrations"], {
    integrations: [],
    can_manage: true,
    configured: true,
  });
  client.setQueryData(["projects/project-1/source"], {
    kind: "git",
    git_url: "https://github.com/org/example.git",
    branch: "main",
    can_manage: true,
    push_status: {
      evidence: "recorded",
      delivery_channel: "webhook",
      latest: {
        received_at: 1734400000,
        source: "webhook",
        delivery_id: "del-1",
        ref: "refs/heads/feature/login",
        branch: "feature/login",
        commit_sha: "1111111222222233333333444444445555555566",
        outcome: "skipped",
        reason_code: "branch_mismatch",
        summary: "Push arrived, skipped deployment",
        detail:
          'Pushed branch "feature/login" did not match project branch "main" or any auto-deploy environment.',
      },
    },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <SourceView />
      </MemoryRouter>
    </QueryClientProvider>,
  );

  expect(screen.getByText("Latest GitHub push")).toBeVisible();
  expect(screen.getByText("Skipped")).toBeVisible();
  expect(screen.getByText("Push arrived, skipped deployment")).toBeVisible();
  expect(screen.getByText(/did not match project branch "main"/)).toBeVisible();
  expect(screen.getByText("feature/login")).toBeVisible();
  expect(screen.getByText("1111111")).toBeVisible();
});

it("shows queued deploy, missing evidence, pending delivery, and failed delivery states", () => {
  state.project = project;
  const renderWithStatus = (pushStatus: Record<string, unknown>) => {
    const client = new QueryClient();
    client.setQueryData(["workspaces/workspace-1/integrations"], {
      integrations: [],
      can_manage: true,
      configured: true,
    });
    client.setQueryData(["projects/project-1/source"], {
      kind: "git",
      git_url: "https://github.com/org/example.git",
      branch: "main",
      can_manage: true,
      push_status: pushStatus,
    });
    return render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/project/project-1/source"]}>
          <SourceView />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  };

  const first = renderWithStatus({
    evidence: "recorded",
    delivery_channel: "webhook",
    latest: {
      received_at: 1734400000,
      source: "webhook",
      ref: "refs/heads/main",
      branch: "main",
      commit_sha: "4444444555555566666666777777778888888899",
      outcome: "queued",
      reason_code: "queued",
      summary: "Push arrived and queued a deployment",
      detail: "Queued deployment for production.",
      deployment_id: "dep-1",
      deployments_count: 1,
    },
  });
  expect(screen.getByText("Queued")).toBeVisible();
  expect(
    screen.getByRole("link", { name: "View deployments" }),
  ).toHaveAttribute("href", "/project/project-1/deployments");
  first.unmount();

  const second = renderWithStatus({
    evidence: "none",
    delivery_channel: "webhook",
    missing_reason: "no_recorded_push",
    missing_detail: "No signed GitHub push has been recorded yet.",
  });
  expect(screen.getByText("No evidence")).toBeVisible();
  expect(
    screen.getByText("No signed GitHub push has been recorded yet."),
  ).toBeVisible();
  second.unmount();

  const third = renderWithStatus({
    evidence: "pending_delivery",
    delivery_channel: "github_app",
    pending_delivery: {
      delivery_id: "gh-1",
      state: "queued",
      received_at: 1734400000,
      attempts: 0,
    },
  });
  expect(screen.getByText("Pending")).toBeVisible();
  expect(
    screen.getByText(/waiting for Startship to evaluate deployment rules/i),
  ).toBeVisible();
  third.unmount();

  const fourth = renderWithStatus({
    evidence: "failed_delivery",
    delivery_channel: "github_app",
    pending_delivery: {
      delivery_id: "gh-2",
      state: "failed",
      received_at: 1734400000,
      attempts: 3,
    },
  });
  expect(screen.getByText("Failed")).toBeVisible();
  expect(screen.getByText(/after 3 attempts/i)).toBeVisible();
  fourth.unmount();
});
