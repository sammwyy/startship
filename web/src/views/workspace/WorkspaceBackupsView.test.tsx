import { render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { WorkspaceBackupsView } from "./WorkspaceBackupsView";

const state = vi.hoisted(() => ({
  allowed: true,
  next: "",
  empty: false,
  serviceError: null as Error | null,
  backupError: null as Error | null,
}));

vi.mock("../../layouts/DashboardLayout", () => ({
  useDashboard: () => ({ workspace: { name: "Forgejo workspace" } }),
}));

vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ openNavigation: vi.fn() }),
}));

vi.mock("../../components/BackupsPanel", () => ({
  BackupsPanel: () => null,
  DestinationsPanel: () => null,
  RestoresPanel: () => null,
  scheduleLabel: () => "Not scheduled",
  serviceTarget: () => undefined,
  useBackupPermissions: () => ({ view: state.allowed }),
}));

const verification = "2026-04-15T10:30:00Z",
  newerLocal = "2026-04-16T10:00:00Z";

vi.mock("../../services/services", () => ({
  useServices: () => ({
    data: {
      services: state.empty
        ? []
        : ["forgejo-db", "new-db", "local-db", "unverified-db"].map((id) => ({
            id,
            name: id,
            engine: "postgresql",
            volume_id: id,
          })),
    },
    liveError: state.serviceError,
  }),
  useBackups: () => ({
    data: {
      targets: [],
      runs: [
        {
          target: { kind: "managed_service", resource_id: "forgejo-db" },
          created_at: newerLocal,
          destination_kind: "local",
          state: "completed",
        },
        {
          target: { kind: "managed_service", resource_id: "forgejo-db" },
          created_at: "2026-04-15T10:00:00Z",
          verified_at: verification,
          destination_kind: "s3",
          state: "completed",
        },
        {
          target: { kind: "managed_service", resource_id: "local-db" },
          created_at: newerLocal,
          destination_kind: "local",
          state: "completed",
        },
        {
          target: { kind: "managed_service", resource_id: "unverified-db" },
          created_at: newerLocal,
          destination_kind: "s3",
          state: "completed",
        },
      ],
      next: state.next,
    },
    error: state.backupError,
  }),
}));

function renderCoverage() {
  render(
    <MemoryRouter initialEntries={["/workspace/w/backups"]}>
      <Routes>
        <Route
          path="/workspace/:workspaceId/backups"
          element={<WorkspaceBackupsView />}
        />
      </Routes>
    </MemoryRouter>,
  );
  return within(screen.getByRole("region", { name: "Backup coverage" }));
}

function serviceRow(panel: ReturnType<typeof renderCoverage>, name: string) {
  const row = panel.getByRole("link", { name }).closest("li");
  if (!row) throw new Error(`No coverage row for ${name}`);
  return within(row);
}

describe("WorkspaceBackupsView", () => {
  beforeEach(() => {
    Object.assign(state, {
      allowed: true,
      next: "",
      empty: false,
      serviceError: null,
      backupError: null,
    });
  });

  it("describes recorded destinations and shows distinct per-service evidence", () => {
    const panel = renderCoverage();
    expect(
      screen.getByText(
        "Recorded backup copies of your persistent service volumes across local and S3 destinations.",
      ),
    ).toBeVisible();
    const summary = within(
      panel.getByRole("list", { name: "Coverage summary" }),
    );
    expect(
      summary.getAllByRole("listitem").map((item) => item.textContent),
    ).toEqual(["1 Local only", "1 Verified S3", "1 No backups", "1 Uncertain"]);

    expect(serviceRow(panel, "local-db").getByText("Local only")).toBeVisible();
    expect(serviceRow(panel, "new-db").getByText("No backups")).toBeVisible();
    expect(
      serviceRow(panel, "unverified-db").getByText("Uncertain"),
    ).toBeVisible();
    const forgejo = serviceRow(panel, "forgejo-db");
    expect(forgejo.getByRole("link", { name: "forgejo-db" })).toHaveAttribute(
      "href",
      "/workspace/w/services/forgejo-db?tab=backups",
    );
    expect(forgejo.getByText("Verified S3")).toBeVisible();
    expect(
      forgejo.getByText("Last verified S3 copy").querySelector("time"),
    ).toHaveAttribute("datetime", verification);
    expect(
      forgejo.getByText("Newer local copy").querySelector("time"),
    ).toHaveAttribute("datetime", newerLocal);
    expect(
      panel.getByText(/not physical host separation or recoverability/),
    ).toBeVisible();
  });

  it("reports unknown evidence when history is truncated without discarding a visible verified copy", () => {
    state.next = "cursor";
    const panel = renderCoverage();
    for (const name of ["local-db", "new-db"]) {
      const row = serviceRow(panel, name);
      expect(row.getByText("Uncertain")).toBeVisible();
      expect(row.getByText("Unknown (history truncated)")).toBeVisible();
    }
    expect(
      serviceRow(panel, "forgejo-db").getByText("Verified S3"),
    ).toBeVisible();
  });

  it.each([
    [{ allowed: false }, "permission"],
    [{ backupError: new Error("Backup unavailable") }, "could not be loaded"],
    [
      { serviceError: new Error("Services unavailable") },
      "could not be loaded",
    ],
  ])(
    "does not use cached data when access or loading fails (%#)",
    (update, reason) => {
      Object.assign(state, update);
      const panel = renderCoverage();
      expect(panel.getByRole("status")).toHaveTextContent(
        "Coverage unavailable.",
      );
      expect(panel.getByRole("status")).toHaveTextContent(reason);
      expect(panel.queryByRole("list")).not.toBeInTheDocument();
      expect(panel.queryByRole("link")).not.toBeInTheDocument();
    },
  );

  it("explains the empty persistent service list", () => {
    state.empty = true;
    const panel = renderCoverage();
    expect(
      panel.getByText(/No services with persistent storage/),
    ).toBeVisible();
    expect(panel.queryByRole("link")).not.toBeInTheDocument();
  });
});
