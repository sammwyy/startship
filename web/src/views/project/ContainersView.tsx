import { Link } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { ProjectHeading } from "../../components/ProjectHeading";
import { Icon } from "../../components/Icon";
import { Badge } from "../../components/ui";
import { useQuery } from "@tanstack/react-query";
import { queries } from "../../services/queries";
import { TemplateIcon } from "../../components/TemplateIcon";
import { useSession } from "../../providers/SessionProvider";
import { FileExplorerButton } from "../../components/FileExplorerButton";
import { TerminalButton } from "../../components/TerminalButton";
import { trafficMemory } from "../../components/TrafficCharts";
import { useLiveFeed } from "../../providers/LiveProvider";
import type { Traffic } from "../../services/types";
import {
  UsageBar,
  effectiveLimits,
  oomTime,
  useEnvironmentLimits,
  useOOMEvents,
} from "./ResourceLimits";
export function ContainersView() {
  const { project, containers, environment } = useProject();
  const { can } = useSession();
  const { data: templates } = useQuery(queries.pipelineTemplates());
  const traffic = useLiveFeed<Traffic>(
    environment?.traffic_view
      ? { topic: "traffic", project_id: project.id, window: 300 }
      : null,
  );
  const limits = effectiveLimits(
    useEnvironmentLimits(
      environment?.kind === "persistent"
        ? `projects/${project.id}/environments/${environment.id}`
        : null,
    ).data,
  );
  const oom = useOOMEvents(project.id);
  return (
    <>
      <ProjectHeading title="Containers" />
      <div className="section-head">
        <h2>Detected containers</h2>
        <span className="small muted">Managed together by the project</span>
      </div>
      <div className="panel">
        {containers.map((c) => {
          const usage =
            traffic.data?.resource_status === "ok"
              ? traffic.data.containers.find((u) => u.app_id === c.id)
              : undefined;
          const kills = oom.filter((e) => e.app_id === c.id);
          return (
            <div className="container-row" key={c.id}>
              <span className="card-icon">
                <TemplateIcon
                  slug={
                    templates?.find((t) => t.id === c.build_type)?.icon ||
                    "custom"
                  }
                />
              </span>
              <div className="container-copy">
                <strong>{c.name}</strong>
                <span>
                  {!c.root_dir || c.root_dir === "."
                    ? "/ (repo root)"
                    : c.root_dir}{" "}
                  ·{" "}
                  {templates?.find((t) => t.id === c.build_type)?.name ||
                    c.build_type}{" "}
                  · :{c.port}
                </span>
              </div>
              <Badge status={c.status} />
              {can("files.read", project) && (
                <FileExplorerButton
                  target={`containers/${c.id}`}
                  label={c.name}
                />
              )}
              {c.active_deployment && can("containers.exec", project) && (
                <TerminalButton target={`containers/${c.id}`} label={c.name} />
              )}
              <Link
                className="button"
                to={`/project/${project.id}/logs/${c.id}`}
              >
                <Icon name="terminal" />
                Logs
              </Link>
              {kills.length > 0 && (
                <p className="container-oom" role="status">
                  Killed for running out of memory{" "}
                  {kills.length === 1 ? "once" : `${kills.length} times`} · last{" "}
                  {oomTime(kills[0])}
                </p>
              )}
              {usage && (
                <div className="container-usage" aria-label={`${c.name} usage`}>
                  <UsageBar
                    label="CPU"
                    value={usage.cpu_percent}
                    max={limits.cpus * 100}
                    text={
                      limits.cpus
                        ? `${(usage.cpu_percent / 100).toFixed(2)} / ${limits.cpus} cores`
                        : `${usage.cpu_percent.toFixed(1)}% · no limit`
                    }
                  />
                  <UsageBar
                    label="Memory"
                    value={usage.memory_bytes}
                    max={usage.limit_bytes}
                    text={`${trafficMemory(usage.memory_bytes)} / ${trafficMemory(usage.limit_bytes)}${limits.memory_mb ? "" : " host"}`}
                  />
                  <UsageBar
                    label="Processes"
                    value={usage.pids ?? 0}
                    max={limits.pids_limit}
                    text={
                      limits.pids_limit
                        ? `${usage.pids ?? 0} / ${limits.pids_limit}`
                        : `${usage.pids ?? 0} · no limit`
                    }
                  />
                </div>
              )}
            </div>
          );
        })}
        {!containers.length && (
          <p className="panel-pad small muted">
            No containers yet. Deploy the project; Startship detects and
            launches them automatically.
          </p>
        )}
      </div>
    </>
  );
}
