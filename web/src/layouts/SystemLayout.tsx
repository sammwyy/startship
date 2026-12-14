import type { ComponentProps, ReactNode } from "react";
import { Link, Outlet, useMatch } from "react-router-dom";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";
import { systemSection } from "../lib/systemNavigation";
import { useSession } from "../providers/SessionProvider";
import { useDashboard } from "./DashboardLayout";

export function SystemLayout() {
  const match = useMatch("/system/:section/*");
  const section = systemSection(match?.params.section?.toLowerCase());
  const { workspace } = useDashboard();
  const { can } = useSession();
  const workspaceFirewall =
    section?.path === "host-firewall" &&
    can("network.firewall") &&
    workspace &&
    can("firewall.view", workspace)
      ? `/workspace/${workspace.id}/firewall`
      : undefined;
  return (
    <SystemPage
      title={section?.label || "System settings"}
      subtitle={section?.description}
      actions={
        workspaceFirewall && (
          <Link className="button" to={workspaceFirewall}>
            Workspace firewall
          </Link>
        )
      }
    >
      <Outlet />
    </SystemPage>
  );
}

export function SystemPage({
  children,
  ...heading
}: Omit<ComponentProps<typeof Heading>, "kicker"> & { children: ReactNode }) {
  return (
    <div className="system-page">
      <Heading
        kicker="System"
        avatar={
          <span className="system-heading-icon">
            <Icon name="settings" />
          </span>
        }
        {...heading}
      />
      {children}
    </div>
  );
}
