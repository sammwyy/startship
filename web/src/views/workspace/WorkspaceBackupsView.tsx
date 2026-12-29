import { Link, useParams } from "react-router-dom";
import { useDashboard } from "../../layouts/DashboardLayout";
import { useBackups, useServices } from "../../services/services";
import { Heading } from "../../components/Heading";
import { EngineIcon } from "../../components/EngineIcon";
import { Icon } from "../../components/Icon";
import { ErrorMessage } from "../../components/ui";
import {
  computeWorkspaceBackupCoverage,
  type CoverageStatus,
  type WorkspaceBackupCoverage,
} from "../../lib/backupCoverage";
import {
  BackupsPanel,
  DestinationsPanel,
  RestoresPanel,
  scheduleLabel,
  serviceTarget,
  useBackupPermissions,
} from "../../components/BackupsPanel";

const statusLabels: Record<CoverageStatus, string> = {
  local_only: "Local only",
  verified_s3: "Verified S3",
  missing: "No backups",
  uncertain: "Uncertain",
};

function CoverageTime({ value }: { value: string }) {
  return (
    <time dateTime={value}>
      {new Date(value).toLocaleString(undefined, {
        dateStyle: "medium",
        timeStyle: "short",
      })}
    </time>
  );
}

function BackupCoveragePanel({
  workspaceId,
  coverage,
}: {
  workspaceId: string;
  coverage: WorkspaceBackupCoverage;
}) {
  return (
    <section
      className="panel service-panel backup-coverage"
      aria-labelledby="backup-coverage-heading"
    >
      <div className="service-section-head">
        <h2 id="backup-coverage-heading">Backup coverage</h2>
      </div>
      {!coverage.accessible ? (
        <p role="status">Coverage unavailable. {coverage.reason}</p>
      ) : (
        <>
          <ul className="backup-coverage-counts" aria-label="Coverage summary">
            {(Object.keys(statusLabels) as CoverageStatus[]).map((status) => (
              <li className="backup-coverage-pill" key={status}>
                <strong>{coverage.counts[status]}</strong>{" "}
                {statusLabels[status]}
              </li>
            ))}
          </ul>
          {coverage.services.length ? (
            <>
              {coverage.truncated && (
                <p>
                  Only recent runs are shown. Older copies may not be listed.
                </p>
              )}
              <ul className="backup-coverage-list">
                {coverage.services.map(
                  ({
                    service,
                    status,
                    latestVerifiedS3,
                    latestLocal,
                    newerLocalAfterVerifiedS3,
                    detail,
                  }) => (
                    <li className="backup-coverage-row" key={service.id}>
                      <Link
                        to={`/workspace/${workspaceId}/services/${service.id}?tab=backups`}
                      >
                        <EngineIcon engine={service.engine} />
                        <strong>{service.name}</strong>
                      </Link>
                      <span
                        className={`backup-coverage-pill backup-coverage-${status}`}
                      >
                        {statusLabels[status]}
                      </span>
                      <div className="backup-coverage-evidence">
                        {latestVerifiedS3 ? (
                          <span>
                            Last verified S3 copy{" "}
                            <CoverageTime
                              value={latestVerifiedS3.verified_at}
                            />
                          </span>
                        ) : (
                          <span>
                            {coverage.truncated
                              ? "Unknown (history truncated)"
                              : "No verified S3 copy"}
                          </span>
                        )}
                        {newerLocalAfterVerifiedS3 && latestLocal && (
                          <span>
                            Newer local copy{" "}
                            <CoverageTime value={latestLocal.created_at} />
                          </span>
                        )}
                        {detail && <span>{detail}</span>}
                      </div>
                    </li>
                  ),
                )}
              </ul>
              <p className="backup-coverage-note">
                Based on recorded completed runs. S3 verification checks archive
                integrity, not physical host separation or recoverability.
              </p>
            </>
          ) : (
            <p>No services with persistent storage in this workspace.</p>
          )}
        </>
      )}
    </section>
  );
}

export function WorkspaceBackupsView() {
  const id = useParams().workspaceId!,
    { workspace } = useDashboard(),
    perms = useBackupPermissions(workspace),
    services = useServices(id),
    backups = useBackups(id);
  const persistent = (services.data?.services || []).filter((s) => s.volume_id),
    targets = backups.data?.targets || [];
  const coverage = computeWorkspaceBackupCoverage(
    services.data?.services || [],
    services.data ? backups.data : undefined,
    {
      canView: perms.view,
      error:
        services.error ||
        services.liveError ||
        backups.error ||
        backups.liveError,
    },
  );
  return (
    <div className="services-page">
      <Heading
        title="Backups"
        kicker={workspace?.name}
        subtitle="Recorded backup copies of your persistent service volumes across local and S3 destinations."
      />
      <ErrorMessage error={services.error || services.liveError} />
      <div className="service-detail-grid backups-layout">
        <div className="service-detail-main backup-panel-stack">
          <RestoresPanel workspaceId={id} perms={perms} />
          <BackupCoveragePanel workspaceId={id} coverage={coverage} />
          <BackupsPanel
            workspaceId={id}
            services={services.data?.services || []}
            perms={perms}
          />
        </div>
        <aside>
          <DestinationsPanel workspaceId={id} perms={perms} />
          <section className="panel service-panel">
            <div className="service-section-head">
              <h2>Policies</h2>
              <Icon name="history" />
            </div>
            {persistent.length ? (
              <ul className="backup-schedules">
                {persistent.map((s) => {
                  const t = serviceTarget(targets, s);
                  return (
                    <li key={s.id}>
                      <Link
                        to={`/workspace/${id}/services/${s.id}?tab=backups`}
                      >
                        <EngineIcon engine={s.engine} />
                        <span>
                          <strong>{s.name}</strong>
                          <span>
                            {scheduleLabel(t?.policy)}
                            {t?.last_success &&
                              ` · last ${new Date(t.last_success).toLocaleDateString(undefined, { month: "short", day: "numeric" })}`}
                            {t?.last_state === "failed" && " · last run failed"}
                          </span>
                        </span>
                      </Link>
                    </li>
                  );
                })}
              </ul>
            ) : (
              <p>
                Services with persistent storage appear here. In-memory services
                have nothing to back up.
              </p>
            )}
          </section>
        </aside>
      </div>
    </div>
  );
}
