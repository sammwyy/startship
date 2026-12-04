import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "../services/api";
import {
  BackupsPanel,
  PolicyEditor,
  RestoresPanel,
  destinationBody,
  scheduleLabel,
  type BackupPermissions,
} from "./BackupsPanel";
import type {
  BackupDestination,
  BackupRun,
  Backups,
  BackupTarget,
  RestoreRun,
  Service,
} from "../services/types";
vi.mock("../services/api", () => ({ request: vi.fn(), remove: vi.fn() }));
vi.mock("../providers/LiveProvider", () => ({
  useLiveSubscription: () => undefined,
}));
vi.mock("../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => true }),
}));
const ui = vi.hoisted(() => ({
  notify: vi.fn(),
  run: (action: () => Promise<unknown>) => void action(),
  dialog: vi.fn(),
}));
vi.mock("../providers/UIProvider", () => ({ useUI: () => ui }));
const all: BackupPermissions = {
  view: true,
  manage: true,
  destinations: true,
  restore: true,
  download: true,
};
const service = {
  id: "s",
  name: "db",
  engine: "postgresql",
  version: "17",
  volume_id: "v",
  status: "running",
} as Service;
const destination = {
  id: "d",
  workspace_id: "w",
  name: "offsite",
  kind: "s3",
  config: { path: "", endpoint: "https://s3.example.com", bucket: "b" },
  has_credentials: true,
  enabled: true,
  verified_at: "2026-11-18T02:00:00Z",
  last_error: "",
  created_at: "2026-11-01T00:00:00Z",
  off_host: true,
  backups: 1,
} as BackupDestination;
const run = {
  id: "r",
  workspace_id: "w",
  destination_id: "d",
  destination_name: "offsite",
  destination_kind: "s3",
  target_id: "t",
  target: {
    kind: "managed_service",
    resource_id: "s",
    name: "db",
    engine: "postgresql",
    engine_version: "17",
  },
  trigger: "schedule",
  state: "completed",
  digest: "sha256:abcdef0123456789",
  size_bytes: 2048,
  pinned: false,
  created_at: "2026-11-18T03:00:00Z",
  verified_at: "2026-11-18T03:00:05Z",
  attempt: 1,
  error: "",
  error_code: "",
  stale: false,
} as BackupRun;
let data: Backups;
let restores: RestoreRun[];
beforeAll(() => {
  for (const method of ["showPopover", "hidePopover"])
    Object.defineProperty(HTMLElement.prototype, method, {
      configurable: true,
      value: vi.fn(),
    });
});
beforeEach(() => {
  data = { destinations: [destination], targets: [], runs: [run], next: "" };
  restores = [];
  vi.mocked(request).mockReset();
  vi.mocked(request).mockImplementation(async (path) => {
    if (path === "workspaces/w/backups") return data;
    if (path === "workspaces/w/restores") return { restores };
    if (path === "workspaces/w/backup-targets") return { id: "t" };
    return {};
  });
  ui.dialog.mockReset();
  ui.notify.mockReset();
});
const wrap = (node: React.ReactNode) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>{node}</MemoryRouter>
    </QueryClientProvider>,
  );

describe("BackupsPanel", () => {
  it("lists verified backups and restores into the chosen service", async () => {
    data.targets = [
      { id: "t", resource_id: "s", kind: "managed_service" } as BackupTarget,
    ];
    wrap(
      <BackupsPanel
        workspaceId="w"
        services={[service]}
        service={service}
        perms={all}
      />,
    );
    expect(
      await screen.findByText(/offsite · 2.0 KB · abcdef012345/),
    ).toBeInTheDocument();
    expect(screen.getByText(/Verified/)).toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: /Download backup/ }),
    ).toHaveAttribute("href", "/api/workspaces/w/backup-runs/r/download");
    await userEvent.click(
      screen.getByRole("button", { name: /Restore backup/ }),
    );
    const form = new FormData();
    form.set("service_id", "s");
    await ui.dialog.mock.calls[0][0].onSubmit(form);
    expect(request).toHaveBeenCalledWith("workspaces/w/restores", {
      backup_id: "r",
      service_id: "s",
    });
  });
  it("hides download and restore without permission", async () => {
    wrap(
      <BackupsPanel
        workspaceId="w"
        services={[service]}
        perms={{ ...all, download: false, restore: false }}
      />,
    );
    await screen.findByText(/abcdef012345/);
    expect(screen.getByRole("link", { name: "db" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Download/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Restore backup/ })).toBeNull();
  });
  it("creates the target and queues a backup to the only destination", async () => {
    data.runs = [];
    wrap(
      <BackupsPanel
        workspaceId="w"
        services={[service]}
        service={service}
        perms={all}
      />,
    );
    await userEvent.click(
      await screen.findByRole("button", { name: "Back up now" }),
    );
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/w/backup-targets/t/runs",
        {
          destination_id: "d",
        },
      ),
    );
    expect(request).toHaveBeenCalledWith("workspaces/w/backup-targets", {
      kind: "managed_service",
      resource_id: "s",
    });
  });

  it("does not link services that are missing from the workspace", async () => {
    wrap(<BackupsPanel workspaceId="w" services={[]} perms={all} />);
    expect(await screen.findByText("db")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "db" })).toBeNull();
  });
});

describe("RestoresPanel", () => {
  it("asks to keep or roll back a restore awaiting confirmation", async () => {
    restores = [
      {
        id: "x",
        state: "completed",
        awaiting_confirmation: true,
        created_at: "2026-11-18T04:00:00Z",
        target: {
          service_id: "s",
          service_name: "db",
          engine: "postgresql",
          version: "17",
          was_running: true,
        },
        error: "",
      } as RestoreRun,
    ];
    wrap(<RestoresPanel workspaceId="w" perms={all} />);
    await userEvent.click(await screen.findByRole("button", { name: "Keep" }));
    await ui.dialog.mock.calls[0][0].onSubmit(new FormData());
    expect(request).toHaveBeenCalledWith("workspaces/w/restores/x/confirm", {});
    expect(
      screen.getByRole("button", { name: "Roll back" }),
    ).toBeInTheDocument();
  });
});

describe("PolicyEditor", () => {
  it("uses stopped consistency for a service pinned to an agent", async () => {
    data.runs = [];
    wrap(
      <PolicyEditor
        workspaceId="w"
        service={{ ...service, node_id: "agent" }}
      />,
    );
    expect(
      await screen.findByRole("button", { name: "Stop while copying" }),
    ).toHaveAttribute("aria-pressed", "true");
    expect(
      screen.queryByRole("button", { name: "Pause while copying" }),
    ).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save policy" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/w/backup-targets/t/policy",
        expect.objectContaining({ consistency: "stopped" }),
        "PUT",
      ),
    );
  });
  it("saves a policy for a service without a target yet", async () => {
    data.runs = [];
    wrap(<PolicyEditor workspaceId="w" service={service} />);
    await userEvent.click(
      await screen.findByRole("button", { name: "Save policy" }),
    );
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "workspaces/w/backup-targets/t/policy",
        expect.objectContaining({
          destination_id: "d",
          schedule: "0 3 * * *",
          keep_count: 7,
          keep_days: 30,
          consistency: "paused",
        }),
        "PUT",
      ),
    );
  });
});

describe("helpers", () => {
  it("labels schedules", () => {
    expect(scheduleLabel(null)).toBe("Not scheduled");
    expect(
      scheduleLabel({
        enabled: true,
        schedule: "0 3 * * *",
        timezone: "UTC",
      } as never),
    ).toBe("Daily at 03:00 · UTC");
  });
  it("only sends credentials when they are entered", () => {
    const form = new FormData();
    for (const [k, v] of Object.entries({
      name: "offsite",
      kind: "s3",
      endpoint: "https://s3.example.com",
      bucket: "b",
      access_key_id: "",
      secret_access_key: "",
    }))
      form.set(k, v);
    expect(destinationBody(form, destination)).not.toHaveProperty(
      "credentials",
    );
    form.set("access_key_id", "AK");
    form.set("secret_access_key", "SK");
    expect(destinationBody(form)).toMatchObject({
      kind: "s3",
      credentials: { access_key_id: "AK", secret_access_key: "SK" },
    });
  });
});
