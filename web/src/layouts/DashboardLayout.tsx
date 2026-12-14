import {
  Suspense,
  createContext,
  useContext,
  useEffect,
  useLayoutEffect,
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
import type { Project, SidebarPreferences, Workspace } from "../services/types";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { projectSections, text } from "../lib/project";
import { systemNavigation } from "../lib/systemNavigation";
import { Icon } from "../components/Icon";
import { WorkspaceAvatar } from "../components/WorkspaceAvatar";
import { ProjectIcon } from "../components/ProjectIcon";
import { Badge, Field, Loading, ThemeButton } from "../components/ui";
import { Popover } from "../components/Popover";
import {
  SidebarLink,
  SidebarMenu,
  type SidebarItem,
  type SidebarMenuState,
} from "../components/SidebarItems";
import { ProjectLoading } from "../components/ProjectLoading";
import { Skeleton } from "../components/Skeleton";
import { SystemUpdateLink } from "../components/SystemUpdateLink";
import { useLiveSubscription } from "../providers/LiveProvider";
import {
  CommandPalette,
  commandKeyShortcuts,
  commandShortcut,
} from "../components/CommandPalette";

const noSidebarPreferences: SidebarPreferences = { favorites: [], hidden: [] };
const projectCaptions: Partial<Record<string, string>> = {
  overview: "Project",
  connections: "Resources",
  traffic: "Observability",
  domains: "Configuration",
  settings: "Manage",
};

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
  const dashboardContext = systemMatch
    ? "system"
    : projectMatch
      ? "project"
      : "workspace";
  useLayoutEffect(() => {
    const { dataset } = document.documentElement;
    dataset.dashboardContext = dashboardContext;
    return () => {
      delete dataset.dashboardContext;
    };
  }, [dashboardContext]);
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
  const { data: siblingProjects = [], isLoading: siblingProjectsLoading } =
    useQuery({
      ...queries.projects(project?.workspace_id || ""),
      enabled: !!project?.workspace_id,
      select: (projects) =>
        [...projects].sort((a, b) => a.name.localeCompare(b.name)),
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
  useLiveSubscription({ topic: "account_preferences" });
  const { data: preferences } = useQuery(queries.preferences());
  const sidebarPreferences = preferences?.sidebar ?? noSidebarPreferences;
  const [menu, setMenu] = useState<SidebarMenuState | null>(null);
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
  const groups: { caption: string; items: SidebarItem[] }[] = [];
  if (projectId) {
    const trafficVisible =
      !!project &&
      can("traffic.view", project) &&
      !!environments?.some((environment) => environment.traffic_view);
    for (const [section, name, icon] of projectSections) {
      const caption = projectCaptions[section];
      if (caption) groups.push({ caption, items: [] });
      if ((section === "traffic" || section === "requests") && !trafficVisible)
        continue;
      groups.at(-1)?.items.push({
        key: `project:${section}`,
        to: `/project/${projectId}/${section}`,
        name,
        icon,
      });
    }
  } else if (!systemMatch) {
    const item = (section: string, name: string, icon: string) => ({
      key: `workspace:${section}`,
      to: `${url}/${section}`,
      name,
      icon,
    });
    const root = {
      key: "workspace:projects",
      to: url,
      name: "Projects",
      icon: "grid",
      end: true,
    };
    if (!workspace) groups.push({ caption: "Workspace", items: [root] });
    else
      groups.push(
        {
          caption: "Workspace",
          items: [
            root,
            item("map", "Map", "pipeline"),
            item("apps", "Apps", "app"),
            item("services", "Services", "database"),
            ...(can("workspace.manage", workspace)
              ? [item("env-groups", "Env Groups", "key")]
              : []),
          ],
        },
        {
          caption: "Workflows",
          items: can("project.view", workspace)
            ? [item("build-bot", "Build Bot", "pipeline")]
            : [],
        },
        {
          caption: "Infrastructure",
          items: [
            item("networks", "Networks", "share"),
            item("volumes", "Volumes", "hard-drive"),
            item("backups", "Backups", "history"),
            item("domains", "Domains", "globe"),
            ...(can("firewall.view", workspace)
              ? [item("firewall", "Workspace firewall", "shield")]
              : []),
            item("certificates", "Certificates", "shield-check"),
          ],
        },
        {
          caption: "Manage",
          items: [
            ...(can("integrations.view", workspace)
              ? [item("integrations", "Integrations", "github")]
              : []),
            item("members", "Members", "users"),
            item("settings", "Workspace settings", "settings"),
          ],
        },
      );
  }
  const sidebarItems = new Map(
    groups.flatMap(({ items }) => items).map((item) => [item.key, item]),
  );
  const favoriteKeys = new Set(sidebarPreferences.favorites);
  const hiddenKeys = new Set(sidebarPreferences.hidden);
  const favorites = sidebarPreferences.favorites.flatMap(
    (key) => sidebarItems.get(key) ?? [],
  );
  const hiddenItems = [...sidebarItems.values()].filter((item) =>
    hiddenKeys.has(item.key),
  );
  function saveSidebar(next: SidebarPreferences) {
    const queryKey = queries.preferences().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, { sidebar: next });
    request("me/preferences", { sidebar: next }, "PUT").catch(
      (error: Error) => {
        void client.invalidateQueries({ queryKey, exact: true });
        ui.notify(error.message || "Could not save sidebar preferences");
      },
    );
  }
  function setFavorite(key: string, favorite: boolean) {
    const favorites = sidebarPreferences.favorites.filter((k) => k !== key);
    saveSidebar({
      favorites: favorite ? [...favorites, key] : favorites,
      hidden: sidebarPreferences.hidden.filter((k) => k !== key),
    });
  }
  function setHidden(key: string, hidden: boolean) {
    const rest = sidebarPreferences.hidden.filter((k) => k !== key);
    saveSidebar({
      favorites: sidebarPreferences.favorites.filter((k) => k !== key),
      hidden: hidden ? [...rest, key] : rest,
    });
  }
  // Moves a favorite past its visible neighbor; favorites from the other context keep their places.
  function moveFavorite(key: string, offset: -1 | 1) {
    const index = favorites.findIndex((item) => item.key === key);
    const neighbor = favorites[index + offset];
    if (index < 0 || !neighbor) return;
    saveSidebar({
      ...sidebarPreferences,
      favorites: sidebarPreferences.favorites.map((k) =>
        k === key ? neighbor.key : k === neighbor.key ? key : k,
      ),
    });
  }
  const openMenu =
    (mobile: boolean) =>
    (item: SidebarItem, x: number, y: number, trigger: HTMLElement) =>
      setMenu({ item, x, y, mobile, trigger });
  const sidebarLink = (item: SidebarItem, mobile: boolean) => (
    <SidebarLink key={item.key} item={item} onMenu={openMenu(mobile)} />
  );
  const menuIndex = menu
    ? favorites.findIndex((item) => item.key === menu.item.key)
    : -1;
  const navLink = (to: string, name: string, shape: string, end = false) => (
    <NavLink key={to} to={to} end={end} aria-label={name} title={name}>
      <Icon name={shape} />
      <span>{name}</span>
    </NavLink>
  );
  const customizableNav = (mobile: boolean) => (
    <>
      {favorites.length > 0 && (
        <section className="sidebar-group" aria-label="Favorites">
          <div className="sidebar-caption">Favorites</div>
          {favorites.map((item) => sidebarLink(item, mobile))}
        </section>
      )}
      {groups.map(({ caption, items }) => {
        const visible = items.filter(
          (item) => !favoriteKeys.has(item.key) && !hiddenKeys.has(item.key),
        );
        return (
          visible.length > 0 && (
            <section
              key={caption}
              className="sidebar-group"
              aria-label={caption}
            >
              <div className="sidebar-caption">{caption}</div>
              {visible.map((item) => sidebarLink(item, mobile))}
            </section>
          )
        );
      })}
    </>
  );
  const sidebar = (mobile: boolean) => (
    <aside
      className="sidebar"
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
          <Popover
            id={`project-menu-${mobile}`}
            className="sidebar-selector project-selector sidebar-mode"
            label={project ? `Project: ${project.name}` : "Project"}
            disabled={!project}
            trigger={
              <>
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
                {project && <Icon name="chevron" />}
              </>
            }
          >
            <div className="menu-caption">
              Switch project in{" "}
              <strong>{workspace?.name || "workspace"}</strong>
            </div>
            <div className="workspace-options">
              {(siblingProjects.length
                ? siblingProjects
                : project
                  ? [project]
                  : []
              ).map((p) => (
                <Link
                  key={p.id}
                  to={`/project/${p.id}/${projectSection}`}
                  aria-current={p.id === projectId ? "true" : undefined}
                >
                  <span className="sidebar-mode-icon">
                    <ProjectIcon project={p} fallback="box" />
                  </span>
                  <span>{p.name}</span>
                  {p.id === projectId && (
                    <small className="current-workspace">Current</small>
                  )}
                </Link>
              ))}
              {siblingProjectsLoading && (
                <span role="status" aria-label="Loading projects">
                  <Skeleton width="100%" />
                </span>
              )}
            </div>
          </Popover>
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
      </div>
      <button
        type="button"
        className="command-trigger"
        aria-label="Open command palette"
        aria-haspopup="dialog"
        aria-keyshortcuts={commandKeyShortcuts}
        title={`Open command palette (${commandShortcut})`}
        onClick={() => setPaletteOpen(true)}
      >
        <Icon name="search" />
        <span>Find anything</span>
        <kbd>{commandShortcut}</kbd>
      </button>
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
                <section
                  key={label}
                  className="sidebar-group"
                  aria-label={label}
                >
                  <div className="sidebar-caption">{label}</div>
                  {sections.map(({ path, label, icon }) =>
                    navLink(`/system/${path}`, label, icon),
                  )}
                </section>
              ))}
            </>
          ) : projectId ? (
            <>
              {navLink(url, "Back to workspace", "back", true)}
              {project?.sleeping && (
                <div className="sidebar-project">
                  <Badge status="sleeping" />
                </div>
              )}
              {customizableNav(mobile)}
            </>
          ) : (
            customizableNav(mobile)
          )}
        </nav>
        {hiddenItems.length > 0 && (
          <details className="sidebar-hidden">
            <summary title="Hidden items">
              <Icon name="eye-off" />
              <span>Hidden items</span>
              <span className="sidebar-hidden-count">{hiddenItems.length}</span>
            </summary>
            <div className="sidebar-nav" aria-label="Hidden items">
              {hiddenItems.map((item) => (
                <div className="sidebar-hidden-item" key={item.key}>
                  {sidebarLink(item, mobile)}
                  <button
                    type="button"
                    className="sidebar-restore"
                    aria-label={`Show ${item.name}`}
                    title={`Show ${item.name}`}
                    onClick={() => setHidden(item.key, false)}
                  >
                    <Icon name="eye" />
                  </button>
                </div>
              ))}
            </div>
          </details>
        )}
        {menu?.mobile === mobile && (
          <SidebarMenu
            menu={menu}
            favorite={favoriteKeys.has(menu.item.key)}
            hidden={hiddenKeys.has(menu.item.key)}
            canMoveUp={menuIndex > 0}
            canMoveDown={menuIndex >= 0 && menuIndex < favorites.length - 1}
            onClose={(restoreFocus) => {
              if (restoreFocus && menu.trigger.isConnected)
                menu.trigger.focus();
              setMenu(null);
            }}
            onFavorite={(favorite) => setFavorite(menu.item.key, favorite)}
            onMove={(offset) => moveFavorite(menu.item.key, offset)}
            onHidden={(hidden) => setHidden(menu.item.key, hidden)}
          />
        )}
      </div>
      <div className="sidebar-bottom">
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
          {user?.platform_admin && <SystemUpdateLink />}
          <ThemeButton />
          <a href="https://docs.startship.sh/" target="_blank" rel="noreferrer">
            <Icon name="book" />
            Documentation
          </a>
          <div className="menu-divider" />
          <button onClick={() => ui.run(logout)}>
            <Icon name="logout" />
            Sign out
          </button>
        </Popover>
        {user?.platform_admin && <SystemUpdateLink iconOnly />}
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
        data-context={dashboardContext}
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
              className={`content${/\/(source|environment|pipeline|settings)$/.test(location.pathname) || systemMatch ? " content-compact" : ""}`}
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
