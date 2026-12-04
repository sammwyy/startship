import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ErrorMessage } from "../../components/ui";
import { ServicePicker } from "../../components/ServiceUI";
import { useProject } from "../../layouts/ProjectLayout";
import { useLiveFeed } from "../../providers/LiveProvider";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { DeploymentEnvironment } from "../../services/types";
import "./DeploymentLifecycle.css";

const phases = [
  { value: "pre_deploy", label: "Pre-deploy" },
  { value: "release", label: "Release" },
  { value: "post_deploy", label: "Post-deploy" },
] as const;
type Phase = (typeof phases)[number]["value"];
const phaseLabel = (phase: Phase) =>
  phases.find((p) => p.value === phase)?.label;
const lines = (value: string) => value.split("\n").filter(Boolean);

type Hook = {
  id?: string;
  name: string;
  phase: Phase;
  ordinal: number;
  argv: string[];
  output?: string;
  image?: string;
  timeout_seconds: number;
  limits: { memory_mb?: number; cpus?: number };
  secrets?: string[];
  connections?: string[];
  retry_safe?: boolean;
  rollback_check?: boolean;
};
type HooksConfig = { version: number; hooks: Hook[] };
type HookRun = {
  id: string;
  spec: Hook;
  state: string;
  attempt: number;
  exit_code?: number;
  error_code?: string;
  decision?: string;
  fenced?: boolean;
};
type ConfigDiff = {
  source_environment_id: string;
  source_version: number;
  target_version: number;
  changes: {
    phase: string;
    name: string;
    before: string | null;
    after: string;
  }[];
};

const otherEnvironments = (rows: DeploymentEnvironment[] = [], id?: string) =>
  rows.filter((e) => e.id !== id && e.kind === "persistent");
const optionsFor = (rows: DeploymentEnvironment[]) =>
  rows.map((e) => ({ value: e.id, label: e.name }));

export function ConfigSync() {
  const { project, environment, environments, refresh } = useProject();
  const ui = useUI();
  const [source, setSource] = useState("");
  const [diff, setDiff] = useState<ConfigDiff>();
  const [busy, setBusy] = useState(false);
  const sources = otherEnvironments(environments, environment?.id);
  if (!environment || !sources.length) return null;
  const path = `projects/${project.id}/environments/${environment.id}/config-sync`;
  async function sync(apply = false) {
    setBusy(true);
    try {
      const result = await request<ConfigDiff>(
        apply ? path : `${path}/preview`,
        apply && diff
          ? {
              source_environment_id: diff.source_environment_id,
              source_version: diff.source_version,
              target_version: diff.target_version,
            }
          : { source_environment_id: source },
      );
      setDiff(apply ? undefined : result);
      if (apply) {
        await refresh();
        ui.notify("Environment variables synchronized");
      }
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="panel lifecycle-panel" aria-label="Configuration sync">
      <div>
        <h2>Sync configuration</h2>
        <p className="muted small">
          Copy non-secret build and runtime variables. Destination-only values,
          policies, secrets, routes, and service links stay in place.
        </p>
      </div>
      <div className="lifecycle-actions">
        <ServicePicker
          label="Source environment"
          value={source}
          options={optionsFor(sources)}
          onChange={(id) => {
            setSource(id);
            setDiff(undefined);
          }}
          disabled={busy}
        />
        <button disabled={!source || busy} onClick={() => ui.run(() => sync())}>
          Preview changes
        </button>
      </div>
      {diff &&
        (diff.changes.length ? (
          <>
            <div className="lifecycle-diff">
              <table>
                <thead>
                  <tr>
                    <th>Variable</th>
                    <th>Current value</th>
                    <th>New value</th>
                  </tr>
                </thead>
                <tbody>
                  {diff.changes.map((change) => (
                    <tr key={`${change.phase}:${change.name}`}>
                      <th scope="row">
                        <span className="muted">{change.phase} · </span>
                        <code>{change.name}</code>
                      </th>
                      <td>
                        {change.before === null ? (
                          "Not set"
                        ) : (
                          <code>{change.before}</code>
                        )}
                      </td>
                      <td>
                        <code>{change.after}</code>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div>
              <button
                className="primary"
                disabled={busy || diff.target_version !== environment.version}
                onClick={() => ui.run(() => sync(true))}
              >
                Apply configuration
              </button>
            </div>
          </>
        ) : (
          <p className="small muted">No variables would change.</p>
        ))}
    </section>
  );
}

type PromotionRelease = {
  id: string;
  state: string;
  artifact_id?: string;
  active: boolean;
  created_at: number;
};

export function Promotion({ busy }: { busy: boolean }) {
  const { project, environment, environments } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const [source, setSource] = useState("");
  const [release, setRelease] = useState("");
  const [pending, setPending] = useState(false);
  const [rebuild, setRebuild] = useState(false);
  const sources = otherEnvironments(environments, environment?.id);
  const allowed =
    !!environment &&
    (!environment.production || can("environment.promote", project));
  const root = `projects/${project.id}/environments`;
  const history = useQuery({
    queryKey: ["promotion-artifacts", root, source],
    queryFn: () =>
      request<{ deployments: PromotionRelease[] }>(
        `${root}/${source}/deployments`,
      ),
    enabled: allowed && sources.some((item) => item.id === source),
  });
  if (!allowed || !sources.length) return null;
  const candidates = (history.data?.deployments || []).filter(
    (d) => d.artifact_id && ["running", "superseded"].includes(d.state),
  );
  async function promote() {
    if (
      !window.confirm(
        `Promote the selected artifact to ${environment?.name}? The destination's hooks and runtime configuration will apply.`,
      )
    )
      return;
    setPending(true);
    try {
      await request(`${root}/${environment?.id}/promotions`, {
        source_environment_id: source,
        source_deployment_id: release,
        rebuild_if_incompatible: rebuild,
      });
      ui.notify("Artifact promotion queued");
    } finally {
      setPending(false);
    }
  }
  return (
    <section className="panel lifecycle-panel" aria-label="Artifact promotion">
      <div>
        <h2>Promote an artifact</h2>
        <p className="small muted">
          Reuse a compatible build from another environment with this target’s
          variables, secret versions, and deployment hooks.
        </p>
      </div>
      <div className="lifecycle-actions">
        <ServicePicker
          label="Promote from"
          value={source}
          options={optionsFor(sources)}
          onChange={(id) => {
            setSource(id);
            setRelease("");
          }}
          disabled={pending}
        />
        <ServicePicker
          label="Source deployment"
          value={release}
          options={candidates.map((d) => ({
            value: d.id,
            label: `${d.id.slice(0, 8)} · ${new Date(d.created_at * 1000).toLocaleDateString()}${d.active ? " · Active" : ""}`,
          }))}
          onChange={setRelease}
          disabled={!candidates.length || pending}
        />
        <button
          disabled={
            busy ||
            pending ||
            !candidates.some((candidate) => candidate.id === release)
          }
          onClick={() => ui.run(promote)}
        >
          Promote selected
        </button>
      </div>
      <label className="inline-check">
        <input
          type="checkbox"
          checked={rebuild}
          disabled={pending}
          onChange={(event) => setRebuild(event.target.checked)}
        />{" "}
        Build from the destination ref if the artifact is incompatible
      </label>
      {history.error && <ErrorMessage error={history.error} />}
      {source && history.data && !candidates.length && (
        <p className="small muted">
          No available releases in this environment.
        </p>
      )}
    </section>
  );
}

export function DeploymentHooksEditor() {
  const { project, environment } = useProject();
  const { can } = useSession();
  const allowed =
    environment?.kind === "persistent" &&
    can("deployment_hooks.manage", project);
  const path = `projects/${project.id}/environments/${environment?.id}/hooks`;
  const query = useQuery({
    queryKey: [path, environment?.version],
    queryFn: () => request<HooksConfig>(path),
    enabled: allowed,
  });
  if (!allowed) return null;
  return (
    <section className="panel lifecycle-panel" aria-label="Deployment hooks">
      <div>
        <h2>Deployment hooks</h2>
        <p className="small muted">
          Pre-deploy and release hooks must pass before runtime starts.
          Post-deploy failures warn without reversing activation or changing
          storage.
        </p>
      </div>
      {query.error ? (
        <ErrorMessage error={query.error} />
      ) : query.data ? (
        <HookEditor
          key={`${path}:${query.data.version}`}
          config={query.data}
          path={path}
        />
      ) : (
        <p className="small muted">Loading hooks…</p>
      )}
    </section>
  );
}

function HookEditor({ config, path }: { config: HooksConfig; path: string }) {
  const { refresh } = useProject();
  const ui = useUI();
  const [hooks, setHooks] = useState(config.hooks);
  const [version, setVersion] = useState(config.version);
  const [saving, setSaving] = useState(false);
  function patch(index: number, change: Partial<Hook>) {
    setHooks((items) =>
      items.map((hook, i) => (i === index ? { ...hook, ...change } : hook)),
    );
  }
  async function save(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSaving(true);
    try {
      const saved = await request<HooksConfig>(path, { version, hooks }, "PUT");
      setVersion(saved.version);
      setHooks(saved.hooks);
      await refresh();
      ui.notify("Deployment hooks saved");
    } finally {
      setSaving(false);
    }
  }
  return (
    <form
      onSubmit={(event) => ui.run(() => save(event))}
      className="lifecycle-editor"
    >
      {!hooks.length && (
        <p className="small muted">No hooks configured for this environment.</p>
      )}
      {hooks.map((hook, index) => (
        <details
          className="lifecycle-hook"
          key={hook.id || index}
          open={!hook.id || undefined}
        >
          <summary>
            <span className="muted">
              {phaseLabel(hook.phase)} · {hook.ordinal}
            </span>{" "}
            {hook.name || "New hook"}
          </summary>
          <div className="lifecycle-fields">
            <label>
              Name
              <input
                value={hook.name}
                required
                onChange={(e) => patch(index, { name: e.target.value })}
              />
            </label>
            <ServicePicker
              label="Hook phase"
              options={[...phases]}
              value={hook.phase}
              onChange={(phase) => patch(index, { phase: phase as Phase })}
            />
            <label>
              Order
              <input
                type="number"
                min="0"
                max="999"
                value={hook.ordinal}
                onChange={(e) =>
                  patch(index, { ordinal: Number(e.target.value) })
                }
              />
            </label>
            <label>
              Timeout (seconds)
              <input
                type="number"
                min="1"
                max="300"
                value={hook.timeout_seconds}
                onChange={(e) =>
                  patch(index, { timeout_seconds: Number(e.target.value) })
                }
              />
            </label>
            <label>
              Candidate output (optional)
              <input
                placeholder="Service name or output root"
                value={hook.output || ""}
                onChange={(e) => patch(index, { output: e.target.value })}
              />
            </label>
            <label>
              Explicit image digest (optional)
              <input
                placeholder="image@sha256:…"
                value={hook.image || ""}
                onChange={(e) => patch(index, { image: e.target.value })}
              />
            </label>
            <label>
              Memory (MiB)
              <input
                type="number"
                min="16"
                max="1024"
                value={hook.limits.memory_mb ?? 128}
                onChange={(e) =>
                  patch(index, {
                    limits: {
                      ...hook.limits,
                      memory_mb: Number(e.target.value),
                    },
                  })
                }
              />
            </label>
            <label>
              CPUs
              <input
                type="number"
                min="0.05"
                max="2"
                step="0.05"
                value={hook.limits.cpus ?? 0.5}
                onChange={(e) =>
                  patch(index, {
                    limits: { ...hook.limits, cpus: Number(e.target.value) },
                  })
                }
              />
            </label>
            <label>
              Command (executable and one argument per line)
              <textarea
                defaultValue={hook.argv.join("\n")}
                rows={3}
                required
                onChange={(e) => patch(index, { argv: lines(e.target.value) })}
              />
            </label>
            <label>
              Allowed secret names (one per line)
              <textarea
                defaultValue={hook.secrets?.join("\n")}
                rows={2}
                onChange={(e) =>
                  patch(index, { secrets: lines(e.target.value) })
                }
              />
            </label>
            <label>
              Allowed service aliases (one per line)
              <textarea
                defaultValue={hook.connections?.join("\n")}
                rows={2}
                onChange={(e) =>
                  patch(index, { connections: lines(e.target.value) })
                }
              />
            </label>
            <div className="lifecycle-checkboxes">
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={!!hook.retry_safe}
                  onChange={(e) =>
                    patch(index, { retry_safe: e.target.checked })
                  }
                />{" "}
                Idempotent; allow manual retry
              </label>
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={!!hook.rollback_check}
                  onChange={(e) =>
                    patch(index, { rollback_check: e.target.checked })
                  }
                />{" "}
                Read-only check; also run on rollback
              </label>
              <button
                type="button"
                onClick={() =>
                  setHooks((items) => items.filter((_, i) => i !== index))
                }
              >
                Remove hook
              </button>
            </div>
          </div>
        </details>
      ))}
      <div className="lifecycle-actions">
        <button
          type="button"
          disabled={hooks.length >= 16 || saving}
          onClick={() =>
            setHooks((items) => [
              ...items,
              {
                name: "",
                phase: "release",
                ordinal:
                  Math.max(
                    0,
                    ...items
                      .filter((h) => h.phase === "release")
                      .map((h) => h.ordinal),
                  ) + 1,
                argv: [],
                timeout_seconds: 60,
                limits: {},
              },
            ])
          }
        >
          Add hook
        </button>
        <button className="primary" disabled={saving} type="submit">
          Save hooks
        </button>
      </div>
    </form>
  );
}

export function HookRuns({ deployment }: { deployment: string }) {
  const { project, environment } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const [selected, select] = useState("");
  const [pending, setPending] = useState(false);
  const spec = {
    project_id: project.id,
    environment_id: environment?.id || "",
    release_id: deployment,
  };
  const runs = useLiveFeed<HookRun[]>({ topic: "deployment_hooks", ...spec });
  const log = useLiveFeed<{ log: string }>(
    selected && can("logs.view", project)
      ? { topic: "hook_log", ...spec, run_id: selected }
      : null,
  );
  if (!runs.data?.length)
    return runs.error ? <ErrorMessage error={runs.error} /> : null;
  const canOverride =
    can("deploy", project) && can("deployment_hooks.retry", project);
  const path = `projects/${project.id}/environments/${environment?.id}/deployments/${deployment}/hook-runs`;
  async function decide(
    run: HookRun,
    decision: "retry" | "abandon" | "attest_completed",
  ) {
    if (
      !window.confirm(
        `${decision === "retry" ? "Retry this idempotent hook" : decision === "abandon" ? "Abandon this hook" : "Attest that this hook completed"}? Storage will not be rolled back.`,
      )
    )
      return;
    setPending(true);
    try {
      await request(
        `${path}/${run.id}/${decision === "retry" ? "retry" : "resolve"}`,
        { confirm: true, decision },
      );
      ui.notify("Hook decision saved");
    } finally {
      setPending(false);
    }
  }
  return (
    <section
      className="panel lifecycle-panel"
      aria-label="Deployment hook runs"
    >
      <div>
        <h2>Lifecycle hooks</h2>
        {runs.status !== "connected" && (
          <p className="small muted">Hook status may be out of date.</p>
        )}
        {runs.data.some(
          (run) =>
            ["unknown", "failed", "timed_out"].includes(run.state) &&
            !run.decision,
        ) && (
          <p className="small muted">
            A hook needs attention. Check the active release and verify storage
            before retrying or rolling back.
          </p>
        )}
      </div>
      <ul className="lifecycle-runs">
        {runs.data.map((run) => (
          <li key={run.id}>
            <div>
              <strong>{run.spec.name}</strong>
              <span className="muted small">
                {" "}
                {phaseLabel(run.spec.phase)} · Attempt {run.attempt}
              </span>
            </div>
            <span className="small">
              {run.state.replaceAll("_", " ")}
              {run.exit_code !== undefined ? ` · Exit ${run.exit_code}` : ""}
              {run.decision ? ` · ${run.decision.replaceAll("_", " ")}` : ""}
            </span>
            <div className="lifecycle-actions">
              {can("logs.view", project) && (
                <button
                  aria-pressed={selected === run.id}
                  onClick={() => select(selected === run.id ? "" : run.id)}
                >
                  Logs
                </button>
              )}
              {canOverride &&
                !run.decision &&
                run.spec.retry_safe &&
                ["failed", "timed_out"].includes(run.state) && (
                  <button
                    disabled={pending}
                    onClick={() => ui.run(() => decide(run, "retry"))}
                  >
                    Retry
                  </button>
                )}
              {canOverride &&
                !run.decision &&
                run.state === "unknown" &&
                run.fenced && (
                  <>
                    <button
                      disabled={pending}
                      onClick={() =>
                        ui.run(() => decide(run, "attest_completed"))
                      }
                    >
                      Attest completed
                    </button>
                    <button
                      disabled={pending}
                      onClick={() => ui.run(() => decide(run, "abandon"))}
                    >
                      Abandon
                    </button>
                  </>
                )}
            </div>
          </li>
        ))}
      </ul>
      {selected &&
        (log.error ? (
          <ErrorMessage error={log.error} />
        ) : (
          <pre className="log">{log.data?.log || "No output yet."}</pre>
        ))}
    </section>
  );
}
