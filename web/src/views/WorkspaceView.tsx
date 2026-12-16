import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import {
  useQuery,
  useQueryClient,
  useSuspenseQueries,
} from "@tanstack/react-query";
import { useDashboard } from "../layouts/DashboardLayout";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { queries } from "../services/queries";
import type { Container, Project, Release } from "../services/types";
import { sortReleases } from "../lib/project";
import { ProjectOnboarding } from "../components/ProjectOnboarding";
import { Heading } from "../components/Heading";
import { BlueprintButton } from "../components/BlueprintDialog";
import { WorkspaceSnapshotButton } from "../components/WorkspaceSnapshotDialog";
import { ScopedActivityTabs } from "../components/ScopedActivityTabs";
import { Badge, Empty } from "../components/ui";
import { Icon } from "../components/Icon";
import { ProjectIcon } from "../components/ProjectIcon";
import { WorkspaceAvatar } from "../components/WorkspaceAvatar";
import { healthLabels, projectHealth } from "../lib/projectHealth";
import { buildSanitizedSnapshot } from "../lib/workspaceSnapshot";
import "./WorkspaceOverview.css";
import {
  useLiveProjects,
  useLiveSubscription,
} from "../providers/LiveProvider";

function deploymentTime(release: Release) {
  return new Date(release.created).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

function projectSource(project: Project) {
  if (project.source_archive) return project.source_archive;
  if (project.github?.repository) return project.github.repository;
  if (project.git_url) {
    try {
      return new URL(project.git_url).pathname
        .replace(/^\//, "")
        .replace(/\.git$/, "");
    } catch {
      return "Git repository";
    }
  }
  return "No source connected";
}

function WorkspaceProject({
  project,
  containers,
  latest,
  health,
}: {
  project: Project;
  containers: Container[];
  latest?: Release;
  health: keyof typeof healthLabels;
}) {
  const { data: routes, isError } = useQuery(queries.routes(project.id));
  const hosts = [...new Set(routes?.map((route) => route.host))];
  const running = containers.filter(
    (container) => container.status === "running",
  ).length;
  const base = `/project/${project.id}`;
  const source = projectSource(project);
  return (
    <article className="workspace-project">
      <div className="workspace-project-heading">
        <Link className="workspace-project-identity" to={base}>
          <ProjectIcon
            project={project}
            className="workspace-project-avatar"
            fallback={project.source_archive ? "archive" : "code"}
          />
          <span>
            <h3>{project.name}</h3>
            <span className="workspace-project-domain" title={hosts.join(", ")}>
              <Icon name="globe" />
              <span>
                {hosts[0] ||
                  (isError
                    ? "Domains unavailable"
                    : routes
                      ? "No domain connected"
                      : "Loading domains…")}
              </span>
              {hosts.length > 1 && <small>+{hosts.length - 1}</small>}
            </span>
          </span>
        </Link>
        <Link className={`project-health health-${health}`} to={base}>
          {healthLabels[health]}
          <Icon name="next" />
        </Link>
      </div>
      <div className="workspace-project-details">
        <Link to={`${base}/source`} className="workspace-project-source">
          <span className="workspace-detail-label">Source</span>
          <strong title={source}>
            <Icon name={project.source_archive ? "archive" : "code"} />
            <span>{source}</span>
          </strong>
          <small>
            <Icon name={project.source_archive ? "folder" : "branch"} />
            {project.source_archive
              ? project.root_dir || "."
              : project.branch || "No branch selected"}
          </small>
        </Link>
        <Link
          to={
            latest
              ? `${base}/deployments?release=${encodeURIComponent(latest.id)}`
              : `${base}/deployments`
          }
        >
          <span className="workspace-detail-label">Latest deployment</span>
          <strong>
            <Icon name="rocket" />
            {latest
              ? latest.commit?.slice(0, 7) || latest.id.slice(0, 7)
              : "Not deployed yet"}
          </strong>
          <small>
            {latest ? (
              <>
                <Badge
                  status={
                    project.sleeping && latest.id === project.active_deployment
                      ? "sleeping"
                      : latest.status
                  }
                />
                <time dateTime={latest.created}>{deploymentTime(latest)}</time>
              </>
            ) : (
              "Your first release will appear here"
            )}
          </small>
        </Link>
        <Link to={`${base}/containers`}>
          <span className="workspace-detail-label">Runtime</span>
          <strong>
            <Icon name="container" />
            {project.sleeping
              ? "Stopped while idle"
              : containers.length
                ? `${running} / ${containers.length} running`
                : health === "running"
                  ? "Static site"
                  : "No runtime yet"}
          </strong>
          <small>
            {containers.length
              ? `${containers.length} container${containers.length === 1 ? "" : "s"}${
                  containers.some((container) => container.port)
                    ? ` · ${containers
                        .filter((container) => container.port)
                        .map((container) => `:${container.port}`)
                        .join(", ")}`
                    : ""
                }`
              : health === "running"
                ? "Served without a container"
                : "Created on deployment"}
          </small>
        </Link>
      </div>
    </article>
  );
}

export function WorkspaceView() {
  const id = useParams().workspaceId!,
    { workspace } = useDashboard(),
    { can, user } = useSession(),
    ui = useUI(),
    navigate = useNavigate(),
    client = useQueryClient();
  const [{ data: projects }, { data: allContainers }, { data: allReleases }] =
    useSuspenseQueries({
      queries: [queries.projects(id), queries.containers(), queries.releases()],
    });
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState("all");
  const [creating, setCreating] = useState(false);
  useLiveSubscription({ topic: "workspace", workspace_id: id });
  useLiveProjects(projects.map((project) => project.id));
  const containers = allContainers.filter((c) =>
    projects.some((p) => p.id === c.project_id),
  );
  const releases = sortReleases(
    allReleases.filter((r) => projects.some((p) => p.id === r.project_id)),
  );
  const activityReleases = releases.map((release) => {
    const project = projects.find((p) => p.id === release.project_id);
    return {
      ...release,
      status:
        project?.sleeping && release.id === project.active_deployment
          ? "sleeping"
          : release.status,
    };
  });
  const health = new Map(
    projects.map((project) => [
      project.id,
      projectHealth(
        project,
        containers.filter(
          (container) =>
            container.project_id === project.id &&
            !!container.active_deployment,
        ),
        releases.find(
          (release) => release.project_id === project.id && !release.preview_id,
        ),
      ),
    ]),
  );
  const attention = projects.filter(
    (project) => health.get(project.id) === "attention",
  ).length;
  const visible = projects.filter(
    (p) =>
      p.name.toLowerCase().includes(search.trim().toLowerCase()) &&
      (filter === "all" || health.get(p.id) === filter),
  );
  return (
    <div className="workspace-home">
      {creating && (
        <ProjectOnboarding
          workspaceId={id}
          canDeploy={can("deploy", workspace)}
          canDomains={can("domains.manage", workspace)}
          canCertificates={
            !!user?.platform_admin || can("workspace.domains", workspace)
          }
          admin={user?.platform_admin}
          canVariables={can("project.environment", workspace)}
          canSecrets={can("environment.secrets.manage", workspace)}
          onClose={() => setCreating(false)}
          onCreated={(project, deployed) => {
            setCreating(false);
            void client.invalidateQueries(queries.projects(id));
            navigate(`/project/${project.id}${deployed ? "/deployments" : ""}`);
            ui.notify(
              deployed
                ? "Project created and deployment queued"
                : "Project created",
            );
          }}
        />
      )}
      <Heading
        title="Projects"
        kicker={workspace?.name || "Workspace"}
        avatar={
          <WorkspaceAvatar
            workspace={workspace}
            className="workspace-heading-avatar"
            ariaHidden
          />
        }
        actions={
          <>
            <WorkspaceSnapshotButton
              capture={(theme) =>
                buildSanitizedSnapshot({
                  projects,
                  containers,
                  releases,
                  routesByProject: new Map(
                    projects.map(({ id }) => [
                      id,
                      client.getQueryData(queries.routes(id).queryKey),
                    ]),
                  ),
                  theme,
                })
              }
            />
            {(can("workspace.manage", workspace) ||
              can("projects.create", workspace) ||
              can("services.manage", workspace)) && (
              <BlueprintButton kind="workspaces" id={id} workspaceId={id} />
            )}
            {can("projects.create", workspace) && (
              <button className="primary" onClick={() => setCreating(true)}>
                <Icon name="plus" />
                New project
              </button>
            )}
          </>
        }
      />
      <ScopedActivityTabs
        scope="workspace"
        resource={workspace?.id === id ? workspace : undefined}
      />
      <dl className="workspace-status">
        {[
          ["Projects", projects.length, "projects"],
          [
            "Running containers",
            containers.filter(
              (c) =>
                c.status === "running" &&
                !projects.find((p) => p.id === c.project_id)?.sleeping,
            ).length,
            "running",
          ],
          ["Needs attention", attention, "attention"],
          [
            "Sleeping",
            projects.filter((project) => project.sleeping).length,
            "sleeping",
          ],
        ].map(([label, count, state]) => (
          <div
            className={`workspace-stat workspace-stat-${state}`}
            data-active={Number(count) > 0}
            key={label}
          >
            <dt>{label}</dt>
            <dd>{count}</dd>
          </div>
        ))}
      </dl>
      <div className="workspace-layout">
        <section className="panel project-directory" aria-label="Projects">
          <div className="project-directory-toolbar">
            <div className="project-filters" aria-label="Filter projects">
              {[
                ["all", "All projects", projects.length],
                ["attention", "Needs attention", attention],
                [
                  "sleeping",
                  "Sleeping",
                  projects.filter((project) => project.sleeping).length,
                ],
              ].map(([value, label, count]) => (
                <button
                  key={value}
                  type="button"
                  aria-pressed={filter === value}
                  onClick={() => setFilter(String(value))}
                >
                  {label}
                  <span>{count}</span>
                </button>
              ))}
            </div>
            <label className="search-field">
              <Icon name="search" />
              <input
                aria-label="Search projects"
                type="search"
                placeholder="Find a project"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
            </label>
          </div>
          {projects.length ? (
            <div>
              {visible.map((p) => {
                const owned = containers.filter(
                    (c) => c.project_id === p.id && c.active_deployment,
                  ),
                  latest = releases.find(
                    (r) => r.project_id === p.id && !r.preview_id,
                  );
                return (
                  <WorkspaceProject
                    key={p.id}
                    project={p}
                    containers={owned}
                    latest={latest}
                    health={health.get(p.id)!}
                  />
                );
              })}
              {!visible.length && (
                <p className="panel-pad small muted">
                  {search
                    ? "No projects match your search."
                    : "No projects in this view."}
                  <button
                    type="button"
                    className="subtle-link project-clear-filter"
                    onClick={() => {
                      setSearch("");
                      setFilter("all");
                    }}
                  >
                    Clear filters
                  </button>
                </p>
              )}
            </div>
          ) : (
            <Empty title="No projects yet">
              Connect a repository to ship your first project.
            </Empty>
          )}
        </section>
        <aside className="workspace-rail">
          <section
            className="workspace-resources"
            aria-label="Workspace resources"
          >
            <div className="section-head">
              <h2>Infrastructure</h2>
            </div>
            {[
              ["services", "database", "Services", "Databases & caches"],
              ["apps", "app", "Apps", "Ready-to-run software"],
              ["domains", "globe", "Domains", "Routes & hostnames"],
            ].map(([path, icon, label, description]) => (
              <Link key={path} to={`/workspace/${id}/${path}`}>
                <span className="resource-link-icon">
                  <Icon name={icon} />
                </span>
                <span>
                  <strong>{label}</strong>
                  <small>{description}</small>
                </span>
                <Icon name="next" />
              </Link>
            ))}
          </section>
          <section className="activity-panel workspace-activity">
            <div className="section-head">
              <h2>Recent deployments</h2>
              <Icon name="activity" />
            </div>
            {!releases.length && (
              <p className="activity-empty">
                Your first release starts with a deploy.
              </p>
            )}
            {!!releases.length && (
              <div className="release-list">
                {activityReleases.slice(0, 5).map((r) => (
                  <Link
                    key={r.id}
                    className="release-item"
                    to={`/project/${r.project_id}/deployments?release=${encodeURIComponent(r.id)}`}
                  >
                    <ProjectIcon
                      project={projects.find((p) => p.id === r.project_id)!}
                      className="workspace-release-avatar"
                      fallback="code"
                    />
                    <div className="workspace-release-copy">
                      <strong>
                        {projects.find((p) => p.id === r.project_id)?.name ||
                          "Project"}
                      </strong>
                      <small>
                        {r.commit?.slice(0, 7) || r.id.slice(0, 7)} ·{" "}
                        <time dateTime={r.created}>{deploymentTime(r)}</time>
                      </small>
                    </div>
                    <Badge status={r.status} />
                  </Link>
                ))}
              </div>
            )}
          </section>
          <Link className="workspace-map-link" to={`/workspace/${id}/map`}>
            <Icon name="map" />
            <span>
              <strong>Workspace map</strong>
              <small>Explore resources and connections</small>
            </span>
            <Icon name="next" />
          </Link>
        </aside>
      </div>
    </div>
  );
}
