import { useId, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useNavigate, useParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { ProjectHeading } from "../../components/ProjectHeading";
import { LogPanel, useRuntimeLog } from "../../components/LogPanel";
import { Empty, ErrorMessage } from "../../components/ui";
import { Popover } from "../../components/Popover";
import { useLiveFeed } from "../../providers/LiveProvider";
import { request } from "../../services/api";

interface Entry {
  sequence: number;
  at_ms: number;
  text: string;
  truncated: boolean;
  stream_id?: string;
  output?: string;
}
interface Stream {
  id: string;
  deployment_id: string;
  source: string;
  output: string;
}

function RetainedLogs({
  project,
  environment,
  modeControl,
}: {
  project: string;
  environment: string;
  modeControl: ReactNode;
}) {
  const path = `projects/${project}/environments/${environment}`;
  const filterId = useId();
  const streamId = useId();
  const [deployment, setDeployment] = useState("");
  const [cursor, setCursor] = useState("");
  const [page, setPage] = useState("");
  const [stream, setStream] = useState<Stream>();
  const deployments = useQuery({
    queryKey: [path, "log-deployments"],
    queryFn: () =>
      request<{
        deployments: { id: string; state: string; created_at: number }[];
      }>(`${path}/deployments?limit=25`),
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const streams = useQuery({
    queryKey: [path, "log-streams", deployment, page],
    queryFn: () =>
      request<{ streams: Stream[]; next_cursor?: string }>(
        `${path}/log-streams?${new URLSearchParams({ deployment, cursor: page })}`,
      ),
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const log = useQuery({
    queryKey: [path, "log-entries", stream?.id, cursor],
    queryFn: () =>
      request<{ entries: Entry[]; next_cursor?: string }>(
        `${path}/log-streams/${stream?.id}/entries?cursor=${encodeURIComponent(cursor)}`,
      ),
    enabled: !!stream,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const live = useLiveFeed<Entry[]>(
    stream
      ? null
      : {
          topic: "log_tail",
          project_id: project,
          environment_id: environment,
          deployment_id: deployment || undefined,
        },
  );
  const entries = stream ? log.data?.entries : live.data?.slice().reverse();
  const content = entries
    ?.map(
      (e) =>
        `[${new Date(e.at_ms).toLocaleString()}]${e.output ? ` ${e.output}` : ""}\n${e.text}${e.truncated ? "\n[Output truncated]" : ""}`,
    )
    .join("\n");
  const selected = deployments.data?.deployments.find(
    (d) => d.id === deployment,
  );
  const streamLabel = (s: Stream) =>
    `${s.output} · ${s.source} · ${s.deployment_id.slice(0, 8)}`;
  function filter(id: string) {
    setDeployment(id);
    setPage("");
    setCursor("");
    setStream(undefined);
  }
  return (
    <>
      <div className="logs-toolbar logs-filters">
        {modeControl}
        <Popover
          id={filterId}
          label="Filter by deployment"
          trigger={
            selected
              ? `${selected.state} · ${selected.id.slice(0, 8)}`
              : "All deployments"
          }
          menuRole="listbox"
        >
          <button
            role="option"
            aria-selected={!deployment}
            popoverTarget={filterId}
            popoverTargetAction="hide"
            onClick={() => filter("")}
          >
            All deployments
          </button>
          {deployments.data?.deployments.map((d) => (
            <button
              key={d.id}
              role="option"
              aria-selected={deployment === d.id}
              popoverTarget={filterId}
              popoverTargetAction="hide"
              onClick={() => filter(d.id)}
            >
              {d.state} · {d.id.slice(0, 8)}
            </button>
          ))}
        </Popover>
        <Popover
          id={streamId}
          label="Filter by stream"
          trigger={stream ? streamLabel(stream) : "Latest entries"}
          menuRole="listbox"
        >
          <button
            role="option"
            aria-selected={!stream}
            popoverTarget={streamId}
            popoverTargetAction="hide"
            onClick={() => setStream(undefined)}
          >
            Latest entries
          </button>
          {streams.data?.streams.map((s) => (
            <button
              role="option"
              key={s.id}
              aria-selected={stream?.id === s.id}
              popoverTarget={streamId}
              popoverTargetAction="hide"
              onClick={() => {
                setStream(s);
                setCursor("");
              }}
            >
              {streamLabel(s)}
            </button>
          ))}
          {streams.data?.next_cursor && (
            <button
              className="button"
              onClick={() => setPage(streams.data!.next_cursor!)}
            >
              More streams
            </button>
          )}
        </Popover>
      </div>
      <ErrorMessage error={deployments.error || streams.error} />
      <LogPanel
        log={content}
        title={stream ? `${stream.output} · retained` : "Retained output"}
        emptyMessage="No retained output for this filter. Runtime retention is opt-in in workspace settings."
        error={stream ? log.error : live.error}
        loading={!!stream && log.isPending}
      />
      {log.data?.next_cursor && (
        <button
          className="button"
          onClick={() => setCursor(log.data!.next_cursor!)}
        >
          Next entries
        </button>
      )}
    </>
  );
}

export function LogsView() {
  const { project, containers, environment } = useProject(),
    { containerId } = useParams();
  const navigate = useNavigate();
  const [retained, setRetained] = useState(false);
  const active = containers.find((c) => c.id === containerId) ?? containers[0];
  const log = useRuntimeLog(retained ? undefined : active?.id);
  const modeControl = environment && (
    <div className="traffic-window" role="group" aria-label="Log view">
      <button aria-pressed={!retained} onClick={() => setRetained(false)}>
        Runtime tail
      </button>
      <button aria-pressed={retained} onClick={() => setRetained(true)}>
        Retained logs
      </button>
    </div>
  );
  return (
    <div className="logs-view">
      <ProjectHeading title="Logs" />
      {retained && environment ? (
        <RetainedLogs
          key={environment.id}
          project={project.id}
          environment={environment.id}
          modeControl={modeControl}
        />
      ) : active ? (
        <>
          <div className="logs-toolbar logs-filters">
            {modeControl}
            <label className="runtime-selector">
              Container
              <select
                value={active.id}
                onChange={(e) =>
                  navigate(`/project/${project.id}/logs/${e.target.value}`)
                }
              >
                {containers.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <LogPanel
            log={log.data?.log}
            status={active.status}
            title={`${active.name} · runtime`}
            emptyMessage="No runtime output yet."
            error={log.error}
            loading={log.isFetching && !log.data}
          />
        </>
      ) : (
        <>
          {modeControl && (
            <div className="logs-toolbar logs-filters">{modeControl}</div>
          )}
          <Empty title="No containers yet">
            <p>Deploy the project to see its runtime logs here.</p>
          </Empty>
        </>
      )}
    </div>
  );
}
