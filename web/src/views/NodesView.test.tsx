import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { NodesView } from "./NodesView";

const session = vi.hoisted(() => ({ can: vi.fn() }));
vi.mock("../providers/SessionProvider", () => ({ useSession: () => session }));
vi.mock("../services/api", () => ({ request: vi.fn() }));

function renderInventory() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <NodesView />
      </UIProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.resetAllMocks();
  session.can.mockReturnValue(true);
});

it("renders the implicit local executor without agent setup", async () => {
  vi.mocked(request).mockImplementation(async (path) =>
    path === "workspaces"
      ? []
      : {
          enrollment_enabled: false,
          nodes: [
            {
              id: "local",
              name: "Local host",
              kind: "local",
              state: "ready",
              capacity: { cpus: 4, memory_bytes: 8 * 2 ** 30 },
              version: "v0.19.0",
              capabilities: {},
            },
          ],
        },
  );
  renderInventory();
  expect(
    await screen.findByText("Implicit local executor"),
  ).toBeInTheDocument();
  expect(screen.getByText("4 CPU · 8.0 GiB")).toBeInTheDocument();
  expect(screen.getByText("v0.19.0")).toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Enroll agent" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Add node" }),
  ).not.toBeInTheDocument();
});

it("enrolls a named node for only the chosen workspace and shows the bundle once", async () => {
  vi.mocked(request).mockImplementation(async (path) => {
    if (path === "workspaces")
      return [
        { id: "team", name: "Team" },
        { id: "other", name: "Other" },
      ];
    if (path === "system/nodes/enrollments")
      return { url: "https://controller.test", token: "one-time-test-value" };
    return { enrollment_enabled: true, nodes: [] };
  });
  renderInventory();
  await userEvent.click(
    await screen.findByRole("button", { name: "Add node" }),
  );
  await userEvent.type(screen.getByLabelText("Node name"), "Worker");
  await userEvent.click(screen.getByRole("checkbox", { name: "Team" }));
  await userEvent.click(
    screen.getByRole("checkbox", { name: "Use manual enrollment JSON" }),
  );
  await userEvent.click(
    screen.getByRole("button", { name: "Create enrollment" }),
  );
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith("system/nodes/enrollments", {
      name: "Worker",
      workspaces: ["team"],
    }),
  );
  expect(
    (
      await screen.findByRole<HTMLTextAreaElement>("textbox", {
        name: "Enrollment JSON",
      })
    ).value,
  ).toContain("one-time-test-value");
  await userEvent.click(screen.getByRole("button", { name: "Dismiss" }));
  expect(
    screen.queryByRole("textbox", { name: "Enrollment JSON" }),
  ).not.toBeInTheDocument();
});

it("keeps the private invitation separate from the worker command", async () => {
  const user = userEvent.setup();
  const copy = vi.spyOn(navigator.clipboard, "writeText");
  vi.mocked(request).mockImplementation(async (path) => {
    if (path === "workspaces") return [{ id: "team", name: "Team" }];
    if (path === "system/nodes/invitations")
      return {
        command: "verified-worker-command",
        invitation: "private-value",
        expires_at: 2000000000,
      };
    return { enrollment_enabled: true, nodes: [] };
  });
  renderInventory();
  await userEvent.click(
    await screen.findByRole("button", { name: "Add node" }),
  );
  await userEvent.type(screen.getByLabelText("Node name"), "Worker");
  await userEvent.click(screen.getByRole("checkbox", { name: "Team" }));
  await userEvent.click(
    screen.getByRole("button", { name: "Create invitation" }),
  );
  const command = await screen.findByRole("button", { name: "Copy command" });
  expect(
    screen.queryByRole("textbox", { name: "Worker command" }),
  ).not.toBeInTheDocument();
  expect(screen.queryByText("verified-worker-command")).not.toBeInTheDocument();
  expect(screen.queryByText("private-value")).not.toBeInTheDocument();
  expect(
    screen.getByRole("button", { name: "Copy invitation" }),
  ).toBeInTheDocument();
  await user.click(command);
  await user.click(screen.getByRole("button", { name: "Copy invitation" }));
  expect(copy.mock.calls).toEqual([
    ["verified-worker-command"],
    ["private-value"],
  ]);
  expect(request).toHaveBeenCalledWith("system/nodes/invitations", {
    name: "Worker",
    workspaces: ["team"],
  });
});

it("does not offer a public fallback when Tailscale is absent", async () => {
  vi.mocked(request).mockImplementation(async (path) => {
    if (path === "workspaces") return [];
    if (path === "system/nodes/listener")
      return {
        enabled: false,
        active: false,
        addr: "",
        url: "",
        tailscale_only: false,
        tailscale: {},
      };
    return { enrollment_enabled: false, nodes: [] };
  });
  renderInventory();
  await userEvent.click(
    await screen.findByRole("button", { name: "Agent listener" }),
  );
  expect(
    await screen.findByText(/no public endpoint will be used/i),
  ).toBeInTheDocument();
  await userEvent.click(
    screen.getByRole("checkbox", { name: "Enable agent listener" }),
  );
  expect(screen.getByRole("button", { name: "Save listener" })).toBeDisabled();
  expect(
    screen.queryByLabelText("Advertised HTTPS URL"),
  ).not.toBeInTheDocument();
});
