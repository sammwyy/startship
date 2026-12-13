import { ObservabilitySettings } from "../components/ObservabilitySettings";
import { Empty, ThemeButton } from "../components/ui";
import { useSession } from "../providers/SessionProvider";
import { DashboardListenPanel } from "./DashboardListenPanel";
import { HostTelemetryPanel } from "./HostTelemetryPanel";
import { RouterPanel } from "./RouterPanel";

export function SystemOverviewView() {
  const { user } = useSession();
  return user?.platform_admin ? (
    <HostTelemetryPanel />
  ) : (
    <Empty title="Host telemetry is restricted">
      Only Platform Admins can view host telemetry.
    </Empty>
  );
}

export function SystemObservabilityView() {
  const { can } = useSession();
  return can("system.observability.manage") ? (
    <ObservabilitySettings />
  ) : (
    <Empty title="Observability access required">
      You do not have permission to manage platform observability.
    </Empty>
  );
}

export function SystemNetworkView() {
  return (
    <div className="node-settings">
      <DashboardListenPanel />
      <RouterPanel />
    </div>
  );
}

export function SystemAppearanceView() {
  return (
    <section className="panel panel-pad" aria-labelledby="appearance-title">
      <div className="section-head">
        <div>
          <h2 id="appearance-title">Dashboard theme</h2>
          <p className="small muted">Switch between light and dark mode.</p>
        </div>
        <ThemeButton />
      </div>
    </section>
  );
}
