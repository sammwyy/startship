import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import { Heading } from "../../components/Heading";
import { ErrorMessage, Field, Loading } from "../../components/ui";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import {
  envGroupQuery,
  type EnvGroup,
  type EnvGroupDetail,
} from "../../services/envGroups";
import "./envGroups.css";

const masked = "••••••••";

export function EnvGroupsView() {
  const { workspaceId = "" } = useParams();
  const ui = useUI();
  const client = useQueryClient();
  const [selected, select] = useState("");
  const base = `workspaces/${workspaceId}/env-groups`;
  const groups = useQuery(envGroupQuery<EnvGroup[]>(base, workspaceId));
  const group =
    groups.data?.find(({ id }) => id === selected) ?? groups.data?.[0];
  async function refresh(message: string) {
    await client.invalidateQueries({ queryKey: ["env-groups", workspaceId] });
    ui.notify(message);
  }
  return (
    <>
      <Heading
        title="Env Groups"
        actions={
          <button
            className="primary"
            onClick={() =>
              ui.dialog({
                title: "New env group",
                fields: (
                  <Field
                    label="Group name"
                    name="name"
                    required
                    maxLength={120}
                  />
                ),
                submit: "Create group",
                onSubmit: async (form) => {
                  const created = await request<EnvGroup>(base, {
                    name: form.get("name"),
                  });
                  select(created.id);
                  await refresh("Env group created");
                },
              })
            }
          >
            New group
          </button>
        }
      />
      <p className="muted env-groups-intro">
        Share encrypted configuration across project environments. Changes only
        take effect when an environment is deployed.
      </p>
      {groups.isPending && <Loading label="Loading env groups…" />}
      <ErrorMessage error={groups.error} />
      {groups.data?.length === 0 && (
        <section className="panel panel-pad">
          <h2>No env groups yet</h2>
          <p className="muted">
            Create a group to share variables across environments.
          </p>
        </section>
      )}
      {group && (
        <div className="env-groups-layout">
          <nav className="panel env-group-list" aria-label="Env groups">
            {groups.data?.map((item) => (
              <button
                type="button"
                key={item.id}
                aria-current={group.id === item.id ? "true" : undefined}
                onClick={() => select(item.id)}
              >
                {item.name}
              </button>
            ))}
          </nav>
          <GroupDetail
            key={group.id}
            workspace={workspaceId}
            path={`${base}/${group.id}`}
            group={group}
            refresh={refresh}
          />
        </div>
      )}
    </>
  );
}

function GroupDetail({
  workspace,
  path,
  group,
  refresh,
}: {
  workspace: string;
  path: string;
  group: EnvGroup;
  refresh: (message: string) => Promise<void>;
}) {
  const ui = useUI();
  const detail = useQuery(envGroupQuery<EnvGroupDetail>(path, workspace));
  function editVariable(name?: string) {
    ui.dialog({
      title: name ? `Update ${name}` : "Add variable",
      fields: (
        <>
          {!name && (
            <Field
              name="name"
              label="Variable name"
              placeholder="KEY"
              pattern="[A-Za-z_][A-Za-z0-9_]*"
              required
            />
          )}
          <Field
            name="value"
            label="Value"
            type="password"
            autoComplete="new-password"
          />
        </>
      ),
      submit: "Save variable",
      onSubmit: async (form) => {
        const key = name ?? String(form.get("name"));
        await request(
          `${path}/variables/${encodeURIComponent(key)}`,
          { value: form.get("value") },
          "PUT",
        );
        await refresh("Variable saved");
      },
    });
  }
  return (
    <div className="settings-stack">
      <section className="panel panel-pad env-group-panel">
        <div className="section-head">
          <h2>{group.name}</h2>
          <div className="row env-group-actions">
            <button
              onClick={() =>
                ui.dialog({
                  title: "Rename env group",
                  fields: (
                    <Field
                      label="Group name"
                      name="name"
                      defaultValue={group.name}
                      required
                      maxLength={120}
                    />
                  ),
                  submit: "Rename group",
                  onSubmit: async (form) => {
                    await request(path, { name: form.get("name") }, "PATCH");
                    await refresh("Env group renamed");
                  },
                })
              }
            >
              Rename
            </button>
            <button
              className="danger"
              onClick={() =>
                ui.dialog({
                  title: `Delete ${group.name}?`,
                  description:
                    "This removes the group from every linked environment. Existing deployments are not restarted.",
                  submit: "Delete group",
                  onSubmit: async () => {
                    await request(path, undefined, "DELETE");
                    await refresh("Env group deleted");
                  },
                })
              }
            >
              Delete
            </button>
          </div>
        </div>
        <div className="section-head env-group-subhead">
          <h3>Variables</h3>
          <div className="row env-group-actions">
            <button
              onClick={() =>
                ui.dialog({
                  title: "Import .env",
                  description:
                    "Paste KEY=value lines. Existing keys are replaced.",
                  fields: (
                    <label>
                      .env contents
                      <textarea
                        name="content"
                        rows={8}
                        spellCheck={false}
                        required
                      />
                    </label>
                  ),
                  submit: "Import variables",
                  onSubmit: async (form) => {
                    await request(`${path}/import`, {
                      content: form.get("content"),
                    });
                    await refresh("Variables imported");
                  },
                })
              }
            >
              Import .env
            </button>
            <button onClick={() => editVariable()}>Add variable</button>
          </div>
        </div>
        {detail.isPending && <Loading label="Loading variables…" />}
        <ErrorMessage error={detail.error} />
        {detail.data?.keys.length === 0 && (
          <p className="muted">No variables in this group.</p>
        )}
        {detail.data && detail.data.keys.length > 0 && (
          <div className="env-group-table-wrap">
            <table className="env-group-table">
              <thead>
                <tr>
                  <th>Key</th>
                  <th>Value</th>
                  <th>
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {detail.data.keys.map((name) => (
                  <GroupVariable
                    key={name}
                    name={name}
                    path={path}
                    edit={() => editVariable(name)}
                    refresh={refresh}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      <section className="panel panel-pad env-group-panel">
        <h2>Linked environments</h2>
        {detail.data?.affected.length === 0 && (
          <p className="muted">
            No project environments use this group yet. Attach it from an
            environment’s Variables tab.
          </p>
        )}
        {detail.data?.affected.map((item) => (
          <Link
            key={item.environment_id}
            className="env-group-use"
            to={`/project/${item.project_id}/environment?environment=${item.environment_id}&tab=variables`}
          >
            <strong>{item.project}</strong>
            <span className="muted">{item.environment}</span>
          </Link>
        ))}
      </section>
    </div>
  );
}

function GroupVariable({
  name,
  path,
  edit,
  refresh,
}: {
  name: string;
  path: string;
  edit: () => void;
  refresh: (message: string) => Promise<void>;
}) {
  const ui = useUI();
  const [value, setValue] = useState<string>();
  const [busy, setBusy] = useState(false);
  const url = `${path}/variables/${encodeURIComponent(name)}`;
  return (
    <tr>
      <th scope="row">
        <code>{name}</code>
      </th>
      <td>
        <code>{value ?? masked}</code>
      </td>
      <td>
        <div className="row env-group-actions">
          <button
            aria-label={`${value === undefined ? "Reveal" : "Mask"} ${name}`}
            disabled={busy}
            onClick={() => {
              if (value !== undefined) {
                setValue(undefined);
                return;
              }
              ui.run(async () => {
                setBusy(true);
                try {
                  setValue((await request<{ value: string }>(url)).value);
                } finally {
                  setBusy(false);
                }
              });
            }}
          >
            {value === undefined ? "Reveal" : "Mask"}
          </button>
          <button
            aria-label={`Edit ${name}`}
            onClick={() => {
              setValue(undefined);
              edit();
            }}
          >
            Edit
          </button>
          <button
            aria-label={`Remove ${name}`}
            onClick={() =>
              ui.dialog({
                title: `Remove ${name}?`,
                submit: "Remove variable",
                onSubmit: async () => {
                  await request(url, undefined, "DELETE");
                  await refresh("Variable removed");
                },
              })
            }
          >
            Remove
          </button>
        </div>
      </td>
    </tr>
  );
}
