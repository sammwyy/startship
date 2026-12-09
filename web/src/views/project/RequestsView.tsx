import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useProject } from "../../layouts/ProjectLayout";
import { useLiveConnection, useLiveStatus } from "../../providers/LiveProvider";
import { request } from "../../services/api";
import type {
  CapturedBody,
  CapturedHeader,
  CapturedRequest,
  CapturedRequestSummary,
  ReplayResult,
  RequestsSnapshot,
} from "../../services/types";
import { ProjectHeading } from "../../components/ProjectHeading";
import { Icon } from "../../components/Icon";
import { Empty, ErrorMessage, Loading } from "../../components/ui";
import { trafficMS, trafficTime } from "../../components/TrafficCharts";
import "./RequestsView.css";

const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"];
const STATUS_CLASSES = ["2xx", "3xx", "4xx", "5xx"];

export interface RequestFilters {
  method: string;
  status: string;
  path: string;
}

export function matchesRequest(r: CapturedRequestSummary, f: RequestFilters) {
  if (f.method && r.method !== f.method) return false;
  if (f.status && String(r.status)[0] !== f.status[0]) return false;
  const needle = f.path.trim().toLowerCase();
  return (
    !needle ||
    `${r.path}${r.query ? `?${r.query}` : ""}`.toLowerCase().includes(needle)
  );
}

export function formatBytes(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1048576) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / 1048576).toFixed(1)} MiB`;
}

function statusClass(status: number) {
  return status >= 500 ? "server-error" : status >= 400 ? "client-error" : "";
}

function target(r: CapturedRequestSummary) {
  return r.query ? `${r.path}?${r.query}` : r.path;
}

function useLiveRequests(projectId: string, environmentId: string) {
  const connection = useLiveConnection();
  const [state, setState] = useState<{
    data?: RequestsSnapshot;
    error?: Error;
  }>({});
  useEffect(() => {
    if (!connection) return;
    setState({});
    return connection.subscribe(
      {
        topic: "requests",
        project_id: projectId,
        environment_id: environmentId,
      },
      (event) => {
        if (event.type === "snapshot")
          setState({ data: event.data as RequestsSnapshot });
        if (event.type === "append")
          setState((prev) => {
            if (!prev.data) return prev;
            const seen = new Set(prev.data.requests.map((r) => r.id));
            const fresh = (event.data as CapturedRequestSummary[]).filter(
              (r) => !seen.has(r.id),
            );
            return {
              data: {
                ...prev.data,
                requests: [...prev.data.requests, ...fresh].slice(
                  -prev.data.capacity,
                ),
              },
            };
          });
        if (event.type === "error")
          setState({
            error: new Error(
              event.error === "forbidden"
                ? "You do not have access to requests for this environment."
                : event.error || "Live requests unavailable",
            ),
          });
      },
    );
  }, [connection, projectId, environmentId]);
  return state;
}

function HeaderList({ headers }: { headers: CapturedHeader[] }) {
  if (!headers.length) return <p className="requests-none">No headers</p>;
  return (
    <dl className="requests-headers">
      {headers.map((h, i) => (
        <div key={`${h.name}-${i}`}>
          <dt>{h.name}</dt>
          <dd className={h.redacted ? "redacted" : undefined}>
            {h.value}
            {h.redacted && (
              <span className="requests-redacted-tag">redacted</span>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

function prettyBody(body: CapturedBody) {
  if (body.encoding !== "text" || body.truncated) return body.data;
  try {
    return JSON.stringify(JSON.parse(body.data), null, 2);
  } catch {
    return body.data;
  }
}

function BodyBlock({
  title,
  body,
  size,
  capturing,
}: {
  title: string;
  body?: CapturedBody;
  size: number;
  capturing: boolean;
}) {
  return (
    <section className="requests-section">
      <h3>
        {title}
        <span>{formatBytes(size)}</span>
      </h3>
      {body ? (
        <>
          <pre className="requests-body">{prettyBody(body)}</pre>
          {(body.truncated || body.encoding === "base64" || body.redacted) && (
            <p className="requests-none">
              {[
                body.truncated && "Truncated to the capture limit",
                body.encoding === "base64" && "Binary data shown as base64",
                body.redacted && "Sensitive fields redacted",
              ]
                .filter(Boolean)
                .join(" · ")}
            </p>
          )}
        </>
      ) : (
        <p className="requests-none">
          {size === 0
            ? "Empty body"
            : capturing
              ? "Body was not captured"
              : "Body capture is off for this environment"}
        </p>
      )}
    </section>
  );
}

function RequestDrawer({
  path,
  id,
  canReplay,
  captureBodies,
  onClose,
  onOpen,
}: {
  path: string;
  id: string;
  canReplay: boolean;
  captureBodies: boolean;
  onClose: () => void;
  onOpen: (id: string) => void;
}) {
  const detail = useQuery({
    queryKey: ["captured-request", path, id],
    queryFn: ({ signal }) =>
      request<CapturedRequest>(`${path}/${id}`, undefined, "GET", signal),
    retry: false,
  });
  const [copied, setCopied] = useState(false);
  const [replay, setReplay] = useState<{
    busy?: boolean;
    result?: ReplayResult;
    error?: unknown;
  }>({});
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key === "Escape") onClose();
    };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [onClose]);
  const r = detail.data;
  return (
    <aside
      className="requests-drawer"
      role="dialog"
      aria-labelledby="requests-drawer-title"
    >
      <header className="requests-drawer-head">
        <div>
          <span className="requests-kicker">Request details</span>
          <h2 id="requests-drawer-title">
            {r ? (
              <>
                <span className="traffic-method">{r.method}</span>
                <span title={target(r)}>{target(r)}</span>
              </>
            ) : (
              "Loading…"
            )}
          </h2>
        </div>
        <button
          type="button"
          className="requests-icon-button"
          aria-label="Close request details"
          onClick={onClose}
        >
          <Icon name="close" />
        </button>
      </header>
      <ErrorMessage error={detail.error} />
      {r && (
        <div className="requests-drawer-body">
          <div className="requests-facts">
            <div>
              <span>Status</span>
              <strong>
                <span className={`traffic-http ${statusClass(r.status)}`}>
                  {r.status}
                </span>
              </strong>
            </div>
            <div>
              <span>Duration</span>
              <strong>{trafficMS(r.duration_ms)} ms</strong>
            </div>
            <div>
              <span>Time</span>
              <strong>{trafficTime(r.at)}</strong>
            </div>
            <div>
              <span>Client</span>
              <strong>{r.client_ip || "—"}</strong>
            </div>
          </div>
          <p className="requests-url" title={`${r.scheme}://${r.host}`}>
            {r.scheme}://{r.host}
            {target(r)}
            <span>{r.proto}</span>
          </p>
          {r.replay_of && (
            <p className="requests-note">
              Replay of{" "}
              <button
                type="button"
                className="requests-link"
                onClick={() => onOpen(r.replay_of!)}
              >
                {r.replay_of}
              </button>
            </p>
          )}
          <div className="requests-actions">
            <button
              type="button"
              onClick={async () => {
                await navigator.clipboard.writeText(r.curl);
                setCopied(true);
                setTimeout(() => setCopied(false), 1500);
              }}
            >
              <Icon name={copied ? "check" : "copy"} />
              {copied ? "Copied" : "Copy as cURL"}
            </button>
            {canReplay && (
              <button
                type="button"
                className="primary"
                disabled={!!r.replay_blocker || replay.busy}
                title={r.replay_blocker}
                onClick={async () => {
                  setReplay({ busy: true });
                  try {
                    setReplay({
                      result: await request<ReplayResult>(
                        `${path}/${r.id}/replay`,
                        undefined,
                        "POST",
                      ),
                    });
                  } catch (error) {
                    setReplay({ error });
                  }
                }}
              >
                <Icon name="play" />
                {replay.busy ? "Replaying…" : "Replay"}
              </button>
            )}
          </div>
          {canReplay && r.replay_blocker && (
            <p className="requests-note">
              Replay unavailable: {r.replay_blocker}.
            </p>
          )}
          <ErrorMessage error={replay.error} />
          {replay.result && (
            <section className="requests-replay" aria-live="polite">
              <div>
                <span>Replay response</span>
                <span
                  className={`traffic-http ${statusClass(replay.result.status)}`}
                >
                  {replay.result.status}
                </span>
                <span>{trafficMS(replay.result.duration_ms)} ms</span>
              </div>
              {replay.result.request_id && (
                <button
                  type="button"
                  className="requests-link"
                  onClick={() => onOpen(replay.result!.request_id!)}
                >
                  Open captured replay
                </button>
              )}
            </section>
          )}
          <section className="requests-section">
            <h3>Request headers</h3>
            <HeaderList headers={r.request_headers} />
          </section>
          <BodyBlock
            title="Request body"
            body={r.request_body}
            size={r.request_size}
            capturing={captureBodies}
          />
          <section className="requests-section">
            <h3>Response headers</h3>
            <HeaderList headers={r.response_headers} />
          </section>
          <BodyBlock
            title="Response body"
            body={r.response_body}
            size={r.response_size}
            capturing={captureBodies}
          />
          {r.headers_trimmed && (
            <p className="requests-none">
              Some headers were dropped to stay within the capture limit.
            </p>
          )}
        </div>
      )}
    </aside>
  );
}

function CaptureControls({
  path,
  data,
}: {
  path: string;
  data: RequestsSnapshot;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const act = async (body?: object) => {
    setBusy(true);
    setError(undefined);
    try {
      await request(path, body, body ? "PUT" : "DELETE");
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <div className="requests-capture">
        <label className="requests-toggle">
          <input
            type="checkbox"
            role="switch"
            checked={data.enabled}
            disabled={busy}
            onChange={(e) => act({ enabled: e.target.checked })}
          />
          Capture requests
        </label>
        <label className="requests-toggle">
          <input
            type="checkbox"
            checked={data.capture_bodies}
            disabled={busy || !data.enabled}
            onChange={(e) => act({ capture_bodies: e.target.checked })}
          />
          Include bodies (up to {formatBytes(data.body_limit)})
        </label>
        <button
          type="button"
          disabled={busy || !data.requests.length}
          onClick={() => act()}
        >
          <Icon name="trash" />
          Clear
        </button>
      </div>
      <ErrorMessage error={error} />
    </>
  );
}

export function RequestsPanel({
  projectId,
  environmentId,
}: {
  projectId: string;
  environmentId: string;
}) {
  const path = `projects/${projectId}/environments/${environmentId}/requests`;
  const { data, error } = useLiveRequests(projectId, environmentId);
  const liveStatus = useLiveStatus();
  const [filters, setFilters] = useState<RequestFilters>({
    method: "",
    status: "",
    path: "",
  });
  const [selected, setSelected] = useState<string>();
  const rows = useMemo(
    () =>
      (data?.requests ?? [])
        .filter((r) => matchesRequest(r, filters))
        .reverse(),
    [data, filters],
  );
  if (error) return <ErrorMessage error={error} />;
  if (!data) return <Loading label="Connecting to live requests…" />;
  const set = (patch: Partial<RequestFilters>) =>
    setFilters((f) => ({ ...f, ...patch }));
  return (
    <section className="requests-page">
      {liveStatus !== "connected" && (
        <p className="small muted" role="status">
          Showing the last received requests. Reconnecting…
        </p>
      )}
      {data.can_manage && <CaptureControls path={path} data={data} />}
      {!data.enabled && !data.requests.length ? (
        <Empty title="Request capture is off">
          <p>
            {data.can_manage
              ? `Turn on capture to keep the last ${data.capacity} requests to this environment in memory.`
              : "Ask an environment manager to turn on capture for this environment."}{" "}
            Credentials such as Authorization, Cookie and API keys are redacted,
            and nothing is written to disk.
          </p>
        </Empty>
      ) : (
        <div className="traffic-panel requests-panel">
          <div className="requests-filters">
            <label>
              <span>Method</span>
              <select
                value={filters.method}
                onChange={(e) => set({ method: e.target.value })}
              >
                <option value="">All methods</option>
                {METHODS.map((m) => (
                  <option key={m}>{m}</option>
                ))}
              </select>
            </label>
            <label>
              <span>Status</span>
              <select
                value={filters.status}
                onChange={(e) => set({ status: e.target.value })}
              >
                <option value="">All statuses</option>
                {STATUS_CLASSES.map((s) => (
                  <option key={s}>{s}</option>
                ))}
              </select>
            </label>
            <label className="requests-search">
              <span>Path</span>
              <span className="requests-search-field">
                <Icon name="search" />
                <input
                  type="search"
                  placeholder="Filter by path or query"
                  value={filters.path}
                  onChange={(e) => set({ path: e.target.value })}
                />
              </span>
            </label>
            <span className="traffic-unit">
              {rows.length} of {data.requests.length} · last {data.capacity}
            </span>
          </div>
          <div className="requests-table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Time</th>
                  <th>Method</th>
                  <th>Path</th>
                  <th>Status</th>
                  <th>Duration</th>
                  <th>Size</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr
                    key={r.id}
                    tabIndex={0}
                    aria-selected={selected === r.id}
                    onClick={() => setSelected(r.id)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter" || e.key === " ") {
                        e.preventDefault();
                        setSelected(r.id);
                      }
                    }}
                  >
                    <td>{trafficTime(r.at)}</td>
                    <td>
                      <span className="traffic-method">{r.method}</span>
                    </td>
                    <td className="requests-path" title={target(r)}>
                      {target(r)}
                      {r.replay_of && (
                        <span className="requests-tag">Replay</span>
                      )}
                      {r.upgrade && (
                        <span className="requests-tag">Upgrade</span>
                      )}
                    </td>
                    <td>
                      <span className={`traffic-http ${statusClass(r.status)}`}>
                        {r.status}
                      </span>
                    </td>
                    <td>
                      {trafficMS(r.duration_ms)}
                      <span className="traffic-unit"> ms</span>
                    </td>
                    <td>{formatBytes(r.response_size)}</td>
                  </tr>
                ))}
                {!rows.length && (
                  <tr>
                    <td colSpan={6} className="traffic-empty">
                      {data.requests.length
                        ? "No captured requests match these filters."
                        : "Waiting for requests. New requests appear here as they arrive."}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </div>
      )}
      <div className="traffic-footnote">
        <span>
          <Icon name="lock" />
          Sensitive headers, query values and body fields are redacted.
        </span>
        <span>In memory only · cleared on restart</span>
      </div>
      {selected && (
        <RequestDrawer
          key={selected}
          path={path}
          id={selected}
          canReplay={data.can_replay}
          captureBodies={data.capture_bodies}
          onClose={() => setSelected(undefined)}
          onOpen={setSelected}
        />
      )}
    </section>
  );
}

export function RequestsView() {
  const { project, environment, environmentsPending } = useProject();
  return (
    <>
      <ProjectHeading title="Requests" />
      {environmentsPending ? (
        <Loading label="Loading request access…" />
      ) : environment?.traffic_view ? (
        <RequestsPanel
          key={environment.id}
          projectId={project.id}
          environmentId={environment.id}
        />
      ) : (
        <Empty title="No access to requests">
          <p>
            You do not have permission to view requests for this environment.
          </p>
        </Empty>
      )}
    </>
  );
}
