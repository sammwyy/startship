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
        available: [
          {
            kind: "services",
            id: "postgres",
            name: "PostgreSQL",
            allowed: true,
            volume_id: "pg-data",
            volume: {
              kind: "volumes",
              id: "pg-data",
              name: "PostgreSQL data",
              allowed: true,
            },
            shared_networks: ["forgejo"],
          },
          { kind: "services", id: "redis", name: "Redis", allowed: true },
          {
            kind: "services",
            id: "private",
            name: "Restricted storage",
            allowed: true,
            volume_id: "private-data",
            volume: {
              kind: "volumes",
              id: "private-data",
              name: "Private data",
              allowed: false,
            },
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
    const dataVolumeMessage =
      "Include the data volume for Database to copy this service.";
    expect(screen.queryByText(dataVolumeMessage)).not.toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Destination workspace" }),
    );
    fireEvent.click(screen.getByText("Destination"));
    const submit = screen.getByRole("button", { name: "Copy resources" });
    const postgres = screen.getByRole("checkbox", {
      name: /PostgreSQL Shared network: forgejo Includes PostgreSQL data/,
    });
    expect(postgres).not.toBeChecked();
    expect(
      screen.getByRole("checkbox", { name: "Redis Service" }),
    ).not.toBeChecked();
    expect(
      screen.getByRole("checkbox", {
        name: "Restricted storage Transfer unavailable",
      }),
    ).toBeDisabled();
    fireEvent.click(postgres);
    fireEvent.click(volume);
    expect(screen.getByText(dataVolumeMessage)).toBeInTheDocument();
    expect(submit).toBeDisabled();
    fireEvent.click(database);
    expect(screen.queryByText(dataVolumeMessage)).not.toBeInTheDocument();
    fireEvent.click(database);
    expect(screen.getByText(dataVolumeMessage)).toBeInTheDocument();
    fireEvent.click(volume);
    expect(submit).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "Copy resources" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "transfers/copy",
        {
          resource: { kind: "projects", id: "p" },
          destination_workspace_id: "to",
          plan_id: "plan-id",
          include: [
            { kind: "services", id: "db" },
            { kind: "volumes", id: "vol" },
            { kind: "services", id: "postgres" },
            { kind: "volumes", id: "pg-data" },
          ],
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
    const availableHeading = "Other workspace services";
    vi.mocked(request)
      .mockResolvedValueOnce({
        plan_id: "old-plan",
        available: [
          { kind: "services", id: "redis", name: "Redis", allowed: true },
        ],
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
      expect(screen.queryByText(availableHeading)).not.toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: "Copy resources" }),
      ).not.toBeInTheDocument();
    };
    open();
    expect(
      await screen.findByRole("checkbox", { name: "Database Service" }),
    ).toBeChecked();
    expect(screen.getByText(availableHeading)).toBeInTheDocument();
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
