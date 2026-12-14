import { Link } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { ProjectHeading } from "../../components/ProjectHeading";
import { BlueprintButton } from "../../components/BlueprintDialog";
import { ResourceTransfer } from "../../components/ResourceTransfer";
import { ScopedActivityTabs } from "../../components/ScopedActivityTabs";
import { Popover } from "../../components/Popover";
import { Badge } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { DomainRoute } from "../../services/types";
import { busyRelease } from "../../lib/project";
import "./ProjectOverview.css";

function connectedDomainLinks(routes: DomainRoute[]) {
  const byHost = new Map<
    string,
    {
      id: string;
      href: string;
      host: string;
      pathPrefix: string;
      https: boolean;
    }
  >();
  for (const route of routes) {
    if (!route.url || !/^https?:\/\//.test(route.url)) continue;
    const key = route.host.trim().toLowerCase();
    const pathPrefix =
      route.path_prefix && route.path_prefix !== "/" ? route.path_prefix : "";
    const candidate = {
      id: route.id,
      href: route.url,
      host: route.host,
      pathPrefix,
      https: route.url.startsWith("https://"),
    };
    const current = byHost.get(key);
    if (
      !current ||
      candidate.pathPrefix.length < current.pathPrefix.length ||
      (candidate.pathPrefix.length === current.pathPrefix.length &&
        candidate.https &&
        !current.https)
    ) {
      byHost.set(key, candidate);
    }
  }
  return [...byHost.values()];
}

function OpenAppAction({
  projectId,
  routes,
}: {
  projectId: string;
  routes: DomainRoute[];
}) {
  const links = connectedDomainLinks(routes);
  if (!links.length) return null;
  if (links.length === 1) {
    const [single] = links;
    return (
      <a
        className="button primary overview-open-app"
        href={single.href}
        target="_blank"
        rel="noopener noreferrer"
        title={single.href}
      >
        Open app
        <Icon name="arrow" />
      </a>
    );
  }
  return (
    <Popover
      id={`project-domains-${projectId}`}
      label="Open app"
      className="primary overview-open-app"
      menuClassName="overview-domains-menu"
      trigger={
        <>
          Open app
          <Icon name="chevron" />
        </>
      }
    >
      <div className="menu-caption">Connected domains</div>
      {links.map((item) => (
        <a
          key={item.id}
          className="overview-domain-link"
          href={item.href}
          target="_blank"
          rel="noopener noreferrer"
        >
          <Icon name={item.https ? "lock" : "globe"} />
          <span className="overview-domain-address">
            {item.host}
            {item.pathPrefix && (
              <span className="muted">{item.pathPrefix}</span>
            )}
          </span>
          <Icon name="arrow" />
        </a>
      ))}
    </Popover>
  );
}

export function OverviewView() {
  const { project, releases, containers, routes, previews, environment } =
    useProject();
  const { can } = useSession(),
    ui = useUI();
  const liveReleases = releases.filter((release) => !release.preview_id);
  const latest = liveReleases[0];
  const activeId =
    environment && !environment.production
      ? containers.find((container) => container.active_deployment)
          ?.active_deployment
      : project.active_deployment;
  const active = liveReleases.find((release) => release.id === activeId);
  const deploying = busyRelease(latest);
  const failed = latest && ["failed", "unhealthy"].includes(latest.status);
  const sleeping = project.sleeping && (!environment || environment.production);
  const running =
    !sleeping &&
    (active?.status === "running" ||
      containers.some((container) => container.status === "running"));
  const base = `/project/${project.id}`;
  return (
    <>
      <ProjectHeading
        title={project.name}
        actions={
          <>
            <OpenAppAction projectId={project.id} routes={routes} />
            {can("project.settings", project) && (
              <BlueprintButton
                kind="projects"
                id={project.id}
                workspaceId={project.workspace_id}
              />
            )}
            {can("project.delete", project) && (
              <ResourceTransfer
                kind="projects"
                id={project.id}
                name={project.name}
                workspaceId={project.workspace_id}
              />
            )}
          </>
        }
      />
      <ScopedActivityTabs scope="project" resource={project} />
      <section
        className={`deployment-spotlight${failed ? " deployment-spotlight-attention" : ""}`}
        aria-label="Deployment overview"
      >
        <div className="deployment-spotlight-copy">
          <span className="workspace-summary-label">
            {deploying ? "Deployment in progress" : "Current deployment"}
          </span>
          <h2>
            {deploying
              ? "A new release is on its way."
              : sleeping
                ? "Your project is sleeping."
                : running
                  ? "Your app is running."
                  : failed
                    ? "Let's get this release running."
                    : "Ready when you are."}
          </h2>
          <p>
            {deploying
              ? "Follow the build and release progress in Deployments."
              : sleeping
                ? "This project will wake when it receives a request."
                : running
                  ? "Manage your live release and everything behind it."
                  : failed
                    ? "Review the deployment output to find what needs fixing."
                    : "Connect your source, review the pipeline, and ship your first release."}
          </p>
          <Link className="button" to={`${base}/deployments`}>
            Open deployments <Icon name="next" />
          </Link>
        </div>
        <dl className="deployment-facts">
          <div>
            <dt>Active release</dt>
            <dd>
              {active ? (
                <code>
                  {active.commit?.slice(0, 7) || active.id.slice(0, 7)}
                </code>
              ) : (
                "None yet"
              )}
            </dd>
          </div>
          <div>
            <dt>Runtime</dt>
            <dd>
              {sleeping
                ? "Stopped while idle"
                : `${containers.filter((container) => container.status === "running").length} running`}
            </dd>
          </div>
          <div>
            <dt>Deploy on push</dt>
            <dd>
              {(environment?.auto_deploy ?? project.auto_deploy)
                ? "Enabled"
                : "Disabled"}
            </dd>
          </div>
        </dl>
      </section>
      {failed && (
        <div className="overview-deployment-alert">
          <Icon name="activity" />
          <span>
            The latest deployment needs attention.
            {running ? " Your active release is still running." : ""}
          </span>
          <Link
            to={`${base}/deployments?release=${encodeURIComponent(latest.id)}`}
          >
            Review deployment <Icon name="next" />
          </Link>
        </div>
      )}
      <nav className="project-destinations" aria-label="Project shortcuts">
        {[
          [
            "containers",
            "container",
            "Runtime",
            `${containers.length} container${containers.length === 1 ? "" : "s"}`,
          ],
          [
            "domains",
            "globe",
            "Domains",
            `${routes.length} connected route${routes.length === 1 ? "" : "s"}`,
          ],
          ["pipeline", "pipeline", "Pipeline", "Build & deploy stages"],
        ].map(([path, icon, label, description]) => (
          <Link key={path} to={`${base}/${path}`}>
            <Icon name={icon} />
            <span>
              <strong>{label}</strong>
              <small>{description}</small>
            </span>
            <Icon name="next" />
          </Link>
        ))}
      </nav>
      <div className="project-overview project-operational-overview">
        <div className="overview-primary">
          <section className="panel overview-panel">
            <div className="section-head">
              <h2>Recent deployments</h2>
              <Link to={`${base}/deployments`} className="subtle-link">
                View all <Icon name="next" />
              </Link>
            </div>
            {liveReleases.length ? (
              <div className="overview-releases">
                {liveReleases.slice(0, 3).map((release) => (
                  <Link
                    key={release.id}
                    to={`${base}/deployments?release=${encodeURIComponent(release.id)}`}
                    className="overview-release"
                  >
                    <div>
                      <span className="release-id">
                        <Icon name="branch" />
                        {release.commit?.slice(0, 7) || release.id.slice(0, 7)}
                      </span>
                      <time dateTime={release.created}>
                        {new Date(release.created).toLocaleString()}
                      </time>
                    </div>
                    <Badge
                      status={
                        project.sleeping &&
                        release.id === project.active_deployment
                          ? "sleeping"
                          : release.status
                      }
                    />
                  </Link>
                ))}
              </div>
            ) : (
              <div className="overview-empty">
                <span className="card-icon">
                  <Icon name="rocket" />
                </span>
                <strong>Ready for your first deployment</strong>
                <p>Your latest builds will appear here.</p>
                <Link className="button" to={`${base}/deployments`}>
                  Open deployments <Icon name="next" />
                </Link>
              </div>
            )}
          </section>
          {project.previews && (
            <section className="panel overview-panel" aria-label="Previews">
              <div className="section-head">
                <h2>Previews</h2>
                <span className="small muted">{previews.length}</span>
              </div>
              {previews.length ? (
                previews.map((preview) => {
                  const latest = releases.find(
                    (release) => release.preview_id === preview.id,
                  );
                  const status = preview.sleeping
                    ? "sleeping"
                    : [
                          "queued",
                          "building",
                          "testing",
                          "starting",
                          "ready",
                        ].includes(latest?.status || preview.status)
                      ? "building"
                      : latest?.status || preview.status;
                  return (
                    <div className="preview-row" key={preview.id}>
                      <div className="preview-row-heading">
                        <span className="release-id">
                          <Icon name="branch" />
                          {preview.branch}
                        </span>
                        <Badge status={status} />
                      </div>
                      <div className="preview-row-details">
                        <code className="small muted">
                          {preview.commit?.slice(0, 7) || "No commit yet"}
                        </code>
                        {can("deploy", project) && (
                          <button
                            className="subtle-link"
                            type="button"
                            aria-label={`Remove preview ${preview.branch}`}
                            onClick={() =>
                              ui.dialog({
                                title: `Remove preview ${preview.branch}?`,
                                description:
                                  "This stops its containers and removes its preview address. The live release is unaffected.",
                                submit: "Remove preview",
                                onSubmit: async () => {
                                  await request(
                                    `projects/${project.id}/previews/${preview.id}`,
                                    undefined,
                                    "DELETE",
                                  );
                                  ui.notify("Preview removed");
                                },
                              })
                            }
                          >
                            Remove
                          </button>
                        )}
                      </div>
                      {preview.addresses?.map((address) => (
                        <a
                          className="preview-address"
                          key={address}
                          href={address}
                          target="_blank"
                          rel="noreferrer"
                        >
                          {address}
                          <Icon name="next" />
                        </a>
                      ))}
                    </div>
                  );
                })
              ) : (
                <p className="small muted">
                  No previews yet. Push to another branch to deploy one.
                </p>
              )}
            </section>
          )}
        </div>
        <aside className="overview-aside" aria-label="Project at a glance">
          <section className="overview-information">
            <div className="section-head">
              <h2>Project information</h2>
              <Link
                to={`${base}/settings`}
                className="subtle-link"
                aria-label="Project settings"
              >
                <Icon name="settings" />
              </Link>
            </div>
            <dl className="overview-details">
              <div>
                <dt>{project.source_archive ? "Source" : "Repository"}</dt>
                <dd>
                  <Link to={`${base}/source`}>
                    {project.source_archive ||
                      project.github?.repository ||
                      project.git_url ||
                      "Connect a source"}
                  </Link>
                </dd>
              </div>
              {!project.source_archive && (
                <div>
                  <dt>Branch</dt>
                  <dd>
                    <Icon name="branch" />
                    {project.branch || "main"}
                  </dd>
                </div>
              )}
              <div>
                <dt>Containers</dt>
                <dd>
                  <Link to={`${base}/containers`}>
                    {containers.length} detected <Icon name="next" />
                  </Link>
                </dd>
              </div>
              <div>
                <dt>Domains</dt>
                <dd>
                  <Link to={`${base}/domains`}>
                    {routes.length} connected <Icon name="next" />
                  </Link>
                </dd>
              </div>
              <div>
                <dt>Sleep when idle</dt>
                <dd>
                  {project.sleeping
                    ? "Sleeping"
                    : project.sleep_after
                      ? `After ${project.sleep_after} min`
                      : "Off"}
                </dd>
              </div>
            </dl>
          </section>
        </aside>
      </div>
    </>
  );
}
