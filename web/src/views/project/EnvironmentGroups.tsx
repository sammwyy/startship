import { useId } from "react";
import { useQuery } from "@tanstack/react-query";
import { Popover } from "../../components/Popover";
import { ErrorMessage, Loading } from "../../components/ui";
import { useProject } from "../../layouts/ProjectLayout";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import {
  envGroupQuery,
  type EnvironmentGroupView,
} from "../../services/envGroups";
import "../workspace/envGroups.css";

export function EnvironmentGroups({
  path,
  onSave,
}: {
  path: string;
  onSave: (message: string) => Promise<void>;
}) {
  const { project } = useProject();
  const ui = useUI();
  const picker = useId();
  const base = `${path}/env-groups`;
  const groups = useQuery(
    envGroupQuery<EnvironmentGroupView>(base, project.workspace_id),
  );
  const data = groups.data;
  const candidates =
    data?.available.filter(({ id }) => !data.linked.some((g) => g.id === id)) ??
    [];
  return (
    <section className="panel panel-pad env-group-panel">
      <div className="section-head">
        <h2>Env Groups</h2>
        {data?.can_link && (
          <Popover
            id={picker}
            label="Attach env group"
            trigger="Attach group"
            disabled={candidates.length === 0}
          >
            {candidates.map((group) => (
              <button
                key={group.id}
                type="button"
                className="menu-item"
                onClick={(event) => {
                  event.currentTarget
                    .closest<HTMLElement>("[popover]")
                    ?.hidePopover();
                  ui.dialog({
                    title: `Attach ${group.name}?`,
                    description:
                      "This environment’s build and runtime code can read the group’s values on its next deployment.",
                    submit: "Attach group",
                    onSubmit: async () => {
                      await request(`${base}/${group.id}`, undefined, "PUT");
                      await onSave("Env group attached; deploy to apply it");
                    },
                  });
                }}
              >
                {group.name}
              </button>
            ))}
          </Popover>
        )}
      </div>
      <p className="muted">
        Groups are applied in attachment order. Later groups take precedence,
        and project variables override inherited values.
      </p>
      <ErrorMessage error={groups.error} />
      {groups.isPending && <Loading label="Loading env groups…" />}
      {data?.linked.length === 0 && (
        <p className="muted">No env groups attached.</p>
      )}
      {data?.linked.map((group) => (
        <div className="env-group-use" key={group.id}>
          <strong>{group.name}</strong>
          {data.can_link && (
            <button
              aria-label={`Detach ${group.name}`}
              onClick={() =>
                ui.run(async () => {
                  await request(`${base}/${group.id}`, undefined, "DELETE");
                  await onSave("Env group detached; deploy to apply it");
                })
              }
            >
              Detach
            </button>
          )}
        </div>
      ))}
      {data && data.variables.length > 0 && (
        <>
          <h3 className="env-group-subhead">Inherited and copied variables</h3>
          <div className="env-group-table-wrap">
            <table className="env-group-table">
              <thead>
                <tr>
                  <th>Key</th>
                  <th>Scope</th>
                  <th>Source</th>
                  <th>Status</th>
                  <th>
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {data.variables.map((v) => (
                  <tr key={`${v.group_id || "copy"}:${v.scope}:${v.name}`}>
                    <th scope="row">
                      <code>{v.name}</code>
                    </th>
                    <td>{v.scope === "build" ? "Build" : "Runtime"}</td>
                    <td>{v.group || "Synced copy"}</td>
                    <td>
                      {v.overridden
                        ? "Overridden"
                        : v.group
                          ? "Inherited"
                          : "Copied"}
                      <span className="muted"> · Masked</span>
                    </td>
                    <td>
                      {!v.group_id && data.can_link && (
                        <button
                          aria-label={`Remove copied ${v.scope} variable ${v.name}`}
                          onClick={() =>
                            ui.run(async () => {
                              await request(
                                `${base}/copied/${v.scope}/${encodeURIComponent(v.name)}`,
                                undefined,
                                "DELETE",
                              );
                              await onSave("Copied variable removed");
                            })
                          }
                        >
                          Remove
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  );
}
