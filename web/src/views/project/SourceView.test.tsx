import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { SourceFields } from "../../components/SourceFields";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Project } from "../../services/types";
import { SourceView } from "./SourceView";

const state = vi.hoisted(() => ({
  project: {} as Project,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({ project: state.project }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => true }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({}),
}));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

beforeEach(() => {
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
