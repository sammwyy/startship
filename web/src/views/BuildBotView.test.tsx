import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { UIProvider } from "../providers/UIProvider";
import { useLiveFeed } from "../providers/LiveProvider";
import { BuildBotView } from "./BuildBotView";
import { defaultBuildBot } from "./workspace/BuildBotForms";

vi.mock("../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { id: "ws" } }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => true }),
}));
vi.mock("../providers/LiveProvider", () => ({
  useLiveFeed: vi.fn(),
  useLiveStatus: () => "connected",
}));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("separates run logs, workflow configuration and versioned artifacts into tabs", async () => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
  const project = { ...defaultBuildBot(), id: "project", name: "Desktop" };
  vi.mocked(useLiveFeed).mockImplementation(
    (spec) =>
      ({
        status: "connected",
        data:
          spec?.topic === "build_bot"
            ? {
                project,
                runs: [
                  {
                    id: "run",
                    created: "2026-01-01",
                    status: "success",
                    build_result: { ref: "refs/tags/v1.0.0" },
                  },
                ],
                versions: [
                  {
                    version: "v1.0.0",
                    artifacts: [
                      {
                        path: "dist/desktop.msi",
                        bytes: 127,
                        sha256: "sha",
                        md5: "md5",
                      },
                    ],
                  },
                ],
              }
            : { id: "run", status: "success", log: "compiled successfully" },
      }) as ReturnType<typeof useLiveFeed>,
  );
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <UIProvider>
        <MemoryRouter initialEntries={["/workspace/ws/build-bot/project/runs"]}>
          <Routes>
            <Route
              path="/workspace/:workspaceId/build-bot/:buildBotId?/:section?"
              element={<BuildBotView />}
            />
          </Routes>
        </MemoryRouter>
      </UIProvider>
    </QueryClientProvider>,
  );
  expect(screen.getByText("compiled successfully")).toBeInTheDocument();
  expect(useLiveFeed).toHaveBeenCalledWith({
    topic: "build_bot_log",
    workspace_id: "ws",
    project_id: "project",
    run_id: "run",
  });
  const user = userEvent.setup();
  await user.click(screen.getByRole("link", { name: "Workflow" }));
  expect(
    screen.getByRole("heading", { name: "Workflow source" }),
  ).toBeInTheDocument();
  expect(screen.queryByText("compiled successfully")).not.toBeInTheDocument();
  await user.click(screen.getByRole("link", { name: "Artifacts" }));
  expect(
    screen.getByRole("link", { name: "dist/desktop.msi" }),
  ).toHaveAttribute("href", "/artifacts/ws/project/v1.0.0/dist/desktop.msi");
  expect(
    screen.queryByRole("heading", { name: "Workflow source" }),
  ).not.toBeInTheDocument();
  await user.click(screen.getByRole("link", { name: "Artifact settings" }));
  expect(
    screen.getByRole("checkbox", { name: "Publish checksum" }),
  ).toBeChecked();
  expect(
    screen.getByRole("checkbox", { name: "Publish checksum.csv" }),
  ).toBeChecked();
  client.clear();
});
