import {
  Fragment,
  Suspense,
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";
import {
  Link,
  NavLink,
  Outlet,
  useLocation,
  useMatch,
  useNavigate,
} from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { queries } from "../services/queries";
import { request } from "../services/api";
import type { Project, Workspace } from "../services/types";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { projectSections, text } from "../lib/project";
import { systemNavigation } from "../lib/systemNavigation";
import { Icon } from "../components/Icon";
import { WorkspaceAvatar } from "../components/WorkspaceAvatar";
import { ProjectIcon } from "../components/ProjectIcon";
import { Badge, Field, Loading, ThemeButton } from "../components/ui";
import { Popover } from "../components/Popover";
import { ProjectLoading } from "../components/ProjectLoading";
import { Skeleton } from "../components/Skeleton";
import { SystemUpdateLink } from "../components/SystemUpdateLink";
import { useLiveSubscription } from "../providers/LiveProvider";
import {
  CommandPalette,
  commandKeyShortcuts,
  commandShortcut,
} from "../components/CommandPalette";

interface DashboardContext {
  workspace?: Workspace;
  workspaces: Workspace[];
  workspacesPending: boolean;
  workspacesError?: Error | null;
  project?: Project;
}
const Context = createContext<DashboardContext>({
  workspaces: [],
  workspacesPending: false,
});
export const useDashboard = () => useContext(Context);

export function DashboardLayout() {
  const { user, can, logout } = useSession();
  const ui = useUI(),
    client = useQueryClient(),
    navigate = useNavigate(),
    location = useLocation();
  const projectMatch = useMatch("/project/:projectId/*"),
    workspaceMatch = useMatch("/workspace/:workspaceId/*"),
    systemMatch = useMatch("/system/*");
  const {
    data: workspaces = [],
    isPending: workspacesPending,
    error: workspacesError,
  } = useQuery(queries.workspaces());
  const projectId = projectMatch?.params.projectId;
  const projectSection = projectMatch?.params["*"]?.split("/")[0] || "overview";
  const { data: project, isPending: projectPending } = useQuery({
    ...queries.project(projectId || ""),
    enabled: !!projectId,
  });
  const { data: environments } = useQuery({
    ...queries.environments(projectId || ""),
    enabled: !!projectId && !!project && can("traffic.view", project),
  });
  useLiveSubscription(
    projectId ? { topic: "project", project_id: projectId } : null,
  );
  useLiveSubscription({ topic: "system_update" });
  useLiveSubscription({ topic: "workspaces" });
  const [collapsed, setCollapsed] = useState(
    () => localStorage.getItem("startship-sidebar-collapsed") === "true",
  );
  const drawer = useRef<HTMLDialogElement>(null);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const matchedWorkspace = workspaces.find(
    (w) =>
      w.id ===
      (projectId ? project?.workspace_id : workspaceMatch?.params.workspaceId),
  );
  const workspace = projectId
    ? matchedWorkspace
    : matchedWorkspace ||
      workspaces.find((w) => w.id === localStorage.getItem("workspace")) ||
      workspaces[0];
  useEffect(() => {
    if (workspace) localStorage.setItem("workspace", workspace.id);
  }, [workspace]);
  useEffect(() => {
    ui.setNavigation(false);
  }, [location.pathname]); // Close mobile navigation after a route change.
  useEffect(() => {
    if (!ui.navigationOpen) {
      drawer.current?.close();
      return;
    }
    const desktop = window.matchMedia?.("(min-width: 761px)");
    if (desktop?.matches) {
      ui.setNavigation(false);
      return;
    }
    const closeOnDesktop = ({ matches }: MediaQueryListEvent) => {
      if (matches) ui.setNavigation(false);
    };
    desktop?.addEventListener("change", closeOnDesktop);
    drawer.current?.showModal();
    return () => desktop?.removeEventListener("change", closeOnDesktop);
  }, [ui.navigationOpen, ui.setNavigation]);
  function createWorkspace() {
    ui.dialog({
      title: "Create workspace",
      description: "A home for your projects.",
      submit: "Create workspace",
      fields: <Field label="Workspace name" name="name" required />,
      onSubmit: async (form) => {
        const w = await request<Workspace>("workspaces", {
          name: text(form, "name"),
        });
        await client.invalidateQueries(queries.workspaces());
        navigate(`/workspace/${w.id}`);
        ui.notify("Workspace created");
      },
    });
  }
  const workspaceId = project?.workspace_id ?? workspace?.id;
  const url = workspaceId ? `/workspace/${workspaceId}` : "/workspaces";
  const accountName = user?.display_name || user?.username || "Account";
  const systemGroups = systemMatch
    ? systemNavigation(can, !!user?.platform_admin)
    : [];
  const systemHost = systemMatch ? window.location.hostname : "";
  const navLink = (to: string, name: string, shape: string, end = false) => (
    <NavLink key={to} to={to} end={end} aria-label={name} title={name}>
      <Icon name={shape} />
      <span>{name}</span>
    </NavLink>
  );
  const sidebar = (mobile: boolean) => (
    <aside
      className={systemMatch ? "sidebar sidebar-system" : "sidebar"}
      aria-label={mobile ? "Mobile dashboard sidebar" : "Dashboard sidebar"}
    >
      <div className="sidebar-top">
        {(mobile || !collapsed) && (
          <Link to={url} className="dashboard-brand" aria-label="Startship" />
        )}
        {!mobile && (
          <button
            type="button"
            className="icon-button sidebar-fold"
            aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
            aria-expanded={!collapsed}
            onClick={() => {
              setCollapsed(!collapsed);
              localStorage.setItem(
                "startship-sidebar-collapsed",
                String(!collapsed),
              );
            }}
          >
            <Icon name="sidebar" />
          </button>
        )}
        <button
          className="icon-button mobile-only"
          aria-label="Close navigation"
          onClick={() => ui.setNavigation(false)}
        >
          <Icon name="close" />
        </button>
      </div>
      <div className="sidebar-context-row">
        {systemMatch ? (
          <div
            className="sidebar-mode"
            title={
              systemHost ? `System settings: ${systemHost}` : "System settings"
            }
          >
            <span className="sidebar-mode-icon">
              <Icon name="settings" />
            </span>
            <span className="sidebar-mode-copy">
              <span className="sidebar-mode-title">
                System<span className="sidebar-mode-long"> settings</span>
              </span>
              {systemHost && (
                <span className="sidebar-mode-detail">{systemHost}</span>
              )}
            </span>
          </div>
        ) : projectId ? (
          <div
            className="sidebar-mode"
            title={project ? `Project: ${project.name}` : "Project"}
          >
            <span className="sidebar-mode-icon">
              {project ? (
                <ProjectIcon project={project} fallback="box" />
              ) : (
                <Icon name="box" />
              )}
            </span>
            <span className="sidebar-mode-copy">
              <span className="sidebar-mode-title">Project</span>
              <span className="sidebar-mode-detail">
                {project ? (
                  project.name
                ) : projectPending ? (
                  <span role="status" aria-label="Loading project name">
                    <Skeleton width="5.5rem" />
                  </span>
                ) : (
                  "Project unavailable"
                )}
              </span>
            </span>
          </div>
        ) : (
          <Popover
            id={`workspace-menu-${mobile}`}
            className="sidebar-selector workspace-selector sidebar-mode"
            label={`Workspace: ${workspace?.name || "Choose workspace"}`}
            trigger={
              <>
                <WorkspaceAvatar
                  workspace={workspace}
                  className="workspace-initial"
                  fallback="initial"
                  ariaHidden
                />
                <span className="sidebar-mode-copy">
                  <span className="sidebar-mode-title">Workspace</span>
                  <span className="sidebar-mode-detail">
                    {workspace?.name || "Choose workspace"}
                  </span>
                </span>
                <Icon name="chevron" />
              </>
            }
          >
            <div className="menu-caption">Switch workspace</div>
            <div className="workspace-options">
              {workspaces.map((w) => (
                <Link
                  key={w.id}
                  to={`/workspace/${w.id}`}
                  aria-current={w.id === workspace?.id ? "true" : undefined}
                >
                  <WorkspaceAvatar
                    workspace={w}
                    className="workspace-initial"
                    fallback="initial"
                    ariaHidden
                  />
                  <span>{w.name}</span>
                  {w.id === workspace?.id && (
                    <small className="current-workspace">Current</small>
                  )}
                </Link>
              ))}
            </div>
            <div className="menu-divider" />
            {can("workspaces.create") && (
              <button onClick={createWorkspace}>
                <Icon name="plus" />
                Create workspace
              </button>
            )}
            <Link to="/workspaces">
              <Icon name="layers" />
              Manage workspaces
            </Link>
          </Popover>
        )}
        <button
          type="button"
          className="icon-button command-trigger"
          aria-label="Open command palette"
          aria-haspopup="dialog"
          aria-keyshortcuts={commandKeyShortcuts}
          title={`Open command palette (${commandShortcut})`}
          onClick={() => setPaletteOpen(true)}
        >
          <Icon name="search" />
        </button>
      </div>
      <div className="sidebar-body">
        <nav
          className="sidebar-nav"
          aria-label={
            systemMatch
              ? "System navigation"
              : projectMatch
                ? "Project navigation"
                : "Workspace navigation"
          }
        >
          {systemMatch ? (
            <>
              {navLink(url, "Back to workspace", "back", true)}
              {systemGroups.map(({ label, sections }) => (
                <Fragment key={label}>
                  <div className="sidebar-caption">{label}</div>
                  {sections.map(({ path, label, icon }) =>
                    navLink(`/system/${path}`, label, icon),
                  )}
                </Fragment>
              ))}
            </>
          ) : projectId ? (
            <>
              {navLink(url, "Back to workspace", "back", true)}
              <div className="sidebar-project">
                {project ? (
                  <>
                    {project.sleeping && <Badge status="sleeping" />}
                    <Link
                      className="sidebar-source"
                      to={`/project/${projectId}/source`}
                      title={
                        project.source_archive ||
                        project.branch ||
                        "Connect source"
                      }
                    >
                      <Icon
                        name={
                          project.source_archive
                            ? "archive"
                            : project.github
                              ? "github"
                              : "branch"
                        }
                      />
                      <span>
                        {project.source_archive ||
                          (project.git_url
                            ? project.branch || "main"
                            : "Connect source")}
                      </span>
                    </Link>
                  </>
                ) : (
                  projectPending && (
                    <div
                      className="sidebar-source sidebar-source-placeholder"
                      aria-hidden="true"
                    >
                      <Icon name="branch" />
                      <Skeleton width="3.5rem" height="0.55rem" />
                    </div>
                  )
                )}
              </div>
              {projectSections.map(([section, label, icon]) => (
                <Fragment key={section}>
                  {section === "overview" && (
                    <div className="sidebar-caption">Project</div>
                  )}
                  {section === "connections" && (
                    <div className="sidebar-caption">Resources</div>
                  )}
                  {section === "traffic" && (
                    <div className="sidebar-caption">Observability</div>
                  )}
                  {section === "domains" && (
                    <div className="sidebar-caption">Configuration</div>
                  )}
                  {((section !== "traffic" && section !== "requests") ||
                    (project &&
                      can("traffic.view", project) &&
                      environments?.some(
                        (environment) => environment.traffic_view,
                      ))) &&
                    navLink(`/project/${projectId}/${section}`, label, icon)}
                </Fragment>
              ))}
            </>
          ) : (
            <>
              <div className="sidebar-caption">Workspace</div>
              {navLink(url, "Projects", "grid", true)}
              {workspace && (
                <>
                  {navLink(`${url}/map`, "Map", "pipeline")}
                  {navLink(`${url}/apps`, "Apps", "app")}
                  {navLink(`${url}/services`, "Services", "database")}
                  {can("workspace.manage", workspace) &&
                    navLink(`${url}/env-groups`, "Env Groups", "key")}
                  {can("project.view", workspace) && (
                    <>
                      <div className="sidebar-caption">Workflows</div>
                      {navLink(`${url}/build-bot`, "Build Bot", "pipeline")}
                    </>
                  )}
                  <div className="sidebar-caption">Infrastructure</div>
                  {navLink(`${url}/networks`, "Networks", "share")}
                  {navLink(`${url}/volumes`, "Volumes", "hard-drive")}
                  {navLink(`${url}/backups`, "Backups", "history")}
                  {navLink(`${url}/domains`, "Domains", "globe")}
                  {can("firewall.view", workspace) &&
                    navLink(`${url}/firewall`, "Workspace firewall", "shield")}
                  {navLink(
                    `${url}/certificates`,
                    "Certificates",
                    "shield-check",
                  )}
                  <div className="sidebar-caption">Manage</div>
                  {can("integrations.view", workspace) &&
                    navLink(`${url}/integrations`, "Integrations", "github")}
                  {navLink(`${url}/members`, "Members", "users")}
                  {navLink(`${url}/settings`, "Workspace settings", "settings")}
                </>
              )}
            </>
          )}
        </nav>
      </div>
      <div className="sidebar-bottom">
        <a
          href="https://docs.startship.sh/"
          target="_blank"
          rel="noreferrer"
          className="sidebar-selector"
          aria-label="Documentation"
          title="Documentation"
        >
          <Icon name="book" />
          <span className="selector-name">Documentation</span>
        </a>
        <SystemUpdateLink />
        <Popover
          id={`account-menu-${mobile}`}
          className="sidebar-selector account-selector"
          label={`Account: ${user!.username}`}
          trigger={
            <>
              <span className="avatar">{accountName[0]?.toUpperCase()}</span>
              <span className="selector-name">{accountName}</span>
              <Icon name="chevron" />
            </>
          }
        >
          <div className="menu-caption">
            Signed in as <strong>{user!.username}</strong>
          </div>
          <Link to="/account">
            <Icon name="settings" />
            Account settings
          </Link>
          <ThemeButton />
          <div className="menu-divider" />
          <button onClick={() => ui.run(logout)}>
            <Icon name="logout" />
            Sign out
          </button>
        </Popover>
      </div>
    </aside>
  );
  return (
    <Context.Provider
      value={{
        workspace,
        workspaces,
        workspacesPending,
        workspacesError,
        project,
      }}
    >
      <div
        className={`dashboard sidebar-layout${collapsed ? " sidebar-collapsed" : ""}`}
      >
        <div id="desktop-sidebar">{sidebar(false)}</div>
        <dialog
          id="navigation-drawer"
          ref={drawer}
          aria-label="Navigation"
          onClose={() => ui.setNavigation(false)}
          onClick={(e) => {
            if (e.target === e.currentTarget) ui.setNavigation(false);
          }}
        >
          {ui.navigationOpen && sidebar(true)}
        </dialog>
        <CommandPalette
          open={paletteOpen}
          setOpen={setPaletteOpen}
          workspaces={workspaces}
          workspacesPending={workspacesPending}
          workspacesError={!!workspacesError}
          workspace={workspace}
          project={project}
        />
        <div className="dashboard-body">
          <main className={projectId ? "main project-main" : "main"}>
            <div
              className={`content${/\/(source|environment|pipeline)$/.test(location.pathname) || systemMatch || /^\/workspace\/[^/]+\/settings$/.test(location.pathname) ? " content-compact" : ""}`}
            >
              <Suspense
                fallback={
                  projectId ? (
                    <ProjectLoading
                      section={projectSection}
                      projectName={project?.name}
                      showActivityTabs={
                        !project || can("activity.view", project)
                      }
                      canEditSettings={
                        !project || can("project.settings", project)
                      }
                    />
                  ) : (
                    <Loading
                      layout={
                        workspaceMatch && !workspaceMatch.params["*"]
                          ? "workspace"
                          : "page"
                      }
                    />
                  )
                }
              >
                <Outlet />
              </Suspense>
            </div>
          </main>
        </div>
      </div>
    </Context.Provider>
  );
}
