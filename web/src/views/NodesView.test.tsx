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
    await screen.findByRole("button", { name: "Enroll agent" }),
  );
  await userEvent.type(screen.getByLabelText("Node name"), "Worker");
  await userEvent.click(screen.getByRole("checkbox", { name: "Team" }));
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
