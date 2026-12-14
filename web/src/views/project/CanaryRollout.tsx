import { useState } from "react";
import { ServicePicker } from "../../components/ServiceUI";
import { useProject } from "../../layouts/ProjectLayout";
import { useUI } from "../../providers/UIProvider";
import { hasProjectSource } from "../../lib/project";
import { request } from "../../services/api";
import "./CanaryRollout.css";

type Policy = {
  weight: number;
  sticky: boolean;
  header_override: boolean;
  guardrail: { error_rate: number; min_requests: number } | null;
};

type Sample = { requests: number; error_rate: number; p95_ms: number | null };

export type CanaryStatus = {
  stable_deployment_id?: string;
  rollout: { deployment_id: string; state: string; policy: Policy } | null;
  metrics: { stable: Sample; canary: Sample } | null;
  can_manage: boolean;
  last_outcome?: string;
};

const defaults: Policy = {
  weight: 0,
  sticky: false,
  header_override: false,
  guardrail: null,
};
const count = new Intl.NumberFormat("en");
const decimal = new Intl.NumberFormat("en", { maximumFractionDigits: 2 });

function metricCells(sample: Sample) {
  return (
    <>
      <td>{count.format(sample.requests)}</td>
      <td>{sample.requests ? `${decimal.format(sample.error_rate)}%` : "—"}</td>
      <td>
        {sample.p95_ms === null ? "—" : `${decimal.format(sample.p95_ms)} ms`}
      </td>
    </>
  );
}

export function CanaryRollout({
  status,
  unavailable,
  busy,
}: {
  status?: CanaryStatus;
  unavailable: boolean;
  busy: boolean;
}) {
  const { project, environment, releases } = useProject();
  const ui = useUI();
  const [starting, setStarting] = useState(false);
  const [draft, setDraft] = useState<{ id?: string; policy: Policy }>();
  const [source, setSource] = useState("latest");
  const [pending, setPending] = useState(false);
  const rollout = status?.rollout;
  const policy =
    draft && draft.id === rollout?.deployment_id
      ? draft.policy
      : (rollout?.policy ?? defaults);
  const live = rollout?.state === "running";
  const enabled = environment?.state === "enabled";
  const canEdit = status?.can_manage && !pending && !unavailable;
  function releaseLabel(id?: string) {
    return (releases.find((release) => release.id === id)?.commit || id)?.slice(
      0,
      8,
    );
  }
  const stableLabel = releaseLabel(status?.stable_deployment_id);
  const options = [
    ...(hasProjectSource(project)
      ? [{ value: "latest", label: "Build current source" }]
      : []),
    ...releases
      .filter(
        (r) => ["running", "superseded"].includes(r.status) && !r.preview_id,
      )
      .map((r) => ({
        value: r.id,
        label: `Reuse ${r.commit?.slice(0, 7) || r.id.slice(0, 8)}${r.id === status?.stable_deployment_id ? " · Stable" : ""}`,
      })),
  ];
  const selected = options.some((o) => o.value === source)
    ? source
    : (options[0]?.value ?? "");
  const valid =
    !policy.guardrail ||
    (Number.isFinite(policy.guardrail.error_rate) &&
      policy.guardrail.error_rate >= 0 &&
      policy.guardrail.error_rate <= 100 &&
      Number.isInteger(policy.guardrail.min_requests) &&
      policy.guardrail.min_requests > 0);
  const dirty = JSON.stringify(policy) !== JSON.stringify(rollout?.policy);
  function change(patch: Partial<Policy>) {
    setDraft({ id: rollout?.deployment_id, policy: { ...policy, ...patch } });
  }
  async function action(kind: "start" | "save" | "promote" | "abort") {
    const path = `projects/${project.id}/environments/${environment?.id}/canary`;
    setPending(true);
    try {
      if (kind === "start") {
        await request(path, {
          policy,
          source_deployment_id: selected === "latest" ? "" : selected,
        });
        setStarting(false);
      } else if (kind === "save") {
        await request(
          path,
          { policy, deployment_id: rollout?.deployment_id },
          "PUT",
        );
      } else {
        await request(`${path}/${kind}`, {
          deployment_id: rollout?.deployment_id,
        });
      }
      setDraft(undefined);
      ui.notify(
        {
          start: "Canary deployment queued",
          save: "Traffic split updated",
          promote: "Canary promoted to stable",
          abort: "Canary aborted. All traffic is back on stable.",
        }[kind],
      );
    } finally {
      setPending(false);
    }
  }
  return (
    <section
      className={`panel canary-panel${!rollout && !starting ? " canary-idle" : ""}`}
      aria-label="Canary rollout"
    >
      <header className="canary-header">
        <div>
          <h2>Canary rollout</h2>
          <p role={unavailable || (rollout && !live) ? "status" : undefined}>
            {unavailable ? (
              "Live rollout status is unavailable."
            ) : !status ? (
              "Loading rollout status…"
            ) : starting ? (
              "Run a second release alongside stable without replacing it."
            ) : rollout ? (
              live ? (
                "Compare release performance and manage the traffic split."
              ) : (
                <>
                  Preparing release{" "}
                  <code>{releaseLabel(rollout.deployment_id)}</code>. Stable
                  still serves 100% of traffic.
                </>
              )
            ) : status.last_outcome === "canary_guardrail" ? (
              "Auto-rollback returned all traffic to stable after the canary exceeded its 5xx limit."
            ) : status.last_outcome === "canary_aborted" ? (
              "Canary aborted. Stable serves 100% of traffic."
            ) : stableLabel ? (
              <>
                Stable <code>{stableLabel}</code> serves 100% of traffic.
              </>
            ) : (
              "Deploy a stable release before starting a canary."
            )}
          </p>
        </div>
        {status?.can_manage && !rollout && !starting && (
          <button
            disabled={
              !canEdit || !enabled || !stableLabel || busy || !options.length
            }
            onClick={() => setStarting(true)}
          >
            Set up canary
          </button>
        )}
      </header>
      {live && rollout && (
        <div className="canary-comparison">
          <div className="canary-allocations">
            <span>
              Stable <strong>{100 - rollout.policy.weight}%</strong>
            </span>
            <span>
              Canary <strong>{rollout.policy.weight}%</strong>
            </span>
          </div>
          <div className="canary-track" aria-hidden="true">
            <div style={{ width: `${rollout.policy.weight}%` }} />
          </div>
          {status?.metrics && (
            <table aria-label="Stable and canary request metrics">
              <thead>
                <tr>
                  <th scope="col">Release</th>
                  <th scope="col">Requests</th>
                  <th scope="col">5xx rate</th>
                  <th scope="col">p95 latency</th>
                </tr>
              </thead>
              <tbody>
                <tr>
                  <th scope="row">
                    Stable <code>{stableLabel}</code>
                  </th>
                  {metricCells(status.metrics.stable)}
                </tr>
                <tr>
                  <th scope="row">
                    Canary <code>{releaseLabel(rollout.deployment_id)}</code>
                  </th>
                  {metricCells(status.metrics.canary)}
                </tr>
              </tbody>
            </table>
          )}
        </div>
      )}
      {(starting || (live && status?.can_manage)) && (
        <form
          className="canary-form"
          onSubmit={(event) => {
            event.preventDefault();
            ui.run(() => action(starting ? "start" : "save"));
          }}
        >
          {starting && (
            <>
              <ServicePicker
                label="Canary release"
                value={selected}
                options={options}
                onChange={setSource}
                disabled={!canEdit}
              />
              <p className="muted small">
                Check that both versions can safely run against the same data
                and services.
              </p>
            </>
          )}
          <fieldset disabled={!canEdit || !enabled}>
            <legend>Traffic split controls</legend>
            <label className="canary-weight">
              <span>
                Canary traffic <strong>{policy.weight}%</strong>
              </span>
              <input
                type="range"
                min={0}
                max={100}
                value={policy.weight}
                onChange={(event) =>
                  change({ weight: Number(event.target.value) })
                }
              />
            </label>
            <div className="canary-options">
              <label>
                <input
                  type="checkbox"
                  checked={policy.sticky}
                  onChange={(event) => change({ sticky: event.target.checked })}
                />{" "}
                Sticky assignment
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={policy.header_override}
                  onChange={(event) =>
                    change({ header_override: event.target.checked })
                  }
                />{" "}
                QA header override
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(policy.guardrail)}
                  onChange={(event) =>
                    change({
                      guardrail: event.target.checked
                        ? { error_rate: 5, min_requests: 100 }
                        : null,
                    })
                  }
                />{" "}
                Auto-rollback
              </label>
            </div>
            {policy.header_override && (
              <p className="muted small">
                Clients can bypass the split with{" "}
                <code>x-startship-release: canary</code> or <code>stable</code>.
              </p>
            )}
            {policy.guardrail && (
              <div className="canary-thresholds">
                <label>
                  Max 5xx rate (%)
                  <input
                    required
                    type="number"
                    min="0"
                    max="100"
                    step="any"
                    value={
                      Number.isNaN(policy.guardrail.error_rate)
                        ? ""
                        : policy.guardrail.error_rate
                    }
                    onChange={(event) =>
                      policy.guardrail &&
                      change({
                        guardrail: {
                          ...policy.guardrail,
                          error_rate: event.target.valueAsNumber,
                        },
                      })
                    }
                  />
                </label>
                <label>
                  Minimum canary requests
                  <input
                    required
                    type="number"
                    min="1"
                    step="1"
                    value={
                      Number.isNaN(policy.guardrail.min_requests)
                        ? ""
                        : policy.guardrail.min_requests
                    }
                    onChange={(event) =>
                      policy.guardrail &&
                      change({
                        guardrail: {
                          ...policy.guardrail,
                          min_requests: event.target.valueAsNumber,
                        },
                      })
                    }
                  />
                </label>
              </div>
            )}
          </fieldset>
          <div className="canary-actions">
            {starting ? (
              <>
                <button
                  type="button"
                  disabled={pending}
                  onClick={() => {
                    setStarting(false);
                    setDraft(undefined);
                  }}
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  className="primary"
                  disabled={!canEdit || !enabled || !valid || !selected}
                >
                  Start canary
                </button>
              </>
            ) : (
              <>
                <button
                  type="submit"
                  className="canary-save"
                  disabled={!canEdit || !enabled || !valid || !dirty}
                >
                  Save split
                </button>
                <button
                  type="button"
                  className="danger"
                  disabled={!canEdit}
                  onClick={() => ui.run(() => action("abort"))}
                >
                  Abort canary
                </button>
                <button
                  type="button"
                  className="primary"
                  disabled={!canEdit || !enabled}
                  onClick={() => ui.run(() => action("promote"))}
                >
                  Promote canary
                </button>
              </>
            )}
          </div>
        </form>
      )}
    </section>
  );
}
