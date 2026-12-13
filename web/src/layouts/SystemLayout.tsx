import type { ComponentProps, ReactNode } from "react";
import { NavLink, Outlet, useLocation } from "react-router-dom";
import { useSession } from "../providers/SessionProvider";
import { useQuery } from "@tanstack/react-query";
import { queries } from "../services/queries";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";

export function SystemLayout() {
  const pathname = useLocation().pathname;
  if (/\/updates\/?$/i.test(pathname)) {
    return (
      <SystemPage
        title="Updates"
        subtitle="Check for and install Startship releases."
      >
        <Outlet />
      </SystemPage>
    );
  }
  const network = pathname.endsWith("/network-firewall");
  const policies = pathname.endsWith("/policies");
  const migrations = pathname.endsWith("/migrations");
  const github = pathname.endsWith("/github");
  const nodes = pathname.endsWith("/nodes");
  const title = network
    ? "Network firewall"
    : policies
      ? "Policies"
      : github
        ? "GitHub App"
        : migrations
          ? "Migrations"
          : nodes
            ? "Nodes"
            : "Node settings";
  const subtitle = network
    ? "Host-wide packet filtering for IPv4 and IPv6."
    : policies
      ? "Platform-wide Git source and domain security policies."
      : github
        ? "Register the GitHub App that workspaces use to connect repositories."
        : migrations
          ? "Import projects, services, volumes, domains, and logs from Openship, Dokploy, or Coolify."
          : nodes
            ? "Manage local and remote execution capacity."
            : "Manage this Startship installation and your dashboard preferences.";
  return (
    <SystemPage title={title} subtitle={subtitle}>
      <Outlet />
    </SystemPage>
  );
}

export function SystemPage({
  children,
  ...heading
}: Omit<ComponentProps<typeof Heading>, "kicker"> & { children: ReactNode }) {
  const { user, can } = useSession();
  const { data } = useQuery(queries.updates());
  return (
    <>
      <Heading kicker="System" {...heading} />
      <nav
        className="settings-navigation system-navigation"
        aria-label="System navigation"
      >
        <NavLink to="/system" end>
          <Icon name="settings" />
          General
        </NavLink>
        {can("nodes.view") && (
          <NavLink to="/system/nodes">
            <Icon name="server" />
            Nodes
          </NavLink>
        )}
        <NavLink to="/system/updates">
          <Icon name="server" />
          {data?.update_available ? "Update available" : "Updates"}
        </NavLink>
        {can("network.firewall") && (
          <NavLink to="/system/network-firewall">
            <Icon name="shield" />
            Network firewall
          </NavLink>
        )}
        {user?.platform_admin && (
          <NavLink to="/system/policies">
            <Icon name="shield" />
            Policies
          </NavLink>
        )}
        {user?.platform_admin && (
          <NavLink to="/system/github">
            <Icon name="github" />
            GitHub App
          </NavLink>
        )}
        {user?.platform_admin && (
          <NavLink to="/system/migrations">
            <Icon name="download" />
            Migrations
          </NavLink>
        )}
        <NavLink to="/system/roles">
          <Icon name="shield" />
          Roles
        </NavLink>
        {can("users.manage") && (
          <NavLink to="/system/users">
            <Icon name="user" />
            Users
          </NavLink>
        )}
        {can("audit.view") && (
          <NavLink to="/system/audit">
            <Icon name="history" />
            Audit log
          </NavLink>
        )}
      </nav>
      {children}
    </>
  );
}
