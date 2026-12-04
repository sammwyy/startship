import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLiveFeed } from "../providers/LiveProvider";
import { download, request } from "../services/api";
import type { LiveSubscription } from "../services/live";
import { ErrorMessage, Loading } from "./ui";
import { trafficMemory, trafficMS, trafficNumber } from "./TrafficCharts";
import "./ObservabilityHistory.css";

interface Point {
  at: number;
  metric: string;
  labels: { status_class?: string };
  count: number;
  sum: number;
  min: number;
  max: number;
  partial: boolean;
}

interface History {
  from: number;
  to: number;
  step: number;
  points: Point[];
  deployments?: { deployment_id: string; at: number; state: string }[];
  dropped_samples?: number;
  dropped_export_batches?: number;
}

const ranges = [
  { label: "Live", seconds: 0, step: 60 },
  { label: "24 hours", seconds: 86400, step: 60 },
  { label: "7 days", seconds: 604800, step: 3600 },
  { label: "30 days", seconds: 2592000, step: 3600 },
];
const liveWindows = [
  { label: "Live · 5m", seconds: 300, step: 60 },
  { label: "Live · 15m", seconds: 900, step: 60 },
  { label: "Live · 1h", seconds: 3600, step: 60 },
];

const requestCharts = [
  { metric: "http.requests", label: "Requests", format: trafficNumber },
  {
    metric: "http.latency_ms",
    label: "Response time",
    format: (v: number) => `${trafficMS(v)} ms`,
  },
];
const resourceCharts = [
  {
    metric: "cpu.percent",
    label: "CPU usage",
    format: (v: number) => `${v.toFixed(1)}%`,
  },
  { metric: "memory.bytes", label: "Memory used", format: trafficMemory },
  { metric: "disk.bytes", label: "Disk used", format: trafficMemory },
];

function MetricPlot({
  title,
  series,
  history,
  expanded,
}: {
  title: (typeof requestCharts)[number];
  series: Point[];
  history: History;
  expanded: boolean;
}) {
  const buckets = new Map<
    number,
    { sum: number; count: number; partial: boolean }
  >();
  for (const p of series) {
    const b = buckets.get(p.at) ?? { sum: 0, count: 0, partial: false };
    b.sum += p.sum;
    b.count += p.count;
    b.partial ||= p.partial;
    buckets.set(p.at, b);
  }
  const values = [...buckets]
    .map(
      ([at, b]) =>
        [
          at,
          title.metric === "http.requests" ? b.sum : b.sum / b.count,
        ] as const,
    )
    .sort((a, b) => a[0] - b[0]);
  const high = Math.max(
    title.metric === "http.requests" ? 2 : 1,
    ...values.map(([, n]) => n),
  );
  const x = (at: number) =>
    Math.min(
      98,
      Math.max(2, ((at - history.from) / (history.to - history.from)) * 100),
    );
  const top = expanded ? 6 : 10;
  const bottom = 100 - top;
  const y = (n: number) => bottom - (n / high) * (bottom - top);
  const line = values
    .map(
      ([at, n], i) =>
        `${i && at - values[i - 1][0] === history.step ? "L" : "M"}${x(at)} ${y(n)}`,
    )
    .join(" ");
  const latest = values.at(-1);
  const partial = latest && buckets.get(latest[0])?.partial;
  return (
    <div className="observability-plot">
      <div className="observability-plot-head">
        <h3>{title.label}</h3>
        {latest && (
          <span className="observability-latest">
            Latest bucket{partial ? " (partial)" : ""}{" "}
            <strong>{title.format(latest[1])}</strong>
          </span>
        )}
      </div>
      {values.length || expanded ? (
        <div
          className="observability-chart"
          role="img"
          aria-label={`${title.label} trend`}
        >
          <div className="observability-scale" aria-hidden="true">
            {[high, high / 2, 0].map((n) => (
              <span key={n}>{title.format(n)}</span>
            ))}
          </div>
          <div className="observability-series">
            <svg
              aria-hidden="true"
              viewBox="0 0 100 100"
              preserveAspectRatio="none"
            >
              <path
                className="observability-gridline"
                d={`M0 ${top} H100 M0 50 H100 M0 ${bottom} H100`}
              />
              <path className="observability-line" d={line} />
              {history.deployments?.map((d) => (
                <line
                  key={d.deployment_id}
                  className={`observability-marker ${d.state === "failed" ? "failed" : ""}`}
                  x1={x(d.at)}
                  x2={x(d.at)}
                  y1={top}
                  y2={bottom}
                >
                  <title>
                    {d.state} · {new Date(d.at * 1000).toLocaleString()}
                  </title>
                </line>
              ))}
            </svg>
            {values.map(([at, n]) => (
              <span
                key={at}
                className={`observability-sample${buckets.get(at)?.partial ? " partial" : ""}`}
                style={{ left: `${x(at)}%`, top: `${y(n)}%` }}
                title={`${new Date(at * 1000).toLocaleString()} · ${title.format(n)}${buckets.get(at)?.partial ? " (partial)" : ""}`}
              />
            ))}
            {!values.length && (
              <p className="observability-no-samples">
                No samples in this range
              </p>
            )}
          </div>
        </div>
      ) : (
        <p className="observability-no-samples">No samples in this range</p>
      )}
    </div>
  );
}

export function ObservabilityHistory({
  path,
  subscription,
  kind,
  renderLive,
}: {
  path: string;
  subscription: Extract<LiveSubscription, { topic: "metrics" }>;
  kind: "traffic" | "service" | "node";
  renderLive?: (seconds: number) => ReactNode;
}) {
  const [range, selectRange] = useState({ index: 0, to: 0 });
  const [exportError, setExportError] = useState<unknown>(null);
  const [exporting, setExporting] = useState(false);
  const options = renderLive ? [...liveWindows, ...ranges.slice(1)] : ranges;
  const selected = options[range.index];
  const isLive = range.index < (renderLive ? liveWindows.length : 1);
  const showRollups = !isLive || !renderLive;
  const to = range.to || Math.ceil(Date.now() / 1000 / 60) * 60;
  const params = new URLSearchParams({
    from: String(to - (selected.seconds || 600)),
    to: String(to),
    step: String(selected.step),
  });
  const live = useLiveFeed<History>(
    showRollups && isLive ? subscription : null,
  );
  const query = useQuery({
    queryKey: ["observability", path, range],
    queryFn: ({ signal }) =>
      request<History>(`${path}?${params}`, undefined, "GET", signal),
    enabled: !isLive,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const history = isLive ? live.data : query.data;
  async function exportHistory(format: "csv" | "json") {
    setExportError(null);
    setExporting(true);
    try {
      await download(
        `${path}/export?${params}&format=${format}`,
        `metrics.${format}`,
      );
    } catch (error) {
      setExportError(error);
    } finally {
      setExporting(false);
    }
  }
  const charts =
    kind === "traffic"
      ? requestCharts
      : resourceCharts.slice(0, kind === "node" ? 3 : 2);
  const expanded = kind === "traffic" && !isLive;
  return (
    <section
      className="observability-history"
      aria-label={
        kind === "traffic"
          ? "Traffic history"
          : kind === "node"
            ? "Host trends"
            : "Resource usage"
      }
    >
      <div className="observability-heading">
        <div>
          <h2>
            {kind === "traffic"
              ? "Traffic history"
              : kind === "node"
                ? "Host trends"
                : "Resource usage"}
          </h2>
          <p>
            {showRollups
              ? `Stored rollups · ${selected.step === 60 ? "minute" : "hourly"} buckets${isLive ? " · last 10 minutes" : ""}`
              : "Live totals for the selected window"}
          </p>
        </div>
        <div
          className="traffic-window"
          role="group"
          aria-label="History time range"
        >
          {options.map((option, index) => (
            <button
              key={option.label}
              aria-pressed={range.index === index}
              onClick={() =>
                selectRange({
                  index,
                  to: Math.ceil(Date.now() / 1000 / option.step) * option.step,
                })
              }
            >
              {option.label}
            </button>
          ))}
        </div>
      </div>
      {!showRollups && renderLive?.(selected.seconds)}
      <ErrorMessage error={isLive ? live.error : query.error} />
      {isLive && history && live.status !== "connected" && (
        <p className="small muted" role="status">
          Showing the last received sample. Reconnecting…
        </p>
      )}
      {!isLive && query.isPending ? (
        <Loading label="Loading metrics history…" />
      ) : null}
      {history ? (
        <>
          <div
            className={`observability-plots${expanded ? " observability-plots-expanded" : ""}`}
          >
            {charts.map((title) => (
              <MetricPlot
                key={title.metric}
                title={title}
                series={history.points.filter(
                  (point) => point.metric === title.metric,
                )}
                history={history}
                expanded={expanded}
              />
            ))}
          </div>
          <div className="observability-period">
            <span>{new Date(history.from * 1000).toLocaleString()}</span>
            <span>{new Date(history.to * 1000).toLocaleString()}</span>
          </div>
          {history.deployments?.length ? (
            <p className="small muted">
              {history.deployments.length} deployment events marked on this
              range
            </p>
          ) : null}
          {history.dropped_samples !== undefined && (
            <p className="small muted">
              Dropped samples since startup:{" "}
              {trafficNumber(history.dropped_samples)}
            </p>
          )}
          {history.dropped_export_batches !== undefined && (
            <p className="small muted">
              Dropped export batches since startup:{" "}
              {trafficNumber(history.dropped_export_batches)}
            </p>
          )}
        </>
      ) : showRollups && isLive && !live.error ? (
        <p className="observability-no-samples">Waiting for metric history.</p>
      ) : null}
      {kind === "traffic" && (
        <>
          <div className="observability-exports">
            {(["csv", "json"] as const).map((format) => (
              <button
                key={format}
                className="button"
                disabled={exporting}
                onClick={() => void exportHistory(format)}
              >
                Export {format.toUpperCase()}
              </button>
            ))}
            <span className="small muted">Completed buckets only</span>
          </div>
          <ErrorMessage error={exportError} />
        </>
      )}
    </section>
  );
}
