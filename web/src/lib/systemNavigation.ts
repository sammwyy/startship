interface SystemSection {
  path: string;
  label: string;
  icon: string;
  description?: string;
  permission?: string;
  admin?: boolean;
  keywords?: string;
}

interface SystemGroup {
  label: string;
  sections: SystemSection[];
}

const groups: SystemGroup[] = [
  {
    label: "System",
    sections: [
      {
        path: "overview",
        label: "Overview",
        icon: "grid",
        description:
          "Monitor host capacity, Docker storage, and running workloads.",
        keywords: "general system settings host telemetry",
      },
    ],
  },
  {
    label: "Platform",
    sections: [
      {
        path: "nodes",
        label: "Nodes",
        icon: "server",
        description: "Manage local and remote execution capacity.",
        permission: "nodes.view",
      },
      {
        path: "network",
        label: "Network",
        icon: "share",
        description:
          "Configure dashboard access and public HTTP and HTTPS listeners.",
        keywords: "router dashboard listen ports domain trusted proxies",
      },
      {
        path: "observability",
        label: "Observability",
        icon: "activity",
        description: "Configure platform-wide retention and telemetry export.",
        permission: "system.observability.manage",
        keywords: "retention metrics logs OTLP export",
      },
      {
        path: "updates",
        label: "Updates",
        icon: "server",
        description: "Check for and install Startship releases.",
      },
      {
        path: "migrations",
        label: "Migrations",
        icon: "download",
        description:
          "Import projects, services, volumes, domains, and logs from Openship, Dokploy, or Coolify.",
        admin: true,
      },
    ],
  },
  {
    label: "Security",
    sections: [
      {
        path: "host-firewall",
        label: "Host firewall",
        icon: "shield",
        description:
          "Filter IP addresses and ports on the server itself, across all workspaces.",
        permission: "network.firewall",
        keywords: "network firewall IP CIDR packet filter ports",
      },
      {
        path: "policies",
        label: "Policies",
        icon: "shield-check",
        description: "Platform-wide Git source and domain security policies.",
        admin: true,
      },
    ],
  },
  {
    label: "Access",
    sections: [
      {
        path: "users",
        label: "Users",
        icon: "user",
        permission: "users.manage",
      },
      { path: "roles", label: "Roles", icon: "shield" },
      {
        path: "audit",
        label: "Audit log",
        icon: "history",
        permission: "audit.view",
      },
    ],
  },
  {
    label: "Integrations",
    sections: [
      {
        path: "github",
        label: "GitHub App",
        icon: "github",
        description:
          "Register the GitHub App that workspaces use to connect repositories.",
        admin: true,
      },
    ],
  },
  {
    label: "Preferences",
    sections: [
      {
        path: "appearance",
        label: "Appearance",
        icon: "sun",
        description: "Change the dashboard theme for this browser.",
      },
    ],
  },
];

export function systemSection(path: string | undefined) {
  return groups
    .flatMap(({ sections }) => sections)
    .find((section) => section.path === path);
}

export function systemNavigation(
  can: (permission: string) => boolean,
  platformAdmin: boolean,
) {
  return groups
    .map(({ label, sections }) => ({
      label,
      sections: sections.filter(
        ({ admin, permission }) =>
          (!admin || platformAdmin) && (!permission || can(permission)),
      ),
    }))
    .filter(({ sections }) => sections.length > 0);
}
