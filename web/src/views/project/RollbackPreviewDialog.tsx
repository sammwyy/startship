import { useEffect, useId, useState } from "react";
import { ServiceModal } from "../../components/ServiceUI";
import { Badge, ErrorMessage, Loading } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { request } from "../../services/api";
import type { EnvironmentLimits } from "../../services/types";
import "./RollbackPreviewDialog.css";

export interface RollbackTarget {
  projectId: string;
  environmentId: string;
  environmentName: string;
  deploymentId: string;
}

export interface RollbackReleaseSummary {
  id: string;
  state: string;
  created_at: number;
  finished_at?: number;
  source_revision?: string;
  source_ref?: string;
  strategy?: string;
  build_type?: string;
  root_dir?: string;
  port?: number;
  trigger?: string;
  parent_id?: string;
  output_count: number;
  outputs: {
    logical_key: string;
    kind: string;
    build_type?: string;
    port?: number;
  }[];
  limits: EnvironmentLimits;
}

export interface RollbackKeyDiff {
  added: string[];
  removed: string[];
  changed: string[];
}

export interface RollbackPreviewData {
  environment: {
    id: string;
    name: string;
    production: boolean;
    state: string;
    strategy: string;
  };
  live: RollbackReleaseSummary | null;
  target: RollbackReleaseSummary;
  latest_failed?: RollbackReleaseSummary;
  same_as_live: boolean;
  can_rollback: boolean;
  blockers: string[];
  changes: {
    reuses_artifact: boolean;
    limits_changed: boolean;
    config_authorized: boolean;
    env_diff?: RollbackKeyDiff;
    secret_diff?: RollbackKeyDiff;
    build_env_changed_count?: number;
    env_group_snapshot_changed?: boolean;
    bindings_diff?: RollbackKeyDiff;
    missing_bindings?: string[];
  };
  stays_current: {
    volumes: {
      id: string;
      name: string;
      mount_path: string;
      size_bytes: number;
    }[];
    compose_volumes_retained: boolean;
    services: {
      id: string;
      name: string;
      engine: string;
      alias: string;
      scope: string;
    }[];
    route_count: number;
    hooks_authorized: boolean;
    rollback_hooks?: { name: string; phase: string }[];
    skipped_hook_count?: number;
  };
}

function shortRef(release: { id: string; source_revision?: string }) {
  return release.source_revision?.slice(0, 7) || release.id.slice(0, 7);
}

function formatTimestamp(unixSeconds: number) {
  if (!unixSeconds) return "Unknown time";
  return new Date(unixSeconds * 1000).toLocaleString();
}

function formatSize(bytes: number) {
  if (!bytes || bytes <= 0) return "";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }
  return `${value >= 10 || idx === 0 ? Math.round(value) : value.toFixed(1)} ${units[idx]}`;
}

function formatLimits(limits?: EnvironmentLimits) {
  if (!limits) return "Default limits";
  const parts: string[] = [];
  if (limits.memory_mb) parts.push(`${limits.memory_mb} MB RAM`);
  if (limits.cpus) parts.push(`${limits.cpus} CPU`);
  if (limits.pids_limit) parts.push(`${limits.pids_limit} PIDs`);
  return parts.length ? parts.join(" · ") : "Default limits";
}

function hasKeyDiff(diff?: RollbackKeyDiff) {
  return Boolean(
    diff && (diff.added.length || diff.removed.length || diff.changed.length),
  );
}

function phaseLabel(phase: string) {
  if (phase === "pre_deploy") return "Pre-deploy";
  if (phase === "post_deploy") return "Post-deploy";
  return phase;
}

function DiffList({ label, diff }: { label: string; diff: RollbackKeyDiff }) {
  return (
    <div className="rollback-diff-row">
      <span className="rollback-diff-label">{label}</span>
      <div className="rollback-diff-chips">
        {diff.added.map((name) => (
          <code key={`add-${name}`} className="rollback-chip added">
            +{name}
          </code>
        ))}
        {diff.removed.map((name) => (
          <code key={`rem-${name}`} className="rollback-chip removed">
            -{name}
          </code>
        ))}
        {diff.changed.map((name) => (
          <code key={`chg-${name}`} className="rollback-chip changed">
            ~{name}
          </code>
        ))}
      </div>
    </div>
  );
}

function ReleaseCard({
  heading,
  release,
  highlight = false,
  emptyLabel,
}: {
  heading: string;
  release: RollbackReleaseSummary | null;
  highlight?: boolean;
  emptyLabel?: string;
}) {
  return (
    <div className={`rollback-release-card ${highlight ? "target" : ""}`}>
      <div className="rollback-release-head">
        <span className="rollback-release-label">{heading}</span>
        {release && <Badge status={release.state} />}
      </div>
      {release ? (
        <>
          <div className="rollback-release-primary">
            <Icon name="branch" />
            <strong>{shortRef(release)}</strong>
            {release.source_ref && (
              <span className="rollback-branch">{release.source_ref}</span>
            )}
          </div>
          <dl className="rollback-release-meta">
            <div>
              <dt>Release</dt>
              <dd>
                <code>{release.id}</code>
              </dd>
            </div>
            <div>
              <dt>Created</dt>
              <dd>{formatTimestamp(release.created_at)}</dd>
            </div>
            <div>
              <dt>Outputs</dt>
              <dd>
                {release.output_count} container
                {release.output_count === 1 ? "" : "s"}
                {release.strategy ? ` · ${release.strategy}` : ""}
              </dd>
            </div>
            <div>
              <dt>Limits</dt>
              <dd>{formatLimits(release.limits)}</dd>
            </div>
          </dl>
        </>
      ) : (
        <p className="muted small rollback-empty">
          {emptyLabel || "No active release in this environment."}
        </p>
      )}
    </div>
  );
}

export function RollbackPreviewDialog({
  target,
  environmentBusy,
  environmentBlocked,
  onConfirm,
  onClose,
}: {
  target: RollbackTarget;
  environmentBusy: boolean;
  environmentBlocked: boolean;
  onConfirm: (target: RollbackTarget) => Promise<void>;
  onClose: () => void;
}) {
  const [data, setData] = useState<RollbackPreviewData | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const [confirmed, setConfirmed] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [reloadKey, setReloadKey] = useState(0);
  const checkboxId = useId();

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError(null);
    setConfirmed(false);
    request<RollbackPreviewData>(
      `projects/${target.projectId}/environments/${target.environmentId}/deployments/${target.deploymentId}/rollback-preview`,
      undefined,
      "GET",
      controller.signal,
    )
      .then((result) => {
        if (!controller.signal.aborted) {
          setData(result);
          setLoading(false);
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setError(err);
          setLoading(false);
        }
      });
    return () => controller.abort();
  }, [target.projectId, target.environmentId, target.deploymentId, reloadKey]);

  const blockers = [...(data?.blockers ?? [])];
  if (
    environmentBusy &&
    !blockers.some((b) => b.toLowerCase().includes("in progress"))
  ) {
    blockers.push(
      "Another deployment or canary rollout is currently in progress in this environment.",
    );
  }
  if (
    environmentBlocked &&
    !blockers.some((b) => b.toLowerCase().includes("disabled"))
  ) {
    blockers.push("This environment cannot accept rollbacks right now.");
  }

  const canSubmit =
    !loading && !error && Boolean(data?.can_rollback) && blockers.length === 0;

  async function handleConfirm() {
    if (!canSubmit || !confirmed || submitting) return;
    setSubmitting(true);
    setSubmitError(null);
    try {
      await onConfirm(target);
      onClose();
    } catch (err) {
      setSubmitError(err);
    } finally {
      setSubmitting(false);
    }
  }

  const envName = data?.environment.name || target.environmentName;

  return (
    <ServiceModal
      className="rollback-preview-modal"
      eyebrow={`ROLLBACK PREVIEW · ${envName.toUpperCase()}`}
      title={`Roll back ${envName}`}
      description="Compare the live release with your selected release and review what stays current before confirming."
      onClose={onClose}
    >
      <div className="rollback-preview-body">
        {loading && <Loading />}
        {!loading && error != null && (
          <div className="rollback-preview-error">
            <ErrorMessage error={error} />
            <button
              type="button"
              onClick={() => setReloadKey((value) => value + 1)}
            >
              Retry preview
            </button>
          </div>
        )}
        {!loading && !error && data && (
          <>
            <section
              className="rollback-compare"
              aria-label="Release comparison"
            >
              <ReleaseCard
                heading="Live now"
                release={data.live}
                emptyLabel="No release is currently live in this environment."
              />
              <ReleaseCard
                heading="Rolling back to"
                release={data.target}
                highlight
              />
            </section>

            {data.latest_failed && (
              <p className="rollback-note">
                Latest deployment <code>{shortRef(data.latest_failed)}</code>{" "}
                failed;{" "}
                {data.live ? (
                  <>
                    <code>{shortRef(data.live)}</code> remains live.
                  </>
                ) : (
                  "no release is currently live."
                )}
              </p>
            )}

            {data.same_as_live && (
              <p className="rollback-note">
                Release <code>{shortRef(data.target)}</code> is already live in{" "}
                {envName}. Confirming will re-apply it.
              </p>
            )}

            {blockers.length > 0 && (
              <div className="rollback-blockers" role="alert">
                <strong>Rollback unavailable</strong>
                <ul>
                  {blockers.map((reason) => (
                    <li key={reason}>{reason}</li>
                  ))}
                </ul>
              </div>
            )}

            <div className="rollback-sections">
              <section className="rollback-section" aria-label="Stays current">
                <div className="rollback-section-head">
                  <h3>Stays current</h3>
                  <span className="rollback-pill">Not rolled back</span>
                </div>
                <ul className="rollback-facts">
                  {data.stays_current.volumes.length > 0 ? (
                    <li>
                      Mounted project volumes keep their current data and are
                      not restored:
                      <ul className="rollback-sublist">
                        {data.stays_current.volumes.map((volume) => (
                          <li key={volume.id}>
                            <strong>{volume.name}</strong>
                            <code>{volume.mount_path}</code>
                            {volume.size_bytes > 0 && (
                              <span className="muted">
                                {formatSize(volume.size_bytes)}
                              </span>
                            )}
                          </li>
                        ))}
                      </ul>
                    </li>
                  ) : data.stays_current.compose_volumes_retained ? (
                    <li>
                      Named Compose volumes in {envName} are retained in place
                      and are not rolled back.
                    </li>
                  ) : (
                    <li>
                      No project volumes are mounted in {envName}. Any
                      persistent data stored outside containers stays current.
                    </li>
                  )}

                  {data.stays_current.services.length > 0 ? (
                    <li>
                      Connected service data stays current and is not rolled
                      back:
                      <ul className="rollback-sublist">
                        {data.stays_current.services.map((service) => (
                          <li
                            key={`${service.scope}:${service.id}:${service.alias}`}
                          >
                            <strong>{service.name}</strong>
                            <span className="muted">{service.engine}</span>
                            <code>{service.alias}</code>
                          </li>
                        ))}
                      </ul>
                    </li>
                  ) : (
                    <li>
                      External databases and connected service data stay at
                      their current state.
                    </li>
                  )}

                  <li>
                    {data.stays_current.route_count > 0
                      ? `${data.stays_current.route_count} domain route${data.stays_current.route_count === 1 ? "" : "s"}, routing rules, maintenance mode, and deployment protection stay current.`
                      : "Domain routes, routing rules, maintenance mode, and deployment protection stay current."}
                  </li>

                  {data.stays_current.hooks_authorized ? (
                    data.stays_current.rollback_hooks?.length ? (
                      <li>
                        Current rollback-check hooks will run:
                        <ul className="rollback-sublist">
                          {data.stays_current.rollback_hooks.map((hook) => (
                            <li key={`${hook.phase}:${hook.name}`}>
                              <strong>{hook.name}</strong>
                              <span className="muted">
                                {phaseLabel(hook.phase)}
                              </span>
                            </li>
                          ))}
                        </ul>
                        {Boolean(data.stays_current.skipped_hook_count) && (
                          <span className="muted small">
                            {data.stays_current.skipped_hook_count} non-rollback
                            hook
                            {data.stays_current.skipped_hook_count === 1
                              ? ""
                              : "s"}{" "}
                            skipped.
                          </span>
                        )}
                      </li>
                    ) : (
                      <li>
                        No rollback-check hooks configured
                        {data.stays_current.skipped_hook_count
                          ? ` (${data.stays_current.skipped_hook_count} non-rollback hook${data.stays_current.skipped_hook_count === 1 ? "" : "s"} skipped).`
                          : "."}
                      </li>
                    )
                  ) : (
                    <li>
                      Only current environment hooks marked as rollback checks
                      run during rollback.
                    </li>
                  )}
                </ul>
              </section>

              <section className="rollback-section" aria-label="What changes">
                <h3>What changes</h3>
                <ul className="rollback-facts">
                  <li>
                    Reuses the sealed artifact for{" "}
                    <code>{shortRef(data.target)}</code> without rebuilding (
                    {data.target.output_count} container
                    {data.target.output_count === 1 ? "" : "s"}).
                  </li>
                  {data.changes.limits_changed && data.live && (
                    <li>
                      Resource limits switch from{" "}
                      <span>{formatLimits(data.live.limits)}</span> to{" "}
                      <span>{formatLimits(data.target.limits)}</span>.
                    </li>
                  )}
                  {!data.changes.config_authorized && (
                    <li>
                      Reuses the selected release&apos;s recorded environment
                      configuration and secrets.
                    </li>
                  )}
                  {data.changes.config_authorized &&
                    data.live &&
                    !hasKeyDiff(data.changes.env_diff) &&
                    !hasKeyDiff(data.changes.secret_diff) &&
                    !hasKeyDiff(data.changes.bindings_diff) &&
                    !data.changes.build_env_changed_count &&
                    !data.changes.env_group_snapshot_changed && (
                      <li>
                        Recorded runtime variables, secrets, and service
                        bindings match the live release.
                      </li>
                    )}
                  {data.changes.config_authorized &&
                    Boolean(data.changes.build_env_changed_count) && (
                      <li>
                        {data.changes.build_env_changed_count} build variable
                        {data.changes.build_env_changed_count === 1
                          ? ""
                          : "s"}{" "}
                        differ from the live release snapshot.
                      </li>
                    )}
                  {data.changes.config_authorized &&
                    data.changes.env_group_snapshot_changed && (
                      <li>
                        Shared environment group snapshot differs from the live
                        release.
                      </li>
                    )}
                </ul>

                {data.changes.config_authorized && (
                  <div className="rollback-diffs">
                    {data.changes.env_diff &&
                      hasKeyDiff(data.changes.env_diff) && (
                        <DiffList
                          label="Runtime variables"
                          diff={data.changes.env_diff}
                        />
                      )}
                    {data.changes.secret_diff &&
                      hasKeyDiff(data.changes.secret_diff) && (
                        <DiffList
                          label="Secrets (names only)"
                          diff={data.changes.secret_diff}
                        />
                      )}
                    {data.changes.bindings_diff &&
                      hasKeyDiff(data.changes.bindings_diff) && (
                        <DiffList
                          label="Service bindings"
                          diff={data.changes.bindings_diff}
                        />
                      )}
                    {Boolean(data.changes.missing_bindings?.length) && (
                      <div className="rollback-diff-row">
                        <span className="rollback-diff-label">
                          Missing bindings
                        </span>
                        <div className="rollback-diff-chips">
                          {data.changes.missing_bindings!.map((alias) => (
                            <code key={alias} className="rollback-chip removed">
                              {alias}
                            </code>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </section>
            </div>
          </>
        )}
        <ErrorMessage error={submitError} />
      </div>

      <footer className="rollback-preview-footer">
        <label className="rollback-confirm-check" htmlFor={checkboxId}>
          <input
            id={checkboxId}
            type="checkbox"
            checked={confirmed}
            disabled={!canSubmit || submitting}
            onChange={(event) => setConfirmed(event.target.checked)}
          />
          <span>
            I confirm release{" "}
            <code>
              {data ? shortRef(data.target) : target.deploymentId.slice(0, 7)}
            </code>{" "}
            is compatible with the current volumes, databases, and environment
            state.
          </span>
        </label>
        <div className="rollback-preview-actions">
          <button type="button" onClick={onClose} disabled={submitting}>
            Cancel
          </button>
          <button
            type="button"
            className="primary"
            disabled={!canSubmit || !confirmed || submitting}
            onClick={handleConfirm}
          >
            {submitting ? "Queueing rollback…" : `Roll back ${envName}`}
          </button>
        </div>
      </footer>
    </ServiceModal>
  );
}
