import {
  fireEvent,
  render,
  screen,
  waitFor,
  cleanup,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { OverviewView } from "./OverviewView";
import { ProjectSettingsView } from "./ProjectSettingsView";
import type { Container, DomainRoute, Preview } from "../../services/types";

const state = vi.hoisted(() => ({
  editable: true,
  refresh: vi.fn(),
  notify: vi.fn(),
  request: vi.fn(),
  dialog: vi.fn(),
  previews: [] as Preview[],
  containers: [] as Container[],
  routes: [] as DomainRoute[],
  project: {
    id: "p1",
    name: "Storefront",
    workspace_id: "w1",
    git_url: "https://github.com/team/storefront",
    branch: "production",
    auto_deploy: true,
    previews: false,
    root_dir: ".",
    build_type: "auto",
    port: 0,
    sleep_after: 0,
    sleeping: false,
    active_deployment: "release-1",
  },
  releases: [
    {
      id: "release-1",
      project_id: "p1",
      status: "running",
      commit: "abcdef123",
      created: "2026-11-17T18:00:00Z",
    },
  ],
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({
    ...state,
    productionContainers: state.containers,
  }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => state.editable }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: state.notify, dialog: state.dialog }),
}));
vi.mock("../../services/api", () => ({ request: state.request }));

describe("project overview", () => {
  afterEach(cleanup);
  beforeEach(() => {
    vi.clearAllMocks();
    state.editable = true;
    state.project.sleep_after = 0;
    state.project.sleeping = false;
    state.containers = [];
    state.routes = [];
    state.previews = [];
    state.project.previews = false;
  });
  const show = () =>
    render(
      <MemoryRouter>
        <OverviewView />
      </MemoryRouter>,
    );
  const showSettings = () =>
    render(
      <MemoryRouter>
        <ProjectSettingsView />
      </MemoryRouter>,
    );
  it("prioritizes deployment health and links to dedicated settings", () => {
    show();
    expect(screen.getByRole("heading", { name: "Storefront" })).toBeTruthy();
    expect(screen.queryByLabelText("Project name")).toBeNull();
    expect(
      screen.getByRole("heading", { name: "Your app is running." }),
    ).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Project settings" }),
    ).toHaveAttribute("href", "/project/p1/settings");
    expect(
      screen.getByRole("heading", { name: "Project information" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("link", { name: /abcdef1/ }).getAttribute("href"),
    ).toBe("/project/p1/deployments?release=release-1");
    expect(screen.getByText("production")).toBeTruthy();
  });
  it("saves general settings from the settings page and refreshes project data", async () => {
    showSettings();
    fireEvent.change(screen.getByLabelText("Project name"), {
      target: { value: "New storefront" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        {
          name: "New storefront",
          auto_deploy: true,
          previews: false,
          preview_namespace: "",
          root_dir: ".",
          sleep_after: 0,
        },
        "PATCH",
      ),
    );
    await waitFor(() => expect(state.refresh).toHaveBeenCalled());
  });
  it("saves a selected production container as the favicon source", async () => {
    state.containers = [
      { id: "web", project_id: "p1", name: "Web", port: 8080 },
    ];
    showSettings();
    fireEvent.click(screen.getByRole("button", { name: "Icon type" }));
    fireEvent.click(screen.getByRole("option", { name: "HTTP favicon" }));
    fireEvent.click(screen.getByRole("button", { name: "Favicon source" }));
    fireEvent.click(screen.getByRole("option", { name: "Web · Port 8080" }));
    fireEvent.click(screen.getByRole("button", { name: "Save icon" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1/icon",
        { type: "favicon", source: "web" },
        "PUT",
      ),
    );
  });
  it("keeps settings readable without configuration write permission", () => {
    state.editable = false;
    showSettings();
    expect(
      screen.getByLabelText("Project name").closest("fieldset")?.disabled,
    ).toBe(true);
  });
  it("saves changed webhook filters and allows clearing default skip markers", async () => {
    showSettings();
    fireEvent.change(screen.getByLabelText("Branches"), {
      target: { value: " main \n feature/**\n" },
    });
    fireEvent.change(screen.getByLabelText("Include paths"), {
      target: { value: "src/**" },
    });
    fireEvent.change(screen.getByLabelText("Skip markers"), {
      target: { value: "" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          webhook_filters: {
            branches: ["main", "feature/**"],
            include_paths: ["src/**"],
            exclude_paths: [],
            skip_markers: [],
          },
        }),
        "PATCH",
      ),
    );
  });
  it("saves branch previews using the settings checkbox", async () => {
    showSettings();
    fireEvent.click(screen.getByRole("checkbox", { name: "Branch previews" }));
    fireEvent.change(screen.getByLabelText("Preview namespace"), {
      target: { value: "preview.example.com" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({
          previews: true,
          preview_namespace: "preview.example.com",
        }),
        "PATCH",
      ),
    );
  });
  it("hides disabled previews and shows an opted-in empty state", () => {
    const view = show();
    expect(screen.queryByRole("region", { name: "Previews" })).toBeNull();
    state.project.previews = true;
    view.rerender(
      <MemoryRouter>
        <OverviewView />
      </MemoryRouter>,
    );
    expect(screen.getByText(/No previews yet/)).toBeTruthy();
  });
  it("shows live preview changes and confirms removal without polling", async () => {
    state.project.previews = true;
    state.previews = [
      {
        id: "pv",
        project_id: "p1",
        branch: "feature-x",
        status: "running",
        commit: "123456789",
        addresses: ["http://feature-x--demo.localhost/"],
      },
    ];
    const view = show();
    expect(screen.getByText("feature-x")).toBeTruthy();
    expect(screen.getByText("1234567")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: /feature-x--demo.localhost/ }),
    ).toHaveAttribute("href", "http://feature-x--demo.localhost/");
    state.previews[0].sleeping = true;
    view.rerender(
      <MemoryRouter>
        <OverviewView />
      </MemoryRouter>,
    );
    expect(screen.getByText("sleeping")).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: "Remove preview feature-x" }),
    );
    const options = state.dialog.mock.calls[0][0];
    expect(options.title).toContain("feature-x");
    await options.onSubmit();
    expect(state.request).toHaveBeenCalledWith(
      "projects/p1/previews/pv",
      undefined,
      "DELETE",
    );
    expect(state.refresh).not.toHaveBeenCalled();
  });
  it("saves enabled idle sleep in minutes, defaulting to 15", async () => {
    showSettings();
    expect(
      screen.queryByRole("spinbutton", { name: "Idle minutes" }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("checkbox", { name: "Sleep when idle" }));
    expect(
      screen.getByRole("spinbutton", { name: "Idle minutes" }),
    ).toHaveProperty("value", "15");
    fireEvent.change(screen.getByRole("spinbutton", { name: "Idle minutes" }), {
      target: { value: "25" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({ sleep_after: 25 }),
        "PATCH",
      ),
    );
    await waitFor(() =>
      expect(state.notify).toHaveBeenCalledWith(
        "Project saved; idle sleep settings apply immediately",
      ),
    );
  });
  it("saves zero when idle sleep is disabled", async () => {
    state.project.sleep_after = 30;
    showSettings();
    expect(
      screen.getByRole("spinbutton", { name: "Idle minutes" }),
    ).toHaveProperty("value", "30");
    fireEvent.click(screen.getByRole("checkbox", { name: "Sleep when idle" }));
    expect(
      screen.queryByRole("spinbutton", { name: "Idle minutes" }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(state.request).toHaveBeenCalledWith(
        "projects/p1",
        expect.objectContaining({ sleep_after: 0 }),
        "PATCH",
      ),
    );
  });
  it("shows save errors without claiming settings were applied", async () => {
    state.request.mockRejectedValueOnce(new Error("Could not save"));
    showSettings();
    fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not save",
    );
    expect(state.notify).not.toHaveBeenCalled();
  });
  it("disables idle sleep only when all containers are static", () => {
    state.containers = [
      {
        id: "static",
        name: "Site",
        project_id: "p1",
        port: 0,
        pipeline: {
          build: {},
          test: { expect_exit_code: 0 },
          deploy: { static: true },
        },
      },
    ];
    const view = showSettings();
    expect(
      screen.getByRole("checkbox", { name: "Sleep when idle" }),
    ).toBeDisabled();
    expect(
      screen.getByText(
        "Static-only projects have no runtime containers to stop.",
      ),
    ).toBeTruthy();
    state.containers.push({
      id: "runtime",
      name: "API",
      project_id: "p1",
      port: 3000,
    });
    view.rerender(
      <MemoryRouter>
        <ProjectSettingsView />
      </MemoryRouter>,
    );
    expect(
      screen.getByRole("checkbox", { name: "Sleep when idle" }),
    ).not.toBeDisabled();
  });
  it("shows the active release as sleeping without changing its stored status", () => {
    state.project.sleeping = true;
    show();
    const link = screen.getByRole("link", { name: /abcdef1/ });
    expect(link.querySelector(".badge.sleeping")).toHaveTextContent("sleeping");
    expect(state.releases[0].status).toBe("running");
  });
  it("omits the open app action when no valid connected domains exist", () => {
    state.routes = [
      {
        id: "r-invalid",
        host: "bad.example.com",
        path_prefix: "/",
        strip_prefix: false,
        url: "javascript:alert(1)",
      },
    ];
    show();
    expect(screen.queryByRole("link", { name: "Open app" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Open app" })).toBeNull();
  });
  it("links directly to the app when a single domain is connected", () => {
    state.editable = false;
    state.routes = [
      {
        id: "r1",
        host: "shop.example.com",
        path_prefix: "/",
        strip_prefix: false,
        url: "https://shop.example.com/",
      },
    ];
    show();
    const link = screen.getByRole("link", { name: "Open app" });
    expect(link).toHaveAttribute("href", "https://shop.example.com/");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(screen.queryByRole("button", { name: "Open app" })).toBeNull();
  });
  it("links directly to the root when one domain has multiple path routes", () => {
    state.routes = [
      {
        id: "r-api",
        host: "shop.example.com",
        path_prefix: "/api",
        strip_prefix: true,
        url: "https://shop.example.com/api",
      },
      {
        id: "r-root",
        host: "Shop.Example.com",
        path_prefix: "/",
        strip_prefix: false,
        url: "https://shop.example.com/",
      },
    ];
    show();
    const link = screen.getByRole("link", { name: "Open app" });
    expect(link).toHaveAttribute("href", "https://shop.example.com/");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(screen.queryByRole("button", { name: "Open app" })).toBeNull();
  });
  it("preserves a non-root destination when a single host has no root route", () => {
    state.routes = [
      {
        id: "r-docs",
        host: "api.example.com",
        path_prefix: "/v1/docs",
        strip_prefix: false,
        url: "https://api.example.com/v1/docs",
      },
      {
        id: "r-v1",
        host: "api.example.com",
        path_prefix: "/v1",
        strip_prefix: true,
        url: "https://api.example.com/v1",
      },
    ];
    show();
    const link = screen.getByRole("link", { name: "Open app" });
    expect(link).toHaveAttribute("href", "https://api.example.com/v1");
    expect(screen.queryByRole("button", { name: "Open app" })).toBeNull();
  });
  it("opens a domain dropdown when multiple distinct domains are connected", () => {
    state.routes = [
      {
        id: "r1-api",
        host: "shop.example.com",
        path_prefix: "/api",
        strip_prefix: true,
        url: "https://shop.example.com/api",
      },
      {
        id: "r1",
        host: "shop.example.com",
        path_prefix: "/",
        strip_prefix: false,
        url: "https://shop.example.com/",
      },
      {
        id: "r2",
        host: "api.example.com",
        path_prefix: "/v1",
        strip_prefix: true,
        url: "http://api.example.com/v1",
      },
    ];
    show();
    const trigger = screen.getByRole("button", { name: "Open app" });
    expect(trigger).toHaveAttribute("popovertarget", "project-domains-p1");
    expect(screen.queryByRole("link", { name: "Open app" })).toBeNull();
    const menu = document.getElementById("project-domains-p1");
    expect(menu).toBeTruthy();
    expect(menu?.querySelectorAll("a")).toHaveLength(2);
    const primaryLink = screen.getByRole("link", { name: "shop.example.com" });
    expect(primaryLink).toHaveAttribute("href", "https://shop.example.com/");
    expect(primaryLink).toHaveAttribute("target", "_blank");
    expect(primaryLink).toHaveAttribute("rel", "noopener noreferrer");
    const apiLink = screen.getByRole("link", {
      name: /api\.example\.com\s*\/v1/,
    });
    expect(apiLink).toHaveTextContent("api.example.com/v1");
    expect(apiLink).toHaveAttribute("href", "http://api.example.com/v1");
    expect(apiLink).toHaveAttribute("target", "_blank");
    expect(apiLink).toHaveAttribute("rel", "noopener noreferrer");
  });
});
