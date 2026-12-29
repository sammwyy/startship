import { describe, expect, it } from "vitest";
import type {
  BackupRun,
  Backups,
  BackupTarget,
  Service,
} from "../services/types";
import { computeWorkspaceBackupCoverage } from "./backupCoverage";

const old = "2026-04-15T12:00:00Z",
  verified = "2026-04-15T12:10:00Z",
  recent = "2026-04-16T12:00:00Z";

function service(id: string, volume_id = `vol-${id}`): Service {
  return {
    id,
    name: id,
    volume_id,
    workspace_id: "workspace",
    engine: "postgresql",
    version: "17",
    config: {},
    external_port: 0,
    status: "running",
    last_error: "",
    container: id,
    created: old,
    updated: old,
    created_by: "user",
  };
}

function run(id: string, fields: Partial<BackupRun> = {}): BackupRun {
  return {
    id,
    workspace_id: "workspace",
    destination_id: "destination",
    destination_name: "destination",
    destination_kind: "local",
    target_id: "",
    target: { kind: "managed_service", resource_id: id, name: id },
    policy_id: "",
    adapter: "volume",
    consistency: "paused",
    verify_mode: "full",
    trigger: "manual",
    state: "completed",
    object_key: id,
    manifest: null,
    digest: "",
    size_bytes: 100,
    pinned: false,
    created_at: old,
    verified_at: null,
    finished_at: old,
    retry_at: null,
    attempt: 1,
    error: "",
    error_code: "",
    actor: "user",
    stale: false,
    ...fields,
  };
}

function target(id: string): BackupTarget {
  return {
    id: `target-${id}`,
    workspace_id: "workspace",
    kind: "managed_service",
    resource_id: id,
    adapter: "volume",
    name: id,
    engine: "postgresql",
    version: "17",
    available: true,
    last_success: old,
    last_state: "completed",
    policy: {
      id: `policy-${id}`,
      target_id: `target-${id}`,
      destination_id: "destination",
      enabled: true,
      schedule: "0 3 * * *",
      timezone: "UTC",
      description: "Daily",
      next_due: recent,
      keep_count: 3,
      keep_days: 30,
      before_deploy: "off",
      consistency: "paused",
      verify_mode: "full",
    },
  };
}

const catalog = (fields: Partial<Backups> = {}): Backups => ({
  destinations: [],
  targets: [],
  runs: [],
  next: "",
  ...fields,
});
const canView = { canView: true };

function compute(services: Service[], backups: Backups) {
  const result = computeWorkspaceBackupCoverage(services, backups, canView);
  if (!result.accessible) throw new Error(result.reason);
  return result;
}

describe("computeWorkspaceBackupCoverage", () => {
  it("sorts persistent services by status and name and counts the evidence", () => {
    const local = run("zelda");
    const s3 = run("forgejo", {
      destination_kind: "s3",
      verified_at: verified,
    });
    const result = compute(
      ["forgejo", "new-db", "zelda", "alpha", "unknown"]
        .map((id) => service(id))
        .concat(service("memory-cache", "")),
      catalog({
        runs: [
          s3,
          local,
          run("alpha"),
          run("unknown", { destination_kind: "" }),
          run("memory-cache"),
        ],
      }),
    );
    expect(result.counts).toEqual({
      local_only: 2,
      missing: 1,
      uncertain: 1,
      verified_s3: 1,
    });
    expect(
      result.services.map(({ service, status }) => [service.id, status]),
    ).toEqual([
      ["alpha", "local_only"],
      ["zelda", "local_only"],
      ["new-db", "missing"],
      ["unknown", "uncertain"],
      ["forgejo", "verified_s3"],
    ]);
    expect(result.services[1].latestLocal).toEqual(local);
    expect(result.services[4].latestVerifiedS3).toEqual(s3);
  });

  it("keeps an older verified S3 copy when a newer local copy exists", () => {
    const s3 = run("db", { destination_kind: "s3", verified_at: verified });
    const recentLocal = run("legacy", {
      created_at: recent,
      target_id: "target-db",
    });
    const result = compute(
      [service("db")],
      catalog({
        targets: [target("db")],
        runs: [
          recentLocal,
          run("db"),
          s3,
          run("db", {
            created_at: "2026-04-14T12:00:00Z",
            destination_kind: "s3",
            verified_at: recent,
          }),
        ],
      }),
    );
    expect(result.services[0]).toMatchObject({
      status: "verified_s3",
      latestVerifiedS3: s3,
      latestLocal: recentLocal,
      newerLocalAfterVerifiedS3: true,
    });
  });

  it("does not count past policy successes or runs that are not completed", () => {
    const result = compute(
      [service("db")],
      catalog({
        targets: [target("db")],
        runs: [
          run("db", { state: "failed", error_code: "verify_failed" }),
          run("db", { state: "verifying", destination_kind: "s3" }),
          run("db", { state: "deleting" }),
        ],
      }),
    );
    expect(result.services[0].status).toBe("missing");
  });

  it("does not conclude that copies are missing or local only from partial history", () => {
    const result = compute(
      ["db", "local", "new-db"].map((id) => service(id)),
      catalog({
        runs: [
          run("local"),
          run("db", { destination_kind: "s3", verified_at: verified }),
        ],
        next: "cursor",
      }),
    );
    expect(result.truncated).toBe(true);
    expect(
      result.services.map(({ status, detail }) => [status, detail]),
    ).toEqual([
      ["uncertain", "Older runs are not shown."],
      ["uncertain", "Older runs are not shown."],
      ["verified_s3", undefined],
    ]);
  });

  it.each([
    [
      "unverified S3",
      { destination_kind: "s3" },
      "An S3 copy was not verified.",
    ],
    [
      "verification failure",
      {
        destination_kind: "s3",
        error_code: "verify_failed",
        verified_at: verified,
      },
      "S3 verification failed.",
    ],
    [
      "unknown kind",
      { destination_kind: "" },
      "A completed copy has an unknown destination.",
    ],
  ] satisfies [string, Partial<BackupRun>, string][])(
    "reports %s as uncertain even with a completed local run",
    (_, fields, detail) => {
      const result = compute(
        [service("db")],
        catalog({ runs: [run("db"), run("db", fields)] }),
      );
      expect(result.services[0]).toMatchObject({ status: "uncertain", detail });
      expect(result.services[0].latestVerifiedS3).toBeUndefined();
    },
  );

  it.each([
    [{ canView: false }, catalog({ runs: [run("db")] }), "permission"],
    [
      { canView: true, error: new Error("offline") },
      catalog(),
      "could not be loaded",
    ],
    [canView, undefined, "not yet available"],
  ] as const)(
    "exposes no coverage for unavailable data (%#)",
    (options, backups, reason) => {
      expect(
        computeWorkspaceBackupCoverage([service("db")], backups, options),
      ).toEqual({ accessible: false, reason: expect.stringContaining(reason) });
    },
  );

  it("returns an empty summary when no services are persistent", () => {
    const result = compute([service("memory-cache", "")], catalog());
    expect(result.services).toEqual([]);
    expect(Object.values(result.counts)).toEqual([0, 0, 0, 0]);
  });
});
