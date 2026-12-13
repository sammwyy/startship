import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQueryClient, useSuspenseQueries } from "@tanstack/react-query";
import { useDashboard } from "../layouts/DashboardLayout";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { queries } from "../services/queries";
import { request } from "../services/api";
import type { Project } from "../services/types";
import { sourceRequest, sortReleases, text } from "../lib/project";
import { SourceFields } from "../components/SourceFields";
import { Heading } from "../components/Heading";
import { BlueprintButton } from "../components/BlueprintDialog";
import { ScopedActivityTabs } from "../components/ScopedActivityTabs";
import { Badge, Empty } from "../components/ui";
import { Icon } from "../components/Icon";
import { ProjectIcon } from "../components/ProjectIcon";
import {
  useLiveProjects,
  useLiveSubscription,
} from "../providers/LiveProvider";

export function WorkspaceView() {
  const id = useParams().workspaceId!,
    { workspace } = useDashboard(),
    { can } = useSession(),
    ui = useUI(),
    navigate = useNavigate(),
    client = useQueryClient();
  const [{ data: projects }, { data: allContainers }, { data: allReleases }] =
    useSuspenseQueries({
      queries: [queries.projects(id), queries.containers(), queries.releases()],
    });
  const [search, setSearch] = useState("");
  useLiveSubscription({ topic: "workspace", workspace_id: id });
  useLiveProjects(projects.map((project) => project.id));
  const containers = allContainers.filter((c) =>
    projects.some((p) => p.id === c.project_id),
  );
  const releases = sortReleases(
    allReleases.filter((r) => projects.some((p) => p.id === r.project_id)),
  );
  const visible = projects.filter((p) =>
    p.name.toLowerCase().includes(search.trim().toLowerCase()),
  );
  const create = () =>
    ui.dialog({
      title: "Create project",
      description:
        "Choose a source. Startship automatically detects Git pipelines.",
      submit: "Create project",
      fields: (
        <>
          <label>
            Project name (optional for Git URLs)
            <input name="name" placeholder="My Website" />
          </label>
          <SourceFields
            workspaceId={id}
            preserveDraft
            previewPipeline
            deployOnCreate={can("deploy", workspace)}
          />
        </>
      ),
      onSubmit: async (form) => {
        const url = text(form, "git_url").trim();
        const name =
          text(form, "name").trim() ||
          (url &&
            new URL(url).pathname
              .split("/")
              .filter(Boolean)
              .pop()
              ?.replace(/\.git$/, ""));
        if (!name) throw new Error("Enter a project name.");
        const project = await request<Project>(
          "projects",
          sourceRequest(form, {
            name,
            workspace_id: id,
          }),
        );
        if (form.has("deploy_on_create")) {
          try {
            await request(`projects/${project.id}/deploy`, {});
            ui.notify("Project created and deployment queued");
          } catch (error) {
            ui.notify(
              `Project created, but deployment could not start: ${error instanceof Error ? error.message : String(error)}`,
            );
          }
          navigate(`/project/${project.id}/deployments`);
        } else {
          navigate(`/project/${project.id}`);
          ui.notify("Project created");
        }
        await client.invalidateQueries(queries.projects(id));
      },
    });
  return (
    <>
      <Heading
        title="Projects"
        kicker={workspace?.name || "Workspace"}
        subtitle="Your projects, deployments, and everything running."
        actions={
          <>
            {(can("workspace.manage", workspace) ||
              can("projects.create", workspace) ||
              can("services.manage", workspace)) && (
              <BlueprintButton kind="workspaces" id={id} workspaceId={id} />
            )}
            {can("projects.create", workspace) && (
              <button className="primary" onClick={create}>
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
      <div className="stats">
        {[
          ["Total projects", projects.length, "grid"],
          ["Containers", containers.length, "container"],
          [
            "Running containers",
            containers.filter(
              (c) =>
                c.status === "running" &&
                !projects.find((p) => p.id === c.project_id)?.sleeping,
            ).length,
            "activity",
          ],
        ].map(([label, count, icon]) => (
          <div
            className={`stat ${icon === "activity" ? "stat-positive" : ""}`}
            key={label}
          >
            <div>
              <span>{label}</span>
              <strong>{count}</strong>
            </div>
            <Icon name={String(icon)} />
          </div>
        ))}
      </div>
      <div className="workspace-layout">
        <section className="panel project-directory" aria-label="Projects">
          <div className="project-search">
            <h2>
              All projects <span className="count">{projects.length}</span>
            </h2>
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
                  latest = releases.find((r) => r.project_id === p.id);
                return (
                  <Link
                    className="project-row"
                    key={p.id}
                    to={`/project/${p.id}`}
                  >
                    <ProjectIcon
                      project={p}
                      className="card-icon"
                      fallback={p.source_archive ? "archive" : "code"}
                    />
                    <span className="project-row-copy">
                      <h3>{p.name}</h3>
                      <span>
                        {owned.length} container{owned.length === 1 ? "" : "s"}{" "}
                        ·{" "}
                        {p.source_archive ||
                          (p.git_url ? p.branch || "main" : "Connect a source")}
                      </span>
                    </span>
                    <Badge
                      status={
                        latest?.status ||
                        (owned.some((c) => c.status === "running")
                          ? "running"
                          : "")
                      }
                    />
                    <Icon name="next" />
                  </Link>
                );
              })}
              {!visible.length && (
                <p className="panel-pad small muted">
                  No projects match your search.
                </p>
              )}
            </div>
          ) : (
            <Empty title="No projects yet">
              Connect a repository to ship your first project.
            </Empty>
          )}
        </section>
        <aside className="panel activity-panel">
          <div className="section-head">
            <h2>Deployment activity</h2>
            <Icon name="activity" />
          </div>
          <div className="activity-total">
            <strong>{releases.length}</strong>
            <span>project releases</span>
          </div>
          {releases.length ? (
            <div
              className="release-pulse"
              aria-label="Recent deployment statuses"
            >
              {releases
                .slice(0, 32)
                .reverse()
                .map((r) => (
                  <span key={r.id} className={r.status} title={r.status} />
                ))}
            </div>
          ) : (
            <p className="activity-empty">
              Your first release starts with a deploy.
            </p>
          )}
          {!!releases.length && (
            <div className="release-list">
              <h2>Recent releases</h2>
              {releases.slice(0, 4).map((r) => (
                <Link
                  key={r.id}
                  className="release-item"
                  to={`/project/${r.project_id}/deployments?release=${encodeURIComponent(r.id)}`}
                >
                  <div>
                    <strong>
                      {projects.find((p) => p.id === r.project_id)?.name ||
                        "Project"}
                    </strong>
                    <small>{r.commit?.slice(0, 7) || r.id.slice(0, 7)}</small>
                  </div>
                  <Badge status={r.status} />
                </Link>
              ))}
            </div>
          )}
        </aside>
      </div>
    </>
  );
}
