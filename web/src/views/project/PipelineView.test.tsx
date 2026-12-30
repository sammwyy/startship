import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type {
  PipelineTemplate,
  Project,
  ProjectStrategy,
} from "../../services/types";
import { PipelineView } from "./PipelineView";

const state = vi.hoisted(() => ({
  editable: true,
  refresh: vi.fn(),
  notify: vi.fn(),
  request: vi.fn(),
  strategy: undefined as ProjectStrategy | undefined,
  unavailable: {} as Record<string, string>,
  project: {
    id: "p1",
    name: "Storefront",
    workspace_id: "w1",
    build_type: "auto",
  } as Project,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({ ...state, containers: [], releases: [], routes: [] }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => state.editable }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: state.notify }),
}));
vi.mock("../../services/api", () => ({ request: state.request }));
const templates: PipelineTemplate[] = [
  {
    id: "vite",
    name: "Vite",
    icon: "vite",
    category: "Frontend",
    description: "Vite SPA built with Node and served as static files",
    pipeline: {
      build: { image: "node:22-alpine", commands: ["npm ci", "npm run build"] },
      test: { expect_exit_code: 0 },
      deploy: { static: true, artifact: "dist", port: 3000 },
    },
  },
  {
    id: "go",
    name: "Go",
    icon: "go",
    category: "Backend",
    description: "Compile a Go binary",
    pipeline: {
      build: { image: "golang:1.26" },
      test: { expect_exit_code: 0 },
      deploy: { port: 8080 },
    },
  },
];
const staticDeploy = {
  static: true,
  artifact: "dist",
  image: "",
  command: "",
  port: 0,
  health_path: "",
  expect_status: 0,
};
function show(entry = "/") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  client.setQueryData(["system/version"], {
    version: "dev",
    commit: "",
    unavailable_engines: state.unavailable,
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[entry]}>
        <PipelineView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}
describe("project pipeline", () => {
  it.each([false, true])(
    "disables unavailable engines (already selected: %s)",
    async (selected) => {
      const reason =
        "Buildpacks needs a linux/amd64 server; this one is linux/arm64. Use Dockerfile or Nixpacks.";
      state.unavailable = { buildpacks: reason };
      if (selected)
        state.project.pipeline = {
          build: { engine: "buildpacks" },
          test: { expect_exit_code: 0 },
          deploy: {},
        };
      show();
      const option = await screen.findByRole("radio", { name: "Buildpacks" });
      await waitFor(() => expect(option).toBeDisabled());
      expect(option).toHaveAccessibleDescription(reason);
      expect(screen.getAllByText(reason)).toHaveLength(1);
      expect(screen.getByText(reason)).toHaveClass("danger");
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      expect(
        screen.queryByText("Paketo app detection."),
      ).not.toBeInTheDocument();
      if (selected) expect(option).toBeChecked();
      else expect(option).not.toBeChecked();
      expect(screen.getByRole("radio", { name: "Nixpacks" })).toBeEnabled();
      if (selected) {
        fireEvent.click(screen.getByRole("radio", { name: "Nixpacks" }));
        expect(screen.getByRole("radio", { name: "Nixpacks" })).toBeChecked();
        expect(screen.getAllByText(reason)).toHaveLength(1);
      }
    },
  );
  it.each(["nixpacks", "buildpacks"] as const)(
    "selects %s without changing the strategy or test/deploy settings",
    async (engine) => {
      state.project.build_type = "go";
      show();
      fireEvent.click(
        await screen.findByRole("radio", {
          name: engine === "nixpacks" ? "Nixpacks" : "Buildpacks",
        }),
      );
      expect(screen.queryByLabelText("Build image")).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Build commands")).not.toBeInTheDocument();
      expect(screen.getByRole("tab", { name: /1 Build/ })).toHaveTextContent(
        "Modified",
      );
      for (const name of [/2 Test/, /3 Deploy/, /4 Health check/]) {
        expect(screen.getByRole("tab", { name })).not.toHaveTextContent(
          "Modified",
        );
      }
      fireEvent.click(screen.getByRole("tab", { name: /2 Test/ }));
      fireEvent.change(screen.getByLabelText("Test commands"), {
        target: { value: "echo engine-test" },
      });
      expect(screen.getByRole("tab", { name: /2 Test/ })).toHaveTextContent(
        "Modified",
      );
      fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
      await waitFor(() =>
        expect(state.request).toHaveBeenCalledWith(
          "projects/p1",
          expect.objectContaining({
            build_type: "go",
            pipeline: expect.objectContaining({
              build: expect.objectContaining({ engine }),
              test: expect.objectContaining({ commands: ["echo engine-test"] }),
              deploy: expect.objectContaining({ port: 8080 }),
            }),
          }),
          "PATCH",
        ),
      );
      fireEvent.click(screen.getByRole("tab", { name: /1 Build/ }));
      fireEvent.click(screen.getByRole("radio", { name: "Dockerfile" }));
      expect(screen.getByLabelText("Build image")).toHaveValue("golang:1.26");
      expect(
        screen.getByRole("tab", { name: /1 Build/ }),
      ).not.toHaveTextContent("Modified");
    },
  );
  it("keeps Auto as the strategy when changing engines and preserves a saved engine", async () => {
    state.project.pipeline = {
      build: { engine: "nixpacks" },
      test: { expect_exit_code: 0 },
      deploy: { port: 0 },
    };
    show();
    expect(
      await screen.findByRole("radio", { name: "Nixpacks" }),
    ).toBeChecked();
    fireEvent.click(screen.getByRole("radio", { name: "Buildpacks" }));
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          build_type: "auto",
          pipeline: expect.objectContaining({
            build: { engine: "buildpacks" },
          }),
        }),
        "PATCH",
      ),
    );
  });
  it("shows an accessible engine group with descriptions and read-only options", async () => {
    state.editable = false;
    show();
    const group = await screen.findByRole("group", { name: "Engine" });
    expect(within(group).getAllByRole("radio")).toHaveLength(3);
    expect(
      group.querySelector(".template-icon-neutral .lucide-box"),
    ).toBeInTheDocument();
    expect(
      within(group).getByRole("radio", { name: "Dockerfile" }),
    ).toBeChecked();
    for (const radio of within(group).getAllByRole("radio")) {
      expect(radio).toBeDisabled();
      expect(radio).toHaveAccessibleDescription();
    }
  });
  beforeEach(() => {
    vi.clearAllMocks();
    state.editable = true;
    state.strategy = undefined;
    state.unavailable = {};
    state.project = {
      id: "p1",
      name: "Storefront",
      workspace_id: "w1",
      build_type: "auto",
    };
    HTMLDialogElement.prototype.showModal = function () {
      this.setAttribute("open", "");
    };
    HTMLDialogElement.prototype.close = function () {
      this.removeAttribute("open");
    };
    state.request.mockImplementation(async (path: string) =>
      path === "pipeline/templates" ? templates : undefined,
    );
  });
  it("shows automatic build/runtime notes but keeps tests and overrides editable", async () => {
    show();
    expect(
      await screen.findAllByText("Detected per container on each deployment"),
    ).toHaveLength(2);
    expect(screen.queryByLabelText("Build image")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Test image")).toBeEnabled();
    expect(screen.getByLabelText("Port override")).toHaveValue(null);
    expect(state.request).not.toHaveBeenCalledWith(
      "detect",
      expect.anything(),
      expect.anything(),
    );
  });
  it("uses shared spacing for the strategy forms, stage panel, and save action", async () => {
    state.strategy = { kind: "standard", version: 1, config: {} };
    show();
    const deployment = screen
      .getByRole("heading", { name: "Deployment strategy" })
      .closest(".panel");
    const strategy = (
      await screen.findByRole("heading", { name: "Strategy" })
    ).closest<HTMLElement>(".panel");
    const stages = screen.getByRole("tablist", { name: "Pipeline stages" });
    const editor = deployment?.nextElementSibling;
    expect(deployment?.parentElement).toHaveClass("settings-stack");
    expect(editor).toContainElement(strategy);
    expect(strategy?.parentElement).toHaveClass("settings-stack");
    expect(strategy?.nextElementSibling).toBe(stages.closest(".panel"));
    expect(stages.parentElement).toHaveClass("panel-tab-header");
    const save = screen.getByRole("button", { name: "Save strategy" });
    const fields = save.closest("fieldset");
    expect(fields).toHaveClass("form-fields-inline-actions");
    expect(fields).toContainElement(
      within(deployment as HTMLElement).getByRole("button", {
        name: "Strategy",
      }),
    );
  });
  it("shows the Compose validation file, service, and key", async () => {
    const diagnostic =
      'Compose file "compose.invalid.yaml": service web: "ports" is not supported by Startship';
    state.strategy = {
      kind: "compose",
      version: 1,
      config: { file: "compose.invalid.yaml" },
    };
    state.request.mockImplementation(async (path: string) => {
      if (path === "projects/p1/strategy/compose/validate")
        throw new Error(diagnostic);
      return path === "pipeline/templates" ? templates : undefined;
    });
    show();
    fireEvent.click(
      await screen.findByRole("button", { name: "Validate Compose" }),
    );
    expect(await screen.findByText(diagnostic)).toBeInTheDocument();
  });
  it("fills stages from a template and saves only pipeline configuration", async () => {
    show();
    fireEvent.click(
      await screen.findByRole("button", { name: "Change template" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Use Vite" }));
    expect(screen.getByLabelText("Build image")).toHaveValue("node:22-alpine");
    expect(screen.getByLabelText("Working directory")).toHaveValue("/app");
    expect(screen.getByLabelText("Working directory")).toHaveAttribute(
      "readonly",
    );
    expect(
      screen.queryByRole("heading", { name: "Build" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryAllByLabelText("Differs from template defaults"),
    ).toHaveLength(0);
    fireEvent.change(screen.getByLabelText("Build image"), {
      target: { value: "node:24-alpine" },
    });
    expect(
      within(screen.getByRole("tab", { name: /1 Build/ })).getByLabelText(
        "Differs from template defaults",
      ),
    ).toHaveAttribute("title", "Differs from template defaults");
    expect(
      screen.getAllByLabelText("Differs from template defaults"),
    ).toHaveLength(1);
    expect(
      screen.getByLabelText("Differs from template defaults"),
    ).toHaveTextContent("Modified");
    fireEvent.change(screen.getByLabelText("Build image"), {
      target: { value: "node:22-alpine" },
    });
    expect(
      screen.queryAllByLabelText("Differs from template defaults"),
    ).toHaveLength(0);
    expect(screen.getByLabelText("Build commands")).toHaveValue(
      "npm ci\nnpm run build",
    );
    expect(screen.getByLabelText("Artifact path")).toHaveValue("dist");
    expect(
      screen.getByLabelText("Serve artifact as static files"),
    ).toBeChecked();
    fireEvent.change(screen.getByLabelText("Output contains"), {
      target: { value: "passed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        {
          build_type: "vite",
          pipeline: {
            ...templates[0].pipeline,
            deploy: staticDeploy,
            test: { expect_exit_code: 0, expect_output: "passed" },
          },
        },
        "PATCH",
      ),
    );
    expect(state.refresh).toHaveBeenCalled();
    await waitFor(() => expect(state.notify).toHaveBeenCalled());
  });
  it("disables static runtime settings and clears them on save", async () => {
    state.project.build_type = "vite";
    state.project.pipeline = {
      ...templates[0].pipeline,
      deploy: {
        static: true,
        artifact: "dist",
        image: "node:22-alpine",
        command: "npm start",
        port: 3000,
        health_path: "/health",
        expect_status: 201,
      },
    };
    show();
    fireEvent.click(await screen.findByRole("tab", { name: /3 Deploy/ }));
    expect(
      await screen.findByText("Served directly by Startship"),
    ).toBeVisible();
    for (const label of [
      "Runtime image",
      "Start command",
      "HTTP port",
      "Health check path",
      "HTTP status",
    ]) {
      expect(screen.getByLabelText(label)).toBeDisabled();
    }
    expect(screen.getByLabelText("Artifact path")).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        {
          build_type: "vite",
          pipeline: {
            ...templates[0].pipeline,
            test: { expect_exit_code: 0, expect_output: "" },
            deploy: staticDeploy,
          },
        },
        "PATCH",
      ),
    );
    fireEvent.click(screen.getByLabelText("Serve artifact as static files"));
    expect(
      screen.queryByText("Served directly by Startship"),
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText("HTTP port")).toBeEnabled();
    expect(screen.getByLabelText("Start command")).toHaveValue("npm start");
  });
  it("keeps unsaved edits across tabs and supports keyboard navigation", async () => {
    state.project.build_type = "go";
    show("/?tab=health");
    const health = await screen.findByRole("tab", { name: /4 Health check/ });
    expect(health).toHaveAttribute("aria-selected", "true");
    expect(screen.getByText(/TCP connection on port/)).toBeVisible();
    fireEvent.change(screen.getByLabelText("Health check path"), {
      target: { value: "/ready" },
    });
    fireEvent.change(screen.getByLabelText("Readiness timeout (seconds)"), {
      target: { value: "90" },
    });
    expect(
      screen.getByText("HTTP GET /ready — expect 200 or an HTTPS redirect"),
    ).toBeVisible();
    fireEvent.keyDown(health, { key: "ArrowRight" });
    expect(screen.getByRole("tab", { name: /1 Build/ })).toHaveFocus();
    expect(screen.getByRole("tabpanel", { name: /1 Build/ })).toBeVisible();
    fireEvent.keyDown(document.activeElement!, { key: "End" });
    expect(screen.getByLabelText("Health check path")).toHaveValue("/ready");
    expect(screen.getByLabelText("Readiness timeout (seconds)")).toHaveValue(
      90,
    );
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          pipeline: expect.objectContaining({
            deploy: expect.objectContaining({
              health_path: "/ready",
              health_timeout: 90,
            }),
          }),
        }),
        "PATCH",
      ),
    );
  });
  it.each([601, -1])(
    "opens the tab holding an invalid field when saving (timeout %s)",
    async (value) => {
      state.project.build_type = "go";
      show("/?tab=health");
      const timeout = await screen.findByLabelText(
        "Readiness timeout (seconds)",
      );
      const reportValidity = vi.spyOn(
        timeout as HTMLInputElement,
        "reportValidity",
      );
      fireEvent.change(timeout, { target: { value: String(value) } });
      fireEvent.click(screen.getByRole("tab", { name: /2 Test/ }));
      fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
      await waitFor(() =>
        expect(
          screen.getByRole("tab", { name: /4 Health check/ }),
        ).toHaveAttribute("aria-selected", "true"),
      );
      expect(timeout).toBeVisible();
      expect(timeout).toHaveFocus();
      expect(reportValidity).toHaveBeenCalledTimes(1);
      expect(state.request).not.toHaveBeenCalledWith(
        "projects/p1",
        expect.anything(),
        "PATCH",
      );
      fireEvent.change(timeout, { target: { value: "90" } });
      fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
      await waitFor(() =>
        expect(state.request).toHaveBeenCalledWith(
          "projects/p1",
          expect.objectContaining({
            pipeline: expect.objectContaining({
              deploy: expect.objectContaining({ health_timeout: 90 }),
            }),
          }),
          "PATCH",
        ),
      );
    },
  );

  it("reports only the first invalid field across tabs", async () => {
    state.project.build_type = "go";
    show("/?tab=deploy");
    const port = await screen.findByLabelText("HTTP port");
    fireEvent.change(port, { target: { value: "65536" } });
    fireEvent.click(screen.getByRole("tab", { name: /4 Health check/ }));
    const timeout = screen.getByLabelText("Readiness timeout (seconds)");
    fireEvent.change(timeout, { target: { value: "601" } });
    const reportPort = vi.spyOn(port as HTMLInputElement, "reportValidity");
    const reportTimeout = vi.spyOn(
      timeout as HTMLInputElement,
      "reportValidity",
    );
    fireEvent.click(screen.getByRole("tab", { name: /2 Test/ }));
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() => expect(port).toHaveFocus());
    expect(screen.getByRole("tab", { name: /3 Deploy/ })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(reportPort).toHaveBeenCalledTimes(1);
    expect(reportTimeout).not.toHaveBeenCalled();
    expect(state.request).not.toHaveBeenCalledWith(
      "projects/p1",
      expect.anything(),
      "PATCH",
    );
  });

  it("keeps the current tab when its invalid field precedes a hidden invalid field", async () => {
    state.project.build_type = "go";
    show("/?tab=health");
    fireEvent.change(
      await screen.findByLabelText("Readiness timeout (seconds)"),
      { target: { value: "601" } },
    );
    fireEvent.click(screen.getByRole("tab", { name: /3 Deploy/ }));
    fireEvent.change(screen.getByLabelText("HTTP port"), {
      target: { value: "65536" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    expect(screen.getByRole("tab", { name: /3 Deploy/ })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(state.request).not.toHaveBeenCalledWith(
      "projects/p1",
      expect.anything(),
      "PATCH",
    );
  });

  it.each(["", "0", "600"])(
    "saves a valid timeout %j from another tab",
    async (value) => {
      state.project.build_type = "go";
      show("/?tab=health");
      const timeout = await screen.findByLabelText(
        "Readiness timeout (seconds)",
      );
      fireEvent.change(timeout, { target: { value: "90" } });
      fireEvent.change(timeout, { target: { value } });
      fireEvent.click(screen.getByRole("tab", { name: /2 Test/ }));
      fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
      await waitFor(() =>
        expect(state.request).toHaveBeenCalledWith(
          "projects/p1",
          expect.objectContaining({
            pipeline: expect.objectContaining({
              deploy: expect.objectContaining({
                health_timeout: Number(value),
              }),
            }),
          }),
          "PATCH",
        ),
      );
    },
  );

  it("saves disabled readiness checks without clearing the health path", async () => {
    state.project.build_type = "go";
    show("/?tab=health");
    const path = await screen.findByLabelText("Health check path");
    fireEvent.change(path, { target: { value: "/ready" } });
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Check readiness on deployment and wake",
      }),
    );
    expect(path).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          pipeline: expect.objectContaining({
            deploy: expect.objectContaining({
              health_disabled: true,
              health_path: "/ready",
            }),
          }),
        }),
        "PATCH",
      ),
    );
  });

  it("filters templates by search and category", async () => {
    show();
    fireEvent.click(
      await screen.findByRole("button", { name: "Change template" }),
    );
    const modal = screen.getByRole("dialog");
    fireEvent.change(
      within(modal).getByRole("textbox", { name: "Search templates" }),
      { target: { value: "vite" } },
    );
    expect(
      within(modal).getByRole("button", { name: "Use Vite" }),
    ).toBeVisible();
    expect(
      within(modal).queryByRole("button", { name: "Use Go" }),
    ).not.toBeInTheDocument();
    fireEvent.click(within(modal).getByRole("button", { name: "Backend" }));
    expect(
      within(modal).getByText("No templates match your search."),
    ).toBeVisible();
    fireEvent.click(
      within(modal).getByRole("button", { name: "Close templates" }),
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
  it("shows a template port hint and saves a cleared port as automatic", async () => {
    state.project.build_type = "go";
    state.project.pipeline = {
      ...templates[1].pipeline,
      deploy: { port: 0 },
    };
    show();
    const port = await screen.findByLabelText("HTTP port");
    expect(port).toHaveValue(null);
    expect(port).toHaveAttribute("placeholder", "8080");
    fireEvent.change(port, { target: { value: "9000" } });
    fireEvent.change(port, { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          pipeline: expect.objectContaining({ deploy: { port: 0 } }),
        }),
        "PATCH",
      ),
    );
  });
  it("clears a saved output expectation when switching templates", async () => {
    state.project.build_type = "vite";
    state.project.pipeline = {
      ...templates[0].pipeline,
      test: { expect_exit_code: 0, expect_output: "pipeline-actual" },
    };
    show();
    fireEvent.click(
      await screen.findByRole("button", { name: "Change template" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Use Auto-detect" }));
    expect(screen.getByLabelText("Output contains")).toHaveValue("");
    fireEvent.click(screen.getByRole("button", { name: "Save pipeline" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          build_type: "auto",
          pipeline: expect.objectContaining({
            test: expect.objectContaining({ expect_output: "" }),
          }),
        }),
        "PATCH",
      ),
    );
  });
  it("detects on click and prefers the resolved pipeline", async () => {
    state.request.mockImplementation(async (path: string) =>
      path === "pipeline/templates"
        ? templates
        : path === "detect"
          ? [
              {
                root_dir: ".",
                template: "vite",
                pipeline: {
                  ...templates[0].pipeline,
                  build: {
                    image: "node:20-alpine",
                    commands: ["pnpm install", "pnpm run build"],
                  },
                },
              },
            ]
          : undefined,
    );
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Detect" }));
    fireEvent.click(await screen.findByRole("button", { name: "Apply Vite" }));
    expect(screen.getByLabelText("Build image")).toHaveValue("node:20-alpine");
    fireEvent.click(screen.getByRole("button", { name: "Change template" }));
    expect(
      within(screen.getByRole("dialog")).getByText("Detected"),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Use Vite" }));
    expect(screen.getByLabelText("Build commands")).toHaveValue(
      "pnpm install\npnpm run build",
    );
    expect(
      screen.queryAllByLabelText("Differs from template defaults"),
    ).toHaveLength(0);
  });
  it.each([
    [
      { static: true, artifact: "generated-static", port: 3000 },
      "Static files · generated-static",
    ],
    [{ command: "node build/index.js", port: 3000 }, "Node server · Port 3000"],
  ])("shows the detected SvelteKit runtime: %s", async (deploy, label) => {
    const sveltekit = {
      ...templates[0],
      id: "sveltekit",
      name: "SvelteKit",
      icon: "svelte",
    };
    state.request.mockImplementation(async (path: string) =>
      path === "pipeline/templates"
        ? [sveltekit]
        : [
            {
              root_dir: ".",
              template: sveltekit.id,
              pipeline: { ...sveltekit.pipeline, deploy },
            },
          ],
    );
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Detect" }));
    expect(await screen.findByText(label)).toBeVisible();
    expect(screen.getByText("SvelteKit")).toBeVisible();
  });
  it.each(["vite", "go", "auto"])(
    "marks a detected template in use only when the saved strategy is %s",
    async (strategy) => {
      state.project.build_type = strategy;
      state.request.mockImplementation(async (path: string) =>
        path === "pipeline/templates"
          ? templates
          : [
              {
                root_dir: ".",
                template: "vite",
                pipeline: templates[0].pipeline,
              },
            ],
      );
      show();
      fireEvent.click(await screen.findByRole("button", { name: "Detect" }));
      await screen.findByText("Repository root");
      if (strategy === "vite") {
        expect(screen.getByText("In use")).toBeVisible();
        expect(
          screen.queryByRole("button", { name: "Apply Vite" }),
        ).not.toBeInTheDocument();
      } else {
        expect(screen.queryByText("In use")).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Apply Vite" }));
        expect(screen.getByLabelText("Build image")).toHaveValue(
          "node:22-alpine",
        );
      }
    },
  );
  it.each([
    [".", "Repository root"],
    ["", "Repository root"],
    ["packages/web", "packages/web"],
  ])("labels detected root %j as %j", async (root, label) => {
    state.request.mockImplementation(async (path: string) =>
      path === "pipeline/templates"
        ? templates
        : [
            {
              root_dir: root,
              template: "vite",
              pipeline: templates[0].pipeline,
            },
          ],
    );
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Detect" }));
    expect(await screen.findByText(label)).toBeVisible();
  });
  it("reports detection failures and respects read-only access", async () => {
    state.request.mockImplementation(async (path: string) => {
      if (path === "detect") throw new Error("Source unavailable");
      return templates;
    });
    const view = show();
    fireEvent.click(await screen.findByRole("button", { name: "Detect" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Source unavailable",
    );
    view.unmount();
    state.editable = false;
    show();
    expect(
      await screen.findByRole("button", { name: "Save pipeline" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Change template" }),
    ).toBeDisabled();
    expect(
      screen.getByText(/your roles do not let you change it/),
    ).toBeVisible();
    const testTab = screen.getByRole("tab", { name: /2 Test/ });
    expect(testTab).toBeEnabled();
    fireEvent.click(testTab);
    expect(screen.getByRole("tabpanel", { name: /2 Test/ })).toBeVisible();
    expect(screen.getByLabelText("Test image")).toBeDisabled();
  });
});
