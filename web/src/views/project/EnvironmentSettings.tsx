import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { DeploymentEnvironment } from "../../services/types";
import { MaintenanceCard } from "./MaintenanceCard";
import { ProtectionCard } from "./ProtectionCard";
import { PlacementPanel } from "../../components/PlacementPanel";
import { EnvironmentTargetForm } from "./EnvironmentTargetForm";

export function EnvironmentSettings({
  environment,
  path,
  onSave: changed,
}: {
  environment: DeploymentEnvironment;
  path: string;
  onSave: (message: string) => Promise<void>;
}) {
  const { project, routes } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const manage = can("environments.manage", project);
  return (
    <>
      {project.workspace_id && can("placement.manage", project) && (
        <PlacementPanel
          key={path}
          path={path}
          workspace={project.workspace_id}
          editable={can("project.settings", project)}
        />
      )}
      <EnvironmentTargetForm
        key={`${environment.id}:${environment.version}`}
        environment={environment}
        editable={manage}
        onSave={async (settings) => {
          await request(path, settings, "PATCH");
          await changed("Environment settings saved");
        }}
        onArchive={
          !environment.production && manage
            ? () =>
                ui.run(async () => {
                  if (
                    !window.confirm(
                      "Archive this environment? Existing release history is retained.",
                    )
                  )
                    return;
                  await request(path, undefined, "DELETE");
                  await changed("Environment archived");
                })
            : undefined
        }
      />
      <ProtectionCard
        key={environment.id}
        projectId={project.id}
        environmentPath={path}
        environmentName={environment.name}
        onSave={changed}
      />
      <MaintenanceCard
        key={`${environment.id}:maintenance:${environment.version}`}
        path={path}
        environment={environment}
        host={routes?.[0]?.host}
        editable={manage}
        onSave={changed}
      />
    </>
  );
}
