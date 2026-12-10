import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AsyncForm } from "../../components/ui";
import { trafficMemory } from "../../components/TrafficCharts";
import { useLiveFeed } from "../../providers/LiveProvider";
import { request } from "../../services/api";
import type { EnvironmentLimits, OOMEvent } from "../../services/types";
import "./ResourceLimits.css";

export interface EnvironmentLimitsResponse {
  environment_id: string;
  environment: string;
  limits: EnvironmentLimits;
  defaults: EnvironmentLimits;
  version: number;
}

export function useEnvironmentLimits(path: string | null) {
  return useQuery({
    queryKey: ["environment-limits", path],
    queryFn: ({ signal }) =>
      request<EnvironmentLimitsResponse>(
        `${path}/limits`,
        undefined,
        "GET",
        signal,
      ),
    enabled: Boolean(path),
  });
}

export function useOOMEvents(projectId: string): OOMEvent[] {
  const feed = useLiveFeed<{ events?: OOMEvent[] }>({
    topic: "oom",
    project_id: projectId,
  });
  return Array.isArray(feed.data?.events) ? feed.data.events : [];
}

export function effectiveLimits(data?: EnvironmentLimitsResponse) {
  return {
    memory_mb: data?.limits.memory_mb || data?.defaults.memory_mb || 0,
    cpus: data?.limits.cpus || data?.defaults.cpus || 0,
    pids_limit: data?.limits.pids_limit || data?.defaults.pids_limit || 0,
  };
}

const formatMemory = (mb: number) =>
  mb >= 1024 && mb % 1024 === 0 ? `${mb / 1024} GiB` : `${mb} MiB`;

export const oomTime = (event: OOMEvent) =>
  new Date(
    event.finished_at.startsWith("0001") || !Date.parse(event.finished_at)
      ? event.detected_at * 1000
      : event.finished_at,
  ).toLocaleString();

function fallback(value: number | undefined, format: (n: number) => string) {
  return value ? `Platform default: ${format(value)}` : "Unlimited";
}

export function EnvironmentResources({
  path,
  projectId,
  environmentId,
  editable,
  onSave,
}: {
  path: string;
  projectId: string;
  environmentId: string;
  editable: boolean;
  onSave: (message: string) => Promise<void>;
}) {
  const query = useEnvironmentLimits(path);
  const events = useOOMEvents(projectId).filter(
    (e) => e.environment_id === environmentId,
  );
  if (query.error)
    return (
      <p className="panel panel-pad small muted">
        Resource limits are unavailable.
      </p>
    );
  return (
    <>
      {query.data?.limits && (
        <LimitsForm
          key={query.data.version}
          path={path}
          data={query.data}
          editable={editable}
          onSave={onSave}
        />
      )}
      <OOMKills events={events} />
    </>
  );
}

function LimitsForm({
  path,
  data,
  editable,
  onSave,
}: {
  path: string;
  data: EnvironmentLimitsResponse;
  editable: boolean;
  onSave: (message: string) => Promise<void>;
}) {
  const client = useQueryClient();
  const { limits, defaults, version } = data;
  const memory = limits.memory_mb ?? 0;
  const [unit, setUnit] = useState<"MiB" | "GiB">(
    memory >= 1024 && memory % 1024 === 0 ? "GiB" : "MiB",
  );
  async function save(body: object | undefined, method: "PUT" | "DELETE") {
    const next = await request<EnvironmentLimitsResponse>(
      `${path}/limits`,
      body,
      method,
    );
    client.setQueryData(["environment-limits", path], next);
    await onSave(
      method === "DELETE"
        ? "Resource limits cleared"
        : "Resource limits saved. They apply on the next deploy.",
    );
  }
  return (
    <AsyncForm
      className="panel panel-pad project-form resource-limits"
      disabled={!editable}
      onSubmit={async (form) => {
        const amount = Number(form.get("memory") || 0);
        await save(
          {
            version,
            memory_mb: Math.round(amount * (unit === "GiB" ? 1024 : 1)),
            cpus: Number(form.get("cpus") || 0),
            pids_limit: Number(form.get("pids") || 0),
          },
          "PUT",
        );
      }}
    >
      <h2>Container limits</h2>
      <p className="small muted">
        Applied to every container in this environment on the next deploy. Leave
        a field empty to keep the platform default.
      </p>
      <div className="resource-limit-fields">
        <label>
          Memory
          <span className="resource-limit-input">
            <input
              name="memory"
              type="number"
              min="0"
              step="any"
              defaultValue={
                memory ? (unit === "GiB" ? memory / 1024 : memory) : ""
              }
              placeholder={fallback(defaults.memory_mb, formatMemory)}
            />
            <select
              aria-label="Memory unit"
              value={unit}
              onChange={(event) => setUnit(event.target.value as typeof unit)}
            >
              <option>MiB</option>
              <option>GiB</option>
            </select>
          </span>
        </label>
        <label>
          CPU (cores)
          <input
            name="cpus"
            type="number"
            min="0"
            step="0.01"
            defaultValue={limits.cpus || ""}
            placeholder={fallback(defaults.cpus, (n) => `${n} cores`)}
          />
        </label>
        <label>
          Processes (PIDs)
          <input
            name="pids"
            type="number"
            min="0"
            step="1"
            defaultValue={limits.pids_limit || ""}
            placeholder={fallback(defaults.pids_limit, String)}
          />
        </label>
      </div>
      {editable && (
        <div className="deployment-actions">
          <button
            type="button"
            disabled={!limits.memory_mb && !limits.cpus && !limits.pids_limit}
            onClick={() => save(undefined, "DELETE")}
          >
            Clear limits
          </button>
          <button className="primary">Save limits</button>
        </div>
      )}
    </AsyncForm>
  );
}

function OOMKills({ events }: { events: OOMEvent[] }) {
  return (
    <section className="panel" aria-label="Out-of-memory kills">
      <div className="panel-pad resource-oom-head">
        <h2>Out-of-memory kills</h2>
        <span className="small muted">
          Reported by Docker when a container exceeds its memory limit
        </span>
      </div>
      {events.map((e) => (
        <div className="resource-oom-row" key={e.id}>
          <strong>{e.container}</strong>
          <span>
            Exit {e.exit_code}
            {e.memory_limit_bytes
              ? ` · limit ${trafficMemory(e.memory_limit_bytes)}`
              : ""}
          </span>
          <time>{oomTime(e)}</time>
        </div>
      ))}
      {!events.length && (
        <p className="panel-pad small muted">
          No containers in this environment have been killed for running out of
          memory.
        </p>
      )}
    </section>
  );
}

export function UsageBar({
  label,
  value,
  max,
  text,
}: {
  label: string;
  value: number;
  max: number;
  text: string;
}) {
  const ratio = max > 0 ? Math.min(value / max, 1) : 0;
  return (
    <div
      className={`usage-bar ${ratio >= 0.9 ? "is-high" : ""}`}
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max || undefined}
      aria-valuenow={value}
      aria-valuetext={text}
    >
      <span className="usage-bar-label">
        {label}
        <span>{text}</span>
      </span>
      <span className="usage-bar-track">
        {max > 0 && <span style={{ width: `${ratio * 100}%` }} />}
      </span>
    </div>
  );
}
