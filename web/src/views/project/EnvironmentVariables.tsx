import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { environmentData, text } from "../../lib/project";
import { AsyncForm, ErrorMessage, Field, Loading } from "../../components/ui";
import { ServicePicker } from "../../components/ServiceUI";
import type { DeploymentEnvironment } from "../../services/types";
import { queries } from "../../services/queries";
import { ConfigSync } from "./DeploymentLifecycle";
import { EnvironmentDiff } from "./EnvironmentDiff";
import { EnvironmentGroups } from "./EnvironmentGroups";

function toVariables(data?: Record<string, string>) {
  return Object.entries(data || {})
    .map(([key, value]) => `${key}=${value}`)
    .join("\n");
}

export function EnvironmentVariables({
  environment,
  path,
  onSave: changed,
  active,
}: {
  environment: DeploymentEnvironment;
  path: string;
  onSave: (message: string) => Promise<void>;
  active: boolean;
}) {
  const { project } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const editable = can("project.environment", project);
  const secretsManage = can("environment.secrets.manage", project);
  const inputs = useQuery({
    queryKey: [path, "inputs", environment.version],
    queryFn: () =>
      request<{
        version: number;
        build: Record<string, string>;
        runtime: Record<string, string>;
      }>(`${path}/inputs`),
    enabled: editable,
  });
  const secrets = useQuery({
    queryKey: [path, "secrets", environment.version],
    queryFn: () =>
      request<{ name: string; version: number }[]>(`${path}/secrets`),
    enabled: secretsManage,
  });
  const bindings = useQuery({
    queryKey: [path, "bindings", environment.version],
    queryFn: () =>
      request<{ id: string; alias: string; service_id: string }[]>(
        `${path}/service-bindings`,
      ),
    enabled: editable,
  });
  const manageServices = can("services.manage", project);
  const services = useQuery({
    ...queries.services(project.workspace_id),
    enabled: manageServices,
  });
  const [service, selectService] = useState("");
  const [search, setSearch] = useSearchParams();
  const comparing = editable && search.get("compare") === "1";
  function compare(open: boolean) {
    const next = new URLSearchParams(search);
    next.set("tab", "variables");
    if (open) next.set("compare", "1");
    else next.delete("compare");
    setSearch(next);
  }
  return (
    <>
      {active && comparing && (
        <EnvironmentDiff
          environment={environment}
          path={path}
          onSave={changed}
          onClose={() => compare(false)}
        />
      )}
      <div className="settings-stack" hidden={comparing}>
        {editable && active && (
          <>
            <div className="env-group-toolbar">
              <button onClick={() => compare(true)}>Compare</button>
            </div>
            <EnvironmentGroups path={path} onSave={changed} />
          </>
        )}
        {((editable && (inputs.isPending || bindings.isPending)) ||
          (secretsManage && secrets.isPending)) && (
          <Loading label="Loading environment variables…" />
        )}
        <ErrorMessage error={inputs.error || secrets.error || bindings.error} />
        {inputs.data && (
          <AsyncForm
            key={`${path}:${inputs.data.version}`}
            className="panel panel-pad project-form environment-variables"
            onSubmit={async (form) => {
              await request(
                `${path}/inputs`,
                {
                  version: inputs.data?.version,
                  build: environmentData(text(form, "build")),
                  runtime: environmentData(text(form, "runtime")),
                },
                "PUT",
              );
              await changed("Variables saved; deploy to apply them");
            }}
          >
            <h2>Variables</h2>
            <label>
              Build variables
              <textarea
                name="build"
                rows={5}
                spellCheck={false}
                defaultValue={toVariables(inputs.data.build)}
              />
            </label>
            <label>
              Runtime variables
              <textarea
                name="runtime"
                rows={5}
                spellCheck={false}
                defaultValue={toVariables(inputs.data.runtime)}
              />
            </label>
            <button className="primary">Save variables</button>
          </AsyncForm>
        )}
        {secrets.data && (
          <AsyncForm
            key={path}
            className="panel panel-pad project-form"
            onSubmit={async (form, element) => {
              await request(
                `${path}/secrets/${encodeURIComponent(text(form, "name"))}`,
                { value: form.get("value") },
                "PUT",
              );
              element.reset();
              await changed("Runtime secret saved");
            }}
          >
            <h2>Runtime secrets</h2>
            <p className="muted small">
              Secret values are write-only and are not passed to builds.
            </p>
            {secrets.data.map(({ name, version }) => (
              <div className="section-head" key={name}>
                <code>
                  {name} · version {version}
                </code>
                <button
                  type="button"
                  onClick={() =>
                    ui.run(async () => {
                      if (!window.confirm(`Revoke all versions of ${name}?`))
                        return;
                      await request(
                        `${path}/secrets/${encodeURIComponent(name)}`,
                        undefined,
                        "DELETE",
                      );
                      await changed("Secret revoked");
                    })
                  }
                >
                  Revoke
                </button>
              </div>
            ))}
            <Field name="name" label="Secret name" required />
            <Field
              name="value"
              label="New secret value"
              type="password"
              autoComplete="new-password"
              required
            />
            <button className="primary">Save secret</button>
          </AsyncForm>
        )}
        {bindings.data && (
          <AsyncForm
            key={path + "/bindings"}
            className="panel panel-pad project-form"
            disabled={!manageServices}
            onSubmit={async (form) => {
              await request(`${path}/service-bindings`, {
                service_id: service,
                alias: text(form, "alias"),
                confirm_shared_credentials: form.has("shared"),
              });
              await changed("Service bound; deploy to apply it");
            }}
          >
            <h2>Service bindings</h2>
            {bindings.data.map(({ id, alias, service_id }) => (
              <div className="section-head" key={id}>
                <code>
                  {alias} ·{" "}
                  {services.data?.services.find((s) => s.id === service_id)
                    ?.name || service_id}
                </code>
                <button
                  type="button"
                  onClick={() =>
                    ui.run(async () => {
                      await request(
                        `${path}/service-bindings/${id}`,
                        undefined,
                        "DELETE",
                      );
                      await changed("Service binding removed");
                    })
                  }
                >
                  Remove
                </button>
              </div>
            ))}
            <ServicePicker
              label="Workspace service"
              value={service}
              onChange={selectService}
              options={(services.data?.services || []).map(({ id, name }) => ({
                value: id,
                label: name,
              }))}
            />
            <Field
              name="alias"
              label="Service alias"
              placeholder="database"
              required
            />
            <label className="inline-check">
              <input name="shared" type="checkbox" required /> Use the service's
              shared credentials
            </label>
            <button className="primary" disabled={!service}>
              Bind service
            </button>
          </AsyncForm>
        )}
        {editable && <ConfigSync />}
      </div>
    </>
  );
}
