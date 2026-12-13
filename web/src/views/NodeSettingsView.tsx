import { ThemeButton } from "../components/ui";
import { DashboardListenPanel } from "./DashboardListenPanel";
import { RouterPanel } from "./RouterPanel";
import { HostTelemetryPanel } from "./HostTelemetryPanel";
import { useSession } from "../providers/SessionProvider";
import { ObservabilitySettings } from "../components/ObservabilitySettings";

export function NodeSettingsView() {
  const { user } = useSession();
  return (
    <div className="node-settings">
      {user?.platform_admin && <HostTelemetryPanel />}
      {user?.permissions?.includes("system.observability.manage") && (
        <ObservabilitySettings />
      )}
      <DashboardListenPanel />
      <RouterPanel />
      <section className="panel panel-pad" aria-labelledby="appearance-title">
        <div className="section-head">
          <div>
            <h2 id="appearance-title">Dashboard appearance</h2>
            <p className="small muted">
              Choose a light or dark theme for this browser.
            </p>
          </div>
          <ThemeButton />
        </div>
      </section>
    </div>
  );
}
