import { Link, useParams } from "react-router-dom";
import { useDashboard } from "../../layouts/DashboardLayout";
import { useBackups, useServices } from "../../services/services";
import { Heading } from "../../components/Heading";
import { EngineIcon } from "../../components/EngineIcon";
import { Icon } from "../../components/Icon";
import { ErrorMessage } from "../../components/ui";
import {
  BackupsPanel,
  DestinationsPanel,
  RestoresPanel,
  scheduleLabel,
  serviceTarget,
  useBackupPermissions,
} from "../../components/BackupsPanel";
export function WorkspaceBackupsView() {
  const id = useParams().workspaceId!,
    { workspace } = useDashboard(),
    perms = useBackupPermissions(workspace),
    services = useServices(id),
    backups = useBackups(id);
  const persistent = (services.data?.services || []).filter((s) => s.volume_id),
    targets = backups.data?.targets || [];
  return (
    <div className="services-page">
      <Heading
        title="Backups"
        kicker={workspace?.name}
        subtitle="Verified copies of your service volumes, stored outside this host and restorable on a fresh one."
      />
      <ErrorMessage error={services.error || services.liveError} />
      <div className="service-detail-grid backups-layout">
        <div className="service-detail-main">
          <RestoresPanel workspaceId={id} perms={perms} />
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
