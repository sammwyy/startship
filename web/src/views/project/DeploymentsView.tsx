import { useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { busyRelease, hasProjectSource } from "../../lib/project";
import { ProjectHeading } from "../../components/ProjectHeading";
import {
  LogPanel,
  useLog,
  type LogPanelControls,
} from "../../components/LogPanel";
import { Badge } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { HookRuns, Promotion } from "./DeploymentLifecycle";
import { DeploymentDiagnosis } from "./DeploymentDiagnosis";
import { DeploymentSlowdown } from "./DeploymentSlowdown";
import { CanaryRollout, type CanaryStatus } from "./CanaryRollout";
import {
  RollbackPreviewDialog,
  type RollbackTarget,
} from "./RollbackPreviewDialog";
import { useLiveFeed } from "../../providers/LiveProvider";
import { useOOMEvents } from "./ResourceLimits";

export function DeploymentsView() {
  const { project, releases, refresh, environment, environments } =
      useProject(),
    { can } = useSession(),
    ui = useUI();
  const [params, setParams] = useSearchParams();
  const [pending, setPending] = useState(false);
  const [rollbackTarget, setRollbackTarget] = useState<RollbackTarget | null>(
    null,
  );
  const logControls = useRef<LogPanelControls>(null);
  const oom = useOOMEvents(project.id);
  const canary = useLiveFeed<CanaryStatus>(
    environment?.kind === "persistent"
      ? {
          topic: "canary",
          project_id: project.id,
          environment_id: environment.id,
        }
      : null,
  );
  const selected =
    releases.find((r) => r.id === params.get("release"))?.id ??
    releases[0]?.id ??
    "";
  const log = useLog(selected);
  const busy =
    busyRelease(releases[0]) || pending || Boolean(canary.data?.rollout);
  const blocked =
    environment &&
    (environment.kind === "preview" || environment.state !== "enabled");
  const canDeploy = can("deploy", project);
  const buildDisabled =
    busy || blocked || !hasProjectSource(project) || !canDeploy;
  const target =
    environment &&
    `projects/${project.id}/environments/${environment.id}/deployments`;
  function selectRelease(release?: string) {
    const next = new URLSearchParams(params);
    if (release) next.set("release", release);
    else next.delete("release");
    setParams(next, { replace: true });
  }
  async function confirmRollback(pinned: RollbackTarget) {
    setPending(true);
    try {
      await request(
        `projects/${pinned.projectId}/environments/${pinned.environmentId}/deployments/${pinned.deploymentId}/rollback`,
        { confirm_compatibility: true },
      );
      selectRelease();
      await refresh();
      ui.notify("Project deployment queued");
    } finally {
      setPending(false);
    }
  }
  async function deploy(action: "clean" | "cached" | "rollback") {
    const redeploy = action === "rollback";
    if (redeploy && target && environment) {
      setRollbackTarget({
        projectId: project.id,
        environmentId: environment.id,
        environmentName: environment.name || "environment",
        deploymentId: selected,
      });
      return;
    }
    setPending(true);
    try {
      await request(
        target
          ? target
          : `projects/${project.id}/${redeploy ? "redeploy" : "deploy"}`,
        redeploy
          ? { deployment_id: selected }
          : { no_cache: action === "clean" },
      );
      selectRelease();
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
          <>
            {!releases.find((r) => r.id === selected)?.preview_id && (
              <button
                disabled={
                  busy || blocked || !log.data?.redeployable || !canDeploy
                }
                onClick={() => ui.run(() => deploy("rollback"))}
              >
                {target ? "Roll back selected" : "Redeploy selected"}
              </button>
            )}
            <button
              className="deployment-cached-action"
              disabled={buildDisabled}
              onClick={() => ui.run(() => deploy("cached"))}
            >
              Re-deploy from cache
            </button>
            <button
              className="primary"
              disabled={buildDisabled}
              onClick={() => ui.run(() => deploy("clean"))}
            >
              <Icon name="plus" />
              Deploy
            </button>
          </>
        }
      />
      {environment?.kind === "persistent" && (
        <CanaryRollout
          key={environment.id}
          status={canary.data}
          unavailable={
            Boolean(canary.error) || canary.status === "disconnected"
          }
          busy={Boolean(busyRelease(releases[0]) || pending)}
        />
      )}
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
                onClick={() => selectRelease(r.id)}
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
                  {oom.some(
                    (e) =>
                      e.deployment_id &&
                      r.container_releases?.includes(e.deployment_id),
                  ) && <span className="badge failed">Out of memory</span>}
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
        <div className="deployment-detail">
          {log.data?.status === "failed" && can("logs.view", project) && (
            <DeploymentDiagnosis
              key={`diagnosis-${selected}`}
              release={selected}
            />
          )}
          {log.data?.status &&
            !busyRelease(log.data) &&
            can("logs.view", project) && (
              <DeploymentSlowdown
                key={selected}
                release={selected}
                log={log.data.log}
                onJump={(anchor) => logControls.current?.jumpTo(anchor)}
              />
            )}
          <LogPanel
            log={log.data?.log}
            status={log.data?.status}
            error={log.error}
            loading={log.isFetching && !log.data}
            controlsRef={logControls}
            logScope={`${environment?.id ?? ""}:${selected}`}
          />
        </div>
      </div>
      {target && selected && environment.kind === "persistent" && (
        <HookRuns key={selected} deployment={selected} />
      )}
      {rollbackTarget && (
        <RollbackPreviewDialog
          target={rollbackTarget}
          environmentBusy={
            environment?.id === rollbackTarget.environmentId
              ? Boolean(
                  busyRelease(releases[0]) || Boolean(canary.data?.rollout),
                )
              : false
          }
          environmentBlocked={
            environment?.id === rollbackTarget.environmentId
              ? Boolean(blocked)
              : false
          }
          onConfirm={confirmRollback}
          onClose={() => setRollbackTarget(null)}
        />
      )}
    </>
  );
}
