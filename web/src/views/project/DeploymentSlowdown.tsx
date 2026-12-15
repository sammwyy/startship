import { useQuery } from "@tanstack/react-query";
import { Icon } from "../../components/Icon";
import type { LogAnchor } from "../../components/LogPanel";
import { request } from "../../services/api";

type Slowdown = {
  status:
    | "missing_timings"
    | "insufficient_baseline"
    | "not_slower"
    | "no_slow_stage"
    | "slower";
  sample_size?: number;
  slowest?: {
    stage: string;
    actual_ms: number;
    median_ms: number;
    extra_ms: number;
    log_line?: number;
    log_heading?: string;
  };
};

const messages = {
  missing_timings: "Complete stage timings weren’t recorded for this deploy.",
  insufficient_baseline: "Not enough comparable successful runs (need 3).",
  not_slower: "Timed stages were not slower overall.",
  no_slow_stage: "No single timed stage explains the slowdown.",
};

const durationFormat = new Intl.NumberFormat(undefined, {
  maximumFractionDigits: 1,
});

function duration(ms: number) {
  return ms < 1000
    ? `${durationFormat.format(ms)} ms`
    : `${durationFormat.format(ms / 1000)} s`;
}

export function DeploymentSlowdown({
  release,
  log,
  onJump,
}: {
  release: string;
  log?: string;
  onJump: (anchor: LogAnchor) => void;
}) {
  const path = `releases/${release}/slowdown`;
  const query = useQuery({
    queryKey: [path],
    queryFn: ({ signal }) => request<Slowdown>(path, undefined, "GET", signal),
    retry: false,
  });
  const slowest = query.data?.slowest;
  const status = query.data?.status;
  const line = slowest?.log_line;
  const heading = slowest?.log_heading;
  const anchor =
    line !== undefined && heading && log?.split("\n")[line] === heading
      ? { line, heading }
      : null;

  return (
    <section
      className="panel deployment-slowdown"
      aria-label="Stage timing comparison"
    >
      <span className="deployment-slowdown-icon">
        <Icon name="clock" />
      </span>
      <div className="deployment-slowdown-copy">
        <h3>
          {slowest ? (
            <>
              {slowest.stage}
              <span>+{duration(slowest.extra_ms)} vs. usual</span>
            </>
          ) : (
            "Stage timing comparison"
          )}
        </h3>
        <p>
          {slowest
            ? `${duration(slowest.actual_ms)} vs. ${duration(slowest.median_ms)} median · ${query.data?.sample_size} successful runs`
            : status && status !== "slower"
              ? messages[status]
              : query.isError
                ? "Timing comparison is unavailable."
                : "Comparing stage timings…"}
        </p>
      </div>
      {slowest &&
        (anchor ? (
          <button type="button" onClick={() => onJump(anchor)}>
            <Icon name="terminal" />
            View stage logs
          </button>
        ) : (
          <span className="deployment-slowdown-unavailable">
            Stage log unavailable
          </span>
        ))}
    </section>
  );
}
