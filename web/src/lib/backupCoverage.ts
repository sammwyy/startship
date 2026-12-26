import type { BackupRun, Backups, Service } from "../services/types";

export type CoverageStatus =
  "local_only" | "verified_s3" | "missing" | "uncertain";

export interface ServiceBackupCoverage {
  service: Service;
  status: CoverageStatus;
  latestVerifiedS3?: BackupRun & { verified_at: string };
  latestLocal?: BackupRun;
  newerLocalAfterVerifiedS3: boolean;
  detail?: string;
}

export type WorkspaceBackupCoverage =
  | { accessible: false; reason: string }
  | {
      accessible: true;
      services: ServiceBackupCoverage[];
      counts: Record<CoverageStatus, number>;
      truncated: boolean;
    };

const priority: Record<CoverageStatus, number> = {
  local_only: 0,
  missing: 1,
  uncertain: 2,
  verified_s3: 3,
};

const newer = (run: BackupRun, latest?: BackupRun) =>
  !latest || Date.parse(run.created_at) > Date.parse(latest.created_at);

export function computeWorkspaceBackupCoverage(
  services: Service[],
  backups: Backups | undefined,
  { canView, error }: { canView: boolean; error?: unknown },
): WorkspaceBackupCoverage {
  if (!canView)
    return {
      accessible: false,
      reason: "You don’t have permission to view backup history.",
    };
  if (error || !backups)
    return {
      accessible: false,
      reason: error
        ? "Service or backup data could not be loaded."
        : "Service and backup data are not yet available.",
    };

  const truncated = Boolean(backups.next);
  const counts: Record<CoverageStatus, number> = {
    local_only: 0,
    verified_s3: 0,
    missing: 0,
    uncertain: 0,
  };
  const rows = services
    .filter((s) => s.volume_id)
    .map((service) => {
      const target = backups.targets.find(
        (t) => t.kind === "managed_service" && t.resource_id === service.id,
      );
      let latestLocal: ServiceBackupCoverage["latestLocal"],
        latestVerifiedS3: ServiceBackupCoverage["latestVerifiedS3"];
      const details = new Set<string>();
      for (const run of backups.runs) {
        if (
          run.state !== "completed" ||
          !(
            (run.target?.kind === "managed_service" &&
              run.target.resource_id === service.id) ||
            (target && run.target_id === target.id)
          )
        )
          continue;
        if (run.destination_kind === "local") {
          if (newer(run, latestLocal)) latestLocal = run;
        } else if (run.destination_kind === "s3") {
          if (run.error_code === "verify_failed")
            details.add("S3 verification failed.");
          else if (!run.verified_at)
            details.add("An S3 copy was not verified.");
          else if (newer(run, latestVerifiedS3))
            latestVerifiedS3 = { ...run, verified_at: run.verified_at };
        } else {
          details.add("A completed copy has an unknown destination.");
        }
      }
      const status: CoverageStatus = latestVerifiedS3
        ? "verified_s3"
        : truncated || details.size
          ? "uncertain"
          : latestLocal
            ? "local_only"
            : "missing";
      if (truncated && !latestVerifiedS3)
        details.add("Older runs are not shown.");
      counts[status]++;
      return {
        service,
        status,
        latestLocal,
        latestVerifiedS3,
        newerLocalAfterVerifiedS3: Boolean(
          latestLocal &&
          latestVerifiedS3 &&
          newer(latestLocal, latestVerifiedS3),
        ),
        detail: status === "uncertain" ? [...details].join(" ") : undefined,
      };
    });
  rows.sort(
    (a, b) =>
      priority[a.status] - priority[b.status] ||
      a.service.name.localeCompare(b.service.name),
  );
  return { accessible: true, services: rows, counts, truncated };
}
