import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { ResourceTransfer } from "./ResourceTransfer";

const can = vi.hoisted(() => vi.fn(() => true));
vi.mock("../layouts/DashboardLayout", () => ({
  useDashboard: () => ({
    workspaces: [
      { id: "from", name: "Source" },
      { id: "to", name: "Destination" },
    ],
  }),
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ can }),
}));
vi.mock("../services/api", () => ({ request: vi.fn() }));

it("preselects linked resources and sends only the ones kept for copy", async () => {
  const showModal = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  try {
    vi.mocked(request)
      .mockResolvedValueOnce({
        plan_id: "plan-id",
        linked: [
          {
            kind: "services",
            id: "db",
            name: "Database",
            allowed: true,
            volume_id: "vol",
          },
          {
            kind: "volumes",
            id: "vol",
            name: "Database volume",
            allowed: true,
          },
        ],
      })
      .mockResolvedValueOnce({
        resources: [{ kind: "projects", id: "copy", name: "API" }],
        notes: [],
      });
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <UIProvider>
            <ResourceTransfer
              kind="projects"
              id="p"
              name="API"
              workspaceId="from"
            />
          </UIProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    const database = await screen.findByRole("checkbox", {
      name: "Database Service",
    });
    const volume = screen.getByRole("checkbox", {
      name: "Database volume Volume",
    });
    expect(database).toBeChecked();
    expect(volume).toBeChecked();
    const emptyDataWarning =
      /Database will be copied with an empty data volume/;
    expect(screen.queryByText(emptyDataWarning)).not.toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Destination workspace" }),
    );
    fireEvent.click(screen.getByText("Destination"));
    fireEvent.click(volume);
    expect(screen.getByText(emptyDataWarning)).toBeInTheDocument();
    fireEvent.click(database);
    expect(screen.queryByText(emptyDataWarning)).not.toBeInTheDocument();
    fireEvent.click(database);
    expect(screen.getByText(emptyDataWarning)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Copy resources" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "transfers/copy",
        {
          resource: { kind: "projects", id: "p" },
          destination_workspace_id: "to",
          plan_id: "plan-id",
          include: [{ kind: "services", id: "db" }],
        },
        "POST",
      ),
    );
  } finally {
    HTMLDialogElement.prototype.showModal = showModal;
  }
});

it("hides a previously authorized plan while reopening and after permission is denied", async () => {
  const showModal = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  try {
    const warning = "Unlinked services won’t be transferred: postgresql.";
    vi.mocked(request)
      .mockResolvedValueOnce({
        plan_id: "old-plan",
        warnings: [warning],
        linked: [
          { kind: "services", id: "db", name: "Database", allowed: true },
        ],
      })
      .mockRejectedValueOnce(new Error("Source permission denied"));
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <UIProvider>
            <ResourceTransfer
              kind="projects"
              id="p"
              name="API"
              workspaceId="from"
            />
          </UIProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const open = () =>
      fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    const expectNoPlan = () => {
      expect(screen.queryByText("Linked resources")).not.toBeInTheDocument();
      expect(screen.queryByText(warning)).not.toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: "Copy resources" }),
      ).not.toBeInTheDocument();
    };
    open();
    expect(
      await screen.findByRole("checkbox", { name: "Database Service" }),
    ).toBeChecked();
    expect(screen.getByText(warning)).toHaveAttribute("role", "status");
    fireEvent.click(screen.getByRole("button", { name: "Close dialog" }));
    open();
    expectNoPlan();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Source permission denied",
    );
    expectNoPlan();
  } finally {
    HTMLDialogElement.prototype.showModal = showModal;
  }
});

it("keeps Transfer available and explains when no destination permits creation", () => {
  const showModal = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  can.mockReturnValue(false);
  vi.mocked(request).mockClear();
  try {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <UIProvider>
            <ResourceTransfer
              kind="projects"
              id="p"
              name="API"
              workspaceId="from"
            />
          </UIProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    const error = screen.getByRole("alert");
    expect(error).toHaveTextContent(
      "You need permission to create this type of resource in another workspace.",
    );
    expect(error.closest(".transfer-plan-error")).not.toBeNull();
    expect(
      screen.queryByRole("button", { name: "Copy resources" }),
    ).not.toBeInTheDocument();
    expect(request).not.toHaveBeenCalled();
  } finally {
    can.mockReturnValue(true);
    HTMLDialogElement.prototype.showModal = showModal;
  }
});
