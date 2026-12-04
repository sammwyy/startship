import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { busyRelease, hasProjectSource } from "../../lib/project";
import { ProjectHeading } from "../../components/ProjectHeading";
import { LogPanel, useLog } from "../../components/LogPanel";
import { Badge } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { HookRuns, Promotion } from "./DeploymentLifecycle";

export function DeploymentsView() {
  const { project, releases, refresh, environment, environments } =
      useProject(),
    { can } = useSession(),
    ui = useUI();
  const [params, setParams] = useSearchParams();
  const [noCache, setNoCache] = useState(false),
    [pending, setPending] = useState(false);
  const selected =
    releases.find((r) => r.id === params.get("release"))?.id ??
    releases[0]?.id ??
    "";
  const log = useLog(selected);
  const busy = busyRelease(releases[0]) || pending;
  const blocked =
    environment &&
    (environment.kind === "preview" || environment.state !== "enabled");
  const target =
    environment &&
    `projects/${project.id}/environments/${environment.id}/deployments`;
  async function deploy(redeploy = false) {
    if (
      redeploy &&
      target &&
      !window.confirm(
        "Roll back this environment? Application files and images are reused, but volume data is not restored. Confirm that the application is compatible with the current data.",
      )
    )
      return;
    setPending(true);
    try {
      await request(
        target
          ? redeploy
            ? `${target}/${selected}/rollback`
            : target
          : `projects/${project.id}/${redeploy ? "redeploy" : "deploy"}`,
        redeploy
          ? target
            ? { confirm_compatibility: true }
            : { deployment_id: selected }
          : { no_cache: noCache },
      );
      setParams({}, { replace: true });
      await refresh();
      ui.notify("Project deployment queued");
    } finally {
      setPending(false);
    }
  }
  return (
    <>
      <ProjectHeading
        title="Deployments"
        actions={
          <div className="deployment-actions">
            <label
              className="inline-check"
              title="Applies to new builds. Redeploy reuses the selected deployment's image."
            >
              <input
                type="checkbox"
                checked={noCache}
                disabled={busy || blocked || !can("deploy", project)}
                onChange={(e) => setNoCache(e.target.checked)}
              />
              Build without cache
            </label>
            {!releases.find((r) => r.id === selected)?.preview_id && (
              <button
                disabled={
                  busy ||
                  blocked ||
                  !log.data?.redeployable ||
                  !can("deploy", project)
                }
                onClick={() => ui.run(() => deploy(true))}
              >
                {target ? "Roll back selected" : "Redeploy selected"}
              </button>
            )}
            <button
              className="primary"
              disabled={
                busy ||
                blocked ||
                !hasProjectSource(project) ||
                !can("deploy", project)
              }
              onClick={() => ui.run(() => deploy())}
            >
              <Icon name="plus" />
              Deploy
            </button>
          </div>
        }
      />
      {environment?.kind === "persistent" &&
        environments?.some(
          (target) =>
            target.id !== environment.id && target.kind === "persistent",
        ) &&
        can("deploy", project) && (
          <Promotion key={environment.id} busy={Boolean(busy || blocked)} />
        )}
      <div className="project-deployments">
        <section
          className="panel release-history"
          aria-label="Deployment history"
        >
          <div className="release-directory">
            {releases.map((r) => (
              <button
                key={r.id}
                className={`release-entry select-deploy ${selected === r.id ? "selected" : ""}`}
                aria-pressed={selected === r.id}
                onClick={() => setParams({ release: r.id }, { replace: true })}
              >
                <span className="release-main">
                  <span className="release-id">
                    <Icon name="branch" />
                    {r.commit?.slice(0, 7) || r.id.slice(0, 7)}
                  </span>
                  <Badge
                    status={
                      project.sleeping && r.id === project.active_deployment
                        ? "sleeping"
                        : r.status
                    }
                  />
                </span>
                <span className="release-meta">
                  {r.preview_id && (
                    <span className="badge">Preview · {r.branch}</span>
                  )}
                  <time>{new Date(r.created).toLocaleString()}</time>
                  <span>
                    {r.container_releases?.length || 0} container
                    {r.container_releases?.length === 1 ? "" : "s"}
                    {r.redeploy_of ? " · redeployed" : ""}
                  </span>
                </span>
              </button>
            ))}
            {!releases.length && (
              <p className="panel-pad small muted">
                No project deployments yet.
              </p>
            )}
          </div>
        </section>
        <LogPanel
          log={log.data?.log}
          status={log.data?.status}
          error={log.error}
          loading={log.isFetching && !log.data}
        />
      </div>
      {target && selected && environment.kind === "persistent" && (
        <HookRuns key={selected} deployment={selected} />
      )}
    </>
  );
}
