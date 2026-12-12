import { useId, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Popover } from "../../components/Popover";
import { ErrorMessage, Loading } from "../../components/ui";
import { useProject } from "../../layouts/ProjectLayout";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import {
  envGroupQuery,
  type DiffSide,
  type EnvironmentDiffRow,
} from "../../services/envGroups";
import type { DeploymentEnvironment } from "../../services/types";

function Side({ side }: { side: DiffSide | null }) {
  if (!side) return <span className="muted">Missing</span>;
  if (side.secret) return <span aria-label="Masked secret">••••••••</span>;
  return <code>{side.value || <span className="muted">(empty)</span>}</code>;
}

export function EnvironmentDiff({
  environment,
  path,
  onSave,
  onClose,
}: {
  environment: DeploymentEnvironment;
  path: string;
  onSave: (message: string) => Promise<void>;
  onClose: () => void;
}) {
  const { project, environments } = useProject();
  const ui = useUI();
  const picker = useId();
  const [selected, select] = useState("");
  const targets = environments.filter(
    (env) =>
      env.id !== environment.id &&
      env.kind === "persistent" &&
      !["archived", "deleting"].includes(env.state),
  );
  const target = targets.find(({ id }) => id === selected) ?? targets[0];
  const query = `?target=${encodeURIComponent(target?.id ?? "")}`;
  const diff = useQuery({
    ...envGroupQuery<EnvironmentDiffRow[]>(
      `${path}/diff${query}`,
      project.workspace_id,
    ),
    enabled: !!target,
  });
  const missing =
    diff.data?.filter((row) => row.status === "missing_right").length ?? 0;
  return (
    <section className="panel panel-pad env-group-panel">
      <div className="section-head">
        <h2>Environment Diff</h2>
        <button onClick={onClose}>Back to variables</button>
      </div>
      <p className="muted">
        Compare effective build and runtime variables. Secret values stay
        masked.
      </p>
      {target ? (
        <>
          <div className="env-diff-controls">
            <div className="env-diff-source">
              <span className="muted">Source</span>
              <strong>{environment.name}</strong>
            </div>
            <div className="env-diff-source">
              <span className="muted">Target</span>
              <Popover
                id={picker}
                label="Target environment"
                trigger={target.name}
                menuRole="listbox"
              >
                {targets.map((option) => (
                  <button
                    key={option.id}
                    role="option"
                    aria-selected={option.id === target.id}
                    className="menu-item"
                    onClick={(event) => {
                      select(option.id);
                      event.currentTarget
                        .closest<HTMLElement>("[popover]")
                        ?.hidePopover();
                    }}
                  >
                    {option.name}
                  </button>
                ))}
              </Popover>
            </div>
            <button
              disabled={!missing}
              onClick={() =>
                ui.run(async () => {
                  await request(`${path}/diff/sync${query}`, undefined, "POST");
                  await onSave(
                    `Missing keys synced to ${target.name}; deploy to apply them`,
                  );
                })
              }
            >
              Sync missing to {target.name}
              {missing > 0 ? ` (${missing})` : ""}
            </button>
          </div>
          {diff.isPending && <Loading label="Comparing environments…" />}
          <ErrorMessage error={diff.error} />
          {diff.data?.length === 0 && <p className="muted">No differences.</p>}
          {diff.data && diff.data.length > 0 && (
            <div className="env-group-table-wrap">
              <table className="env-group-table">
                <thead>
                  <tr>
                    <th>Key</th>
                    <th>Scope</th>
                    <th>{environment.name}</th>
                    <th>{target.name}</th>
                    <th>Difference</th>
                  </tr>
                </thead>
                <tbody>
                  {diff.data.map((row) => (
                    <tr key={`${row.scope}:${row.name}`}>
                      <th scope="row">
                        <code>{row.name}</code>
                      </th>
                      <td>{row.scope === "build" ? "Build" : "Runtime"}</td>
                      <td>
                        <Side side={row.left} />
                      </td>
                      <td>
                        <Side side={row.right} />
                      </td>
                      <td>
                        {row.status === "different"
                          ? "Value differs"
                          : row.status === "missing_left"
                            ? `Missing in ${environment.name}`
                            : `Missing in ${target.name}`}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      ) : (
        <p className="muted">
          Create another persistent environment to compare variables.
        </p>
      )}
    </section>
  );
}
