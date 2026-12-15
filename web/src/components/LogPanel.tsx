import {
  useEffect,
  useImperativeHandle,
  useRef,
  useState,
  type Ref,
} from "react";
import { useQuery } from "@tanstack/react-query";
import { request } from "../services/api";
import type { Release } from "../services/types";
import { useUI } from "../providers/UIProvider";
import { Badge, ErrorMessage } from "./ui";
import { Icon } from "./Icon";
import { useLiveStatus, useLiveSubscription } from "../providers/LiveProvider";
import type { LiveSubscription } from "../services/live";

function useLogQuery<T>(path: string, subscription: LiveSubscription | null) {
  const liveError = useLiveSubscription(subscription);
  const query = useQuery({
    queryKey: [path],
    queryFn: ({ signal }) => request<T>(path, undefined, "GET", signal),
    enabled: subscription !== null,
  });
  return { ...query, error: liveError || query.error };
}

export function useLog(releaseId: string) {
  return useLogQuery<Release>(
    `releases/${releaseId}`,
    releaseId ? { topic: "release_log", release_id: releaseId } : null,
  );
}

export function useRuntimeLog(containerId?: string) {
  return useLogQuery<{ log: string }>(
    `containers/${containerId}/logs`,
    containerId ? { topic: "container_log", container_id: containerId } : null,
  );
}

export function useCronRunLog(projectId?: string, runId?: string) {
  return useLogQuery<{ log: string }>(
    `projects/${projectId}/cron/runs/${runId}`,
    projectId && runId
      ? { topic: "cron_run_log", project_id: projectId, run_id: runId }
      : null,
  );
}

export type LogAnchor = { line: number; heading: string };
export type LogPanelControls = { jumpTo: (anchor: LogAnchor) => void };
type LogJump = { scope?: string; anchor: LogAnchor };

export function LogPanel({
  log,
  status,
  title,
  emptyMessage,
  error,
  loading = false,
  controlsRef,
  logScope,
}: {
  log?: string;
  status?: string;
  title?: string;
  emptyMessage?: string;
  error?: unknown;
  loading?: boolean;
  controlsRef?: Ref<LogPanelControls>;
  logScope?: string;
}) {
  const [follow, setFollow] = useState(true),
    [wrap, setWrap] = useState(true),
    [highlight, setHighlight] = useState<LogJump>(),
    pendingJump = useRef<LogJump>(undefined),
    pre = useRef<HTMLPreElement>(null),
    target = useRef<HTMLElement>(null),
    ui = useUI();
  const liveStatus = useLiveStatus();
  const output = log || "";
  const lineCount = output ? output.trimEnd().split("\n").length : 0;
  const anchor = highlight?.scope === logScope ? highlight?.anchor : undefined;
  const lines = anchor ? output.split("\n") : [];
  const jumpLine =
    anchor && lines[anchor.line] === anchor.heading ? anchor.line : undefined;
  const placeholder = loading
    ? "Loading logs…"
    : (emptyMessage ??
      (status &&
      ["queued", "building", "testing", "starting", "activating"].includes(
        status,
      )
        ? "Waiting for build output…"
        : status
          ? "No output was recorded for this deployment."
          : "Deploy your project to see its build output here."));
  useEffect(() => {
    if (follow && pre.current) pre.current.scrollTop = pre.current.scrollHeight;
  }, [follow, output]);
  useImperativeHandle(
    controlsRef,
    () => ({
      jumpTo(anchor) {
        const jump = { scope: logScope, anchor };
        pendingJump.current = jump;
        setHighlight(jump);
      },
    }),
    [logScope],
  );
  useEffect(() => {
    if (!highlight) return;
    const requested = pendingJump.current === highlight;
    if (requested) pendingJump.current = undefined;
    if (highlight.scope !== logScope) {
      setHighlight(undefined);
    } else if (requested && jumpLine !== undefined && target.current) {
      setFollow(false);
      target.current.focus({ preventScroll: true });
      target.current.scrollIntoView?.({ block: "center" });
    }
  }, [highlight, jumpLine, logScope]);
  return (
    <section className="panel log-panel project-log-panel">
      <div className="log-head">
        <div className="log-title">
          <Icon name="terminal" />
          <strong>{title || "Build logs"}</strong>
          {status && <Badge status={status} />}
        </div>
        <div className="log-actions">
          <button
            className="log-toggle"
            aria-pressed={wrap}
            onClick={() => setWrap(!wrap)}
          >
            Wrap
          </button>
          <label className="inline-check">
            <input
              type="checkbox"
              checked={follow}
              onChange={(e) => setFollow(e.target.checked)}
            />
            Follow
          </label>
          <button
            className="icon-button"
            aria-label="Copy logs"
            disabled={!output}
            onClick={() =>
              ui.run(async () => {
                await navigator.clipboard.writeText(output);
                ui.notify("Logs copied");
              })
            }
          >
            <Icon name="copy" />
          </button>
        </div>
      </div>
      <ErrorMessage error={error} />
      <pre
        className={`log${wrap ? "" : " log-no-wrap"}${output ? "" : " log-placeholder"}`}
        ref={pre}
        aria-label="Project logs"
        aria-busy={loading}
      >
        {jumpLine === undefined ? (
          output || placeholder
        ) : (
          <>
            {jumpLine > 0 && lines.slice(0, jumpLine).join("\n") + "\n"}
            <mark ref={target} tabIndex={-1} className="log-jump-target">
              {lines[jumpLine]}
            </mark>
            {jumpLine + 1 < lines.length &&
              "\n" + lines.slice(jumpLine + 1).join("\n")}
          </>
        )}
      </pre>
      <div className="log-footer">
        <span>
          {output
            ? `${lineCount} ${lineCount === 1 ? "line" : "lines"}`
            : "No output yet"}
        </span>
        <span>
          {liveStatus !== "connected"
            ? "Live stream reconnecting…"
            : follow
              ? "Following latest output"
              : "Scroll paused"}
        </span>
      </div>
    </section>
  );
}
