import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLiveFeed } from "../providers/LiveProvider";
import { request } from "../services/api";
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
}: {
  title: (typeof requestCharts)[number];
  series: Point[];
  history: History;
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
  const high = Math.max(1, ...values.map(([, n]) => n));
  const x = (at: number) =>
    ((at - history.from) / (history.to - history.from)) * 100;
  const y = (n: number) => 37 - (n / high) * 32;
  const line = values
    .map(
      ([at, n], i) =>
        `${i && at - values[i - 1][0] === history.step ? "L" : "M"}${x(at)} ${y(n)}`,
    )
    .join(" ");
  const last = values.at(-1)?.[1];
  return (
    <div className="observability-plot">
      <div className="observability-plot-head">
        <h3>{title.label}</h3>
        <strong>{last === undefined ? "—" : title.format(last)}</strong>
      </div>
      {values.length ? (
        <svg
          role="img"
          aria-label={`${title.label} trend`}
          viewBox="0 0 100 40"
          preserveAspectRatio="none"
        >
          <path
            className="observability-gridline"
            d="M0 5 H100 M0 21 H100 M0 37 H100"
          />
          <path className="observability-line" d={line} />
          {values.map(([at, n]) => (
            <line
              key={at}
              className={
                buckets.get(at)?.partial
                  ? "observability-partial"
                  : "observability-sample"
              }
              x1={x(at)}
              x2={x(at)}
              y1={y(n)}
              y2={y(n) + 0.5}
            />
          ))}
          {history.deployments?.map((d) => (
            <line
              key={d.deployment_id}
              className={`observability-marker ${d.state === "failed" ? "failed" : ""}`}
              x1={x(d.at)}
              x2={x(d.at)}
              y1="4"
              y2="37"
            >
              <title>
                {d.state} · {new Date(d.at * 1000).toLocaleString()}
              </title>
            </line>
          ))}
        </svg>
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
}: {
  path: string;
  subscription: Extract<LiveSubscription, { topic: "metrics" }>;
  kind: "traffic" | "service" | "node";
}) {
  const [range, selectRange] = useState({ index: 0, to: 0 });
  const selected = ranges[range.index];
  const to = range.to || Math.ceil(Date.now() / 1000 / 60) * 60;
  const params = new URLSearchParams({
    from: String(to - (selected.seconds || 600)),
    to: String(to),
    step: String(selected.step),
  });
  const live = useLiveFeed<History>(subscription);
  const query = useQuery({
    queryKey: ["observability", path, range],
    queryFn: ({ signal }) =>
      request<History>(`${path}?${params}`, undefined, "GET", signal),
    enabled: range.index !== 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const history = range.index === 0 ? live.data : query.data;
  const charts =
    kind === "traffic"
      ? requestCharts
      : resourceCharts.slice(0, kind === "node" ? 3 : 2);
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
            Stored rollups · {selected.step === 60 ? "minute" : "hourly"}{" "}
            buckets{range.index === 0 ? " · last 10 minutes" : ""}
          </p>
        </div>
        <div
          className="traffic-window"
          role="group"
          aria-label="History time range"
        >
          {ranges.map((option, index) => (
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
      <ErrorMessage error={range.index === 0 ? live.error : query.error} />
      {range.index === 0 && history && live.status !== "connected" && (
        <p className="small muted" role="status">
          Showing the last received sample. Reconnecting…
        </p>
      )}
      {range.index !== 0 && query.isPending ? (
        <Loading label="Loading metrics history…" />
      ) : null}
      {history ? (
        <>
          <div className="observability-plots">
            {charts.map((title) => (
              <MetricPlot
                key={title.metric}
                title={title}
                series={history.points.filter(
                  (point) => point.metric === title.metric,
                )}
                history={history}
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
      ) : range.index === 0 && !live.error ? (
        <p className="observability-no-samples">Waiting for metric history.</p>
      ) : null}
      {kind === "traffic" && (
        <div className="observability-exports">
          <a
            className="button"
            href={`/api/${path}/export?${params}&format=csv`}
          >
            Export CSV
          </a>
          <a
            className="button"
            href={`/api/${path}/export?${params}&format=json`}
          >
            Export JSON
          </a>
        </div>
      )}
    </section>
  );
}
