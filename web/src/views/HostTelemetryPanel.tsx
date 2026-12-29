import { useState } from "react";
import { ErrorMessage } from "../components/ui";
import { ObservabilityHistory } from "../components/ObservabilityHistory";
import { useLiveFeed } from "../providers/LiveProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import "./HostTelemetryPanel.css";

interface Capacity {
  used_bytes: number;
  total_bytes: number;
}
interface Point {
  at: string;
  cpu_percent: number | null;
  memory: Capacity | null;
  disk: Capacity | null;
}
interface Storage {
  type: string;
  size_bytes: number;
  reclaimable_bytes: number;
}
interface Telemetry {
  disk_path: string;
  history: Point[];
  docker: {
    at: string;
    storage: Storage[] | null;
    builder_cache: Storage | null;
    containers:
      | {
          name: string;
          owner: string;
          owner_type: string;
          cpu_percent: number;
          memory_bytes: number;
        }[]
      | null;
  } | null;
}
interface PruneResult {
  reclaimed_bytes: number;
  warnings?: string[];
}

function bytes(value: number) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
  const step =
    value > 0
      ? Math.min(units.length - 1, Math.floor(Math.log2(value) / 10))
      : 0;
  return `${(value / 1024 ** step).toLocaleString(undefined, { maximumFractionDigits: step ? 1 : 0 })} ${units[step]}`;
}

const percent = (value: number) => `${value.toFixed(1)}%`;
const utilization = (value: Capacity | null) =>
  value ? (value.used_bytes / value.total_bytes) * 100 : null;

function Sparkline({
  label,
  series,
}: {
  label: string;
  series: (number | null)[];
}) {
  let previous = false;
  const first = series.findIndex((sample) => sample !== null);
  const intervals = Math.max(1, series.length - first - 1);
  const path = series
    .map((sample, index) => {
      if (sample === null) {
        previous = false;
        return "";
      }
      const x = 1 + ((index - first) * 58) / intervals;
      const y = 30 - Math.max(0, Math.min(100, sample)) * 0.28;
      const point = `${previous ? "L" : "M"}${x} ${y.toFixed(2)}`;
      previous = true;
      return point;
    })
    .join(" ");
  return (
    <svg
      className="telemetry-sparkline"
      role="img"
      aria-label={`${label} history`}
      viewBox="0 0 60 32"
      preserveAspectRatio="none"
    >
      <path className="telemetry-chart-grid" d="M0 2 H60 M0 16 H60 M0 30 H60" />
      <path className="telemetry-chart-line" d={path} />
    </svg>
  );
}

function Metric({
  label,
  value,
  detail,
  series,
}: {
  label: string;
  value: number | null;
  detail: string;
  series: (number | null)[];
}) {
  return (
    <div className="telemetry-metric">
      <div className="telemetry-label">{label}</div>
      <div className="telemetry-value">
        {value === null ? "—" : percent(value)}
      </div>
      <div className="telemetry-detail">{detail}</div>
      <Sparkline label={label} series={series} />
    </div>
  );
}

const capacityDetail = (capacity: Capacity | null | undefined) =>
  capacity
    ? `${bytes(capacity.used_bytes)} / ${bytes(capacity.total_bytes)}`
    : "Unavailable";

export function HostTelemetryPanel() {
  const { data, error, status } = useLiveFeed<Telemetry>({
    topic: "system_telemetry",
  });
  const ui = useUI();
  const [pruning, setPruning] = useState(false);
  const [pruneResult, setPruneResult] = useState<PruneResult>();
  const history = data?.history ?? [];
  const sample = history.at(-1);
  const docker = data?.docker;

  function confirmPrune() {
    ui.dialog({
      title: "Prune unused Docker data?",
      description:
        "Remove dangling images and unused build cache. Startship keeps deployment images. Containers and volumes are never deleted. Future builds may take longer.",
      submit: "Prune unused data",
      onSubmit: async () => {
        setPruning(true);
        setPruneResult(undefined);
        try {
          setPruneResult(
            await request<PruneResult>("system/prune", { confirm: true }),
          );
        } finally {
          setPruning(false);
        }
      },
    });
  }

  return (
    <section
      className="settings-stack host-telemetry"
      aria-labelledby="host-telemetry-title"
    >
      <header className="section-head">
        <div>
          <h2 id="host-telemetry-title">Host telemetry</h2>
          <p className="small muted">
            Host capacity and Docker workloads across all workspaces.
          </p>
        </div>
        {sample && (
          <time dateTime={sample.at} className="telemetry-detail">
            Sampled {new Date(sample.at).toLocaleTimeString()}
          </time>
        )}
      </header>
      <ErrorMessage error={error} />
      {!error && status !== "connected" && (
        <p className="small muted">Waiting for the telemetry connection…</p>
      )}
      <div className="panel telemetry-metrics">
        <Metric
          label="CPU usage"
          value={sample?.cpu_percent ?? null}
          detail={
            sample?.cpu_percent == null
              ? "Waiting for CPU sample"
              : "Across all logical cores"
          }
          series={history.map((point) => point.cpu_percent)}
        />
        <Metric
          label="Memory usage"
          value={utilization(sample?.memory ?? null)}
          detail={capacityDetail(sample?.memory)}
          series={history.map((point) => utilization(point.memory))}
        />
        <Metric
          label="Disk usage"
          value={utilization(sample?.disk ?? null)}
          detail={`${capacityDetail(sample?.disk)}${data?.disk_path ? ` · ${data.disk_path}` : ""}`}
          series={history.map((point) => utilization(point.disk))}
        />
      </div>
      <ObservabilityHistory
        kind="node"
        path="system/nodes/local/metrics"
        subscription={{ topic: "metrics", node_id: "local" }}
      />
      <div className="telemetry-docker">
        <section
          className="panel panel-pad telemetry-storage"
          aria-labelledby="docker-storage-title"
        >
          <div className="section-head">
            <div>
              <h2 id="docker-storage-title">Docker storage</h2>
              <p className="small muted">Space by resource type</p>
            </div>
            <button type="button" onClick={confirmPrune} disabled={pruning}>
              {" "}
              {pruning ? "Pruning…" : "Prune unused"}
            </button>
          </div>
          {docker?.storage ? (
            <div className="telemetry-table-wrap">
              <table className="telemetry-table">
                <thead>
                  <tr>
                    <th scope="col">Resource</th>
                    <th scope="col">Usage</th>
                    <th scope="col">Reclaimable</th>
                  </tr>
                </thead>
                <tbody>
                  {docker.storage.map((item) => (
                    <tr key={item.type}>
                      <th scope="row">{item.type}</th>
                      <td>{bytes(item.size_bytes)}</td>
                      <td>{bytes(item.reclaimable_bytes)}</td>
                    </tr>
                  ))}
                  <tr>
                    <th scope="row">Project builder cache</th>
                    <td>
                      {docker.builder_cache
                        ? bytes(docker.builder_cache.size_bytes)
                        : "—"}
                    </td>
                    <td>
                      {docker.builder_cache
                        ? bytes(docker.builder_cache.reclaimable_bytes)
                        : "—"}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          ) : (
            <p className="small muted">
              {docker
                ? "Docker storage unavailable."
                : "Waiting for Docker storage sample…"}
            </p>
          )}
          <p className="small muted telemetry-footnote">
            Project builder cache is shown separately and may already be counted
            in local volumes. Only dangling images and unused cache are pruned.
          </p>
          {pruneResult && (
            <div className="telemetry-prune-result" role="status">
              <strong>Reclaimed {bytes(pruneResult.reclaimed_bytes)}</strong>
              {!!pruneResult.warnings?.length && (
                <ul>
                  {pruneResult.warnings.map((warning, index) => (
                    <li key={index}>{warning}</li>
                  ))}
                </ul>
              )}
            </div>
          )}
        </section>
        <section
          className="panel panel-pad"
          aria-labelledby="telemetry-containers-title"
        >
          <div className="section-head">
            <div>
              <h2 id="telemetry-containers-title">Top containers</h2>
              <p className="small muted">
                Running Startship workloads · ranked by CPU
              </p>
            </div>
          </div>
          {docker?.containers?.length ? (
            <div className="telemetry-table-wrap">
              <table className="telemetry-table">
                <thead>
                  <tr>
                    <th scope="col">Container</th>
                    <th scope="col">Owner</th>
                    <th scope="col">CPU</th>
                    <th scope="col">Memory</th>
                  </tr>
                </thead>
                <tbody>
                  {docker.containers.map((container) => (
                    <tr key={container.name}>
                      <th scope="row">
                        <span
                          className="telemetry-container-name"
                          title={container.name}
                        >
                          {container.name}
                        </span>
                      </th>
                      <td>
                        <span className="telemetry-owner-type">
                          {container.owner_type}
                        </span>{" "}
                        {container.owner}
                      </td>
                      <td>{percent(container.cpu_percent)}</td>
                      <td>{bytes(container.memory_bytes)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p className="small muted">
              {!docker
                ? "Waiting for container sample…"
                : docker.containers
                  ? "No running Startship containers."
                  : "Container stats unavailable."}
            </p>
          )}
        </section>
      </div>
    </section>
  );
}
