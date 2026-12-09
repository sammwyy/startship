import { SystemPage } from "../../layouts/SystemLayout";
import { useSession } from "../../providers/SessionProvider";
import { ActivityFeed } from "./ActivityView";
export function AuditView() {
  const { can } = useSession();
  return (
    <SystemPage
      title="Audit log"
      subtitle="Recorded actions across the platform, including workspace and project changes."
    >
      {can("audit.view") ? (
        <ActivityFeed spec={{ topic: "audit_activity" }} />
      ) : (
        <p className="note">
          You do not have permission to view the audit log.
        </p>
      )}
    </SystemPage>
  );
}
