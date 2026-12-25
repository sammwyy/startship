import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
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

function mockTransferRequests(
  volumeCheck = vi.fn().mockResolvedValue({ volumes: [] }),
) {
  const other = vi.fn();
  vi.mocked(request)
    .mockReset()
    .mockImplementation((path, ...args) =>
      path === "transfers/volume-check"
        ? volumeCheck(...args)
        : other(path, ...args),
    );
  return other;
}

it("preselects linked resources and sends only the ones kept for copy", async () => {
  const showModal = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  try {
    mockTransferRequests()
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
    mockTransferRequests()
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

describe("Copy volume check", () => {
  const showModal = HTMLDialogElement.prototype.showModal;
  const volume = { kind: "volumes", id: "data", name: "Database data" };
  const plan = {
    plan_id: "preview-plan",
    linked: [
      { kind: "projects", id: "linked", name: "Linked API", allowed: true },
    ],
    available: [
      {
        kind: "services",
        id: "db",
        name: "PostgreSQL",
        allowed: true,
        volume_id: volume.id,
        volume: { ...volume, allowed: true },
      },
    ],
  };
  const busyVolume = {
    ...volume,
    status: "busy",
    workloads: [{ kind: "services", id: "db", name: "PostgreSQL" }],
    unlisted_workloads: 2,
  };
  const idleVolume = {
    ...volume,
    status: "idle",
    workloads: [],
    unlisted_workloads: 0,
  };

  beforeEach(() => {
    HTMLDialogElement.prototype.showModal = function () {
      this.open = true;
    };
  });
  afterEach(() => {
    HTMLDialogElement.prototype.showModal = showModal;
  });

  function openTransfer() {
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
  }

  function selectDestination() {
    const destination = screen.getByRole("button", {
      name: "Destination workspace",
    });
    fireEvent.click(destination);
    fireEvent.click(screen.getByRole("option", { name: "Destination" }));
    return destination;
  }

  it("rechecks busy volumes without losing destination or resource selections", async () => {
    const check = vi.fn().mockImplementation((body) =>
      Promise.resolve({
        volumes: body.include.some(({ id }: { id: string }) => id === volume.id)
          ? [busyVolume]
          : [],
      }),
    );
    mockTransferRequests(check).mockResolvedValue(plan);
    openTransfer();
    const linked = await screen.findByRole("checkbox", {
      name: "Linked API Project",
    });
    const postgres = screen.getByRole("checkbox", {
      name: "PostgreSQL Includes Database data",
    });
    const destination = selectDestination();
    fireEvent.click(linked);
    fireEvent.click(postgres);
    expect(await screen.findByText("In use")).toBeVisible();
    expect(
      screen.getByText("Stop before copying: PostgreSQL (Service)"),
    ).toBeVisible();
    expect(
      screen.getByText("2 other workloads (restricted or unmanaged)"),
    ).toBeVisible();
    const recheck = screen.getByRole("button", { name: "Recheck" });
    const submit = screen.getByRole("button", { name: "Copy resources" });
    expect(submit).toBeDisabled();
    expect(recheck).toBeEnabled();
    expect(screen.getByText(/click Recheck to enable copying/)).toBeVisible();
    fireEvent.submit(submit.closest("form")!);
    await waitFor(() => expect(recheck).toBeEnabled());
    let finishCheck: (result: {
      volumes: (typeof idleVolume)[];
    }) => void = () => {};
    check.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishCheck = resolve;
        }),
    );
    fireEvent.click(recheck);
    await waitFor(() => expect(recheck).toBeDisabled());
    expect(submit).toBeDisabled();
    expect(check).toHaveBeenLastCalledWith(
      {
        resource: { kind: "projects", id: "p" },
        plan_id: plan.plan_id,
        include: [
          { kind: "services", id: "db" },
          { kind: "volumes", id: volume.id },
        ],
      },
      "POST",
    );
    finishCheck({ volumes: [idleVolume] });
    expect(await screen.findByText("Idle")).toBeVisible();
    expect(screen.queryByText("In use")).not.toBeInTheDocument();
    expect(
      screen.getByRole("dialog", { name: "Transfer API" }),
    ).toHaveAttribute("open");
    expect(destination).toHaveTextContent("Destination");
    expect(linked).not.toBeChecked();
    expect(postgres).toBeChecked();
    expect(submit).toBeEnabled();
    expect(request).not.toHaveBeenCalledWith(
      "transfers/copy",
      expect.anything(),
      "POST",
    );
  });

  it("shows an unverifiable volume as Unknown, not Idle", async () => {
    mockTransferRequests(
      vi
        .fn()
        .mockResolvedValue({ volumes: [{ ...idleVolume, status: "unknown" }] }),
    ).mockResolvedValue(plan);
    openTransfer();
    expect(await screen.findByText("Unknown")).toBeVisible();
    selectDestination();
    expect(
      screen.getByText("Volume usage could not be verified."),
    ).toBeVisible();
    expect(screen.queryByText("Idle")).not.toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Copy resources" }),
    ).toBeEnabled();
  });

  it("hides the preview when the selected resources have no volumes", async () => {
    const check = vi.fn().mockResolvedValue({ volumes: [] });
    mockTransferRequests(check).mockResolvedValue(plan);
    openTransfer();
    await screen.findByRole("button", { name: "Copy resources" });
    await waitFor(() => {
      expect(check).toHaveBeenCalledTimes(1);
      expect(
        screen.queryByRole("region", { name: "Selected volumes" }),
      ).not.toBeInTheDocument();
    });
  });

  it.each([
    ["Idle", idleVolume],
    ["In use", busyVolume],
  ])(
    "replaces an earlier %s result with unknown status if recheck fails",
    async (label, previous) => {
      const check = vi
        .fn()
        .mockResolvedValueOnce({ volumes: [previous] })
        .mockRejectedValueOnce(new Error("Docker offline"));
      mockTransferRequests(check).mockResolvedValue(plan);
      openTransfer();
      expect(await screen.findByText(label)).toBeVisible();
      selectDestination();
      fireEvent.click(screen.getByRole("button", { name: "Recheck" }));
      expect(
        await screen.findByText(
          "Volume status unknown — could not inspect selected volumes.",
        ),
      ).toBeVisible();
      expect(screen.queryByText("Idle")).not.toBeInTheDocument();
      expect(screen.queryByText("In use")).not.toBeInTheDocument();
      expect(
        screen.getByRole("button", { name: "Copy resources" }),
      ).toBeEnabled();
      expect(screen.getByRole("button", { name: "Recheck" })).toBeEnabled();
    },
  );

  it("neither shows the volume check nor checks new selections in Move mode", async () => {
    const check = vi.fn().mockResolvedValue({ volumes: [busyVolume] });
    mockTransferRequests(check).mockResolvedValue(plan);
    openTransfer();
    expect(await screen.findByText("In use")).toBeVisible();
    selectDestination();
    expect(check).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Operation" }));
    fireEvent.click(
      screen.getByRole("option", { name: "Move existing resources" }),
    );
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Linked API Project" }),
    );
    expect(
      screen.getByRole("button", { name: "Move resources" }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Move resources" }),
    ).toBeEnabled();
    expect(
      screen.queryByRole("region", { name: "Selected volumes" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Recheck" }),
    ).not.toBeInTheDocument();
    expect(check).toHaveBeenCalledTimes(1);
  });
});
