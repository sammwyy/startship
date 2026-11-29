import { useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { CommandPalette } from "./CommandPalette";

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

function view() {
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
