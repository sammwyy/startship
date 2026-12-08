import { useProject } from "../../layouts/ProjectLayout";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { environmentData, text } from "../../lib/project";
import { ProjectHeading } from "../../components/ProjectHeading";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { ServicePicker } from "../../components/ServiceUI";
import type { DeploymentEnvironment } from "../../services/types";
import { queries } from "../../services/queries";
import { ConfigSync } from "./DeploymentLifecycle";
import { MaintenanceCard } from "./MaintenanceCard";
import { ProtectionCard } from "./ProtectionCard";
import { PlacementPanel } from "../../components/PlacementPanel";

interface DenyRule {
  subject_type: "user" | "role";
  subject_id: string;
  permission: string;
}

interface EnvironmentAccess {
  version: number;
  denies: DenyRule[];
}

function toVariables(data?: Record<string, string>) {
  return Object.entries(data || {})
    .map(([key, value]) => `${key}=${value}`)
    .join("\n");
}

export function EnvironmentView() {
  const { project, refresh, environment, setEnvironment, routes } =
      useProject(),
    { can } = useSession(),
    ui = useUI();
  const editable = can("project.environment", project);
  const manage = can("environments.manage", project);
  const [creating, setCreating] = useState(false);
  const base = `projects/${project.id}/environments`;
  const path = environment ? `${base}/${environment.id}` : "";
  const persistent = environment?.kind === "persistent";
  const manageAccess = can("environment.access.manage", project) && persistent;
  const [showAccess, setShowAccess] = useState(false);
  const secretsManage = can("environment.secrets.manage", project);
  const inputs = useQuery({
    queryKey: [path, "inputs", environment?.version],
    queryFn: () =>
      request<{
        version: number;
        build: Record<string, string>;
        runtime: Record<string, string>;
      }>(`${path}/inputs`),
    enabled: editable && persistent,
  });
  const secrets = useQuery({
    queryKey: [path, "secrets", environment?.version],
    queryFn: () =>
      request<{ name: string; version: number }[]>(`${path}/secrets`),
    enabled: secretsManage && persistent,
  });
  const bindings = useQuery({
    queryKey: [path, "bindings", environment?.version],
    queryFn: () =>
      request<{ id: string; alias: string; service_id: string }[]>(
        `${path}/service-bindings`,
      ),
    enabled: editable && persistent,
  });
  const manageServices = can("services.manage", project);
  const services = useQuery({
    ...queries.services(project.workspace_id),
    enabled: manageServices && persistent,
  });
  const [service, selectService] = useState("");
  async function changed(message: string) {
    await refresh();
    ui.notify(message);
  }
  return (
    <>
      <ProjectHeading
        title="Environment"
        actions={
          manage && (
            <button onClick={() => setCreating(!creating)}>
              {creating ? "Cancel new environment" : "New environment"}
            </button>
          )
        }
      />
      {creating && (
        <TargetForm
          onSave={async (settings) => {
            const target = await request<DeploymentEnvironment>(base, settings);
            await changed("Environment created");
            setEnvironment(target.id);
            setCreating(false);
          }}
        />
      )}
      {manageAccess && (
        <nav aria-label="Environment settings">
          <button
            aria-pressed={!showAccess}
            onClick={() => setShowAccess(false)}
          >
            Settings
          </button>
          <button aria-pressed={showAccess} onClick={() => setShowAccess(true)}>
            Permissions
          </button>
        </nav>
      )}
      {manageAccess && showAccess && (
        <EnvironmentPermissions
          key={path}
          path={path}
          environmentVersion={environment.version}
          onSave={() => changed("Environment permissions saved")}
        />
      )}
      {environment && persistent && !(manageAccess && showAccess) && (
        <>
          {editable && <ConfigSync key={environment.id} />}
          {project.workspace_id && can("placement.manage", project) && (
            <PlacementPanel
              key={path}
              path={path}
              workspace={project.workspace_id}
              editable={can("project.settings", project)}
            />
          )}
          <TargetForm
            key={`${environment.id}:${environment.version}`}
            environment={environment}
            editable={manage}
            onSave={async (settings) => {
              await request(path, settings, "PATCH");
              await changed("Environment settings saved");
            }}
            onArchive={
              !environment.production && manage
                ? () =>
                    ui.run(async () => {
                      if (
                        !window.confirm(
                          "Archive this environment? Existing release history is retained.",
                        )
                      )
                        return;
                      await request(path, undefined, "DELETE");
                      await changed("Environment archived");
                    })
                : undefined
            }
          />
          <ProtectionCard
            key={environment.id}
            projectId={project.id}
            environmentPath={path}
            environmentName={environment.name}
            onSave={changed}
          />
          <MaintenanceCard
            key={`${environment.id}:maintenance:${environment.version}`}
            path={path}
            environment={environment}
            host={routes?.[0]?.host}
            editable={manage}
            onSave={changed}
          />
          <ErrorMessage
            error={inputs.error || secrets.error || bindings.error}
          />
          {inputs.data && (
            <AsyncForm
              key={`${path}:${inputs.data.version}`}
              className="panel panel-pad project-form"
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
                options={(services.data?.services || []).map(
                  ({ id, name }) => ({ value: id, label: name }),
                )}
              />
              <Field
                name="alias"
                label="Service alias"
                placeholder="database"
                required
              />
              <label className="inline-check">
                <input name="shared" type="checkbox" required /> Use the
                service's shared credentials
              </label>
              <button className="primary" disabled={!service}>
                Bind service
              </button>
            </AsyncForm>
          )}
        </>
      )}
      {environment?.kind === "preview" && (
        <p className="note">
          Preview environments do not receive persistent environment settings or
          secrets.
        </p>
      )}
    </>
  );
}

function EnvironmentPermissions({
  path,
  environmentVersion,
  onSave,
}: {
  path: string;
  environmentVersion: number;
  onSave: () => Promise<void>;
}) {
  const endpoint = `${path}/access`;
  const policy = useQuery({
    queryKey: [endpoint, environmentVersion],
    queryFn: () => request<EnvironmentAccess>(endpoint),
  });
  const permissions = useQuery(queries.permissions());
  const [draft, setDraft] = useState<EnvironmentAccess>();
  const current = draft ?? policy.data;
  const [type, setType] = useState<DenyRule["subject_type"]>("user");
  const [permission, setPermission] = useState("project.view");
  return (
    <section className="panel panel-pad project-form">
      <h2>Environment permissions</h2>
      <p>
        These rules restrict existing project access. They cannot grant access.
      </p>
      <ErrorMessage error={policy.error || permissions.error} />
      {current && (
        <>
          {current.denies.map((rule, index) => (
            <div key={JSON.stringify(rule)}>
              {rule.subject_type}: {rule.subject_id} · {rule.permission}{" "}
              <button
                onClick={() =>
                  setDraft({
                    ...current,
                    denies: current.denies.filter((_, i) => i !== index),
                  })
                }
              >
                Remove restriction
              </button>
            </div>
          ))}
          <AsyncForm
            onSubmit={async (form) => {
              const rule = {
                subject_type: type,
                subject_id: text(form, "subject_id").trim(),
                permission,
              };
              if (!rule.subject_id) throw new Error("Enter a subject ID.");
              if (
                current.denies.some(
                  (item) =>
                    item.subject_type === rule.subject_type &&
                    item.subject_id === rule.subject_id &&
                    item.permission === rule.permission,
                )
              )
                throw new Error("This restriction already exists.");
              setDraft({ ...current, denies: [...current.denies, rule] });
            }}
          >
            <ServicePicker
              label="Subject type"
              value={type}
              onChange={(value) => setType(value === "role" ? "role" : "user")}
              options={[
                { value: "user", label: "User" },
                { value: "role", label: "Role" },
              ]}
            />
            <Field
              name="subject_id"
              label="Assigned user or role ID"
              required
            />
            <ServicePicker
              label="Permission to deny"
              value={permission}
              onChange={setPermission}
              options={(permissions.data?.permissions ?? [])
                .filter((item) => item.scope === "project")
                .map((item) => ({ value: item.key, label: item.label }))}
            />
            <button disabled={!permissions.data}>Add restriction</button>
          </AsyncForm>
          {draft && (
            <AsyncForm
              onSubmit={async () => {
                await request(endpoint, draft, "PUT");
                await onSave();
                setDraft(undefined);
              }}
            >
              <button className="primary">Save restrictions</button>
              <button type="button" onClick={() => setDraft(undefined)}>
                Discard changes
              </button>
            </AsyncForm>
          )}
        </>
      )}
    </section>
  );
}

function TargetForm({
  environment,
  editable = true,
  onSave,
  onArchive,
}: {
  environment?: DeploymentEnvironment;
  editable?: boolean;
  onSave: (settings: object) => Promise<void>;
  onArchive?: () => void;
}) {
  const [ref, changeRef] = useState(environment?.ref_kind || "default");
  return (
    <AsyncForm
      className="panel panel-pad project-form"
      disabled={!editable}
      onSubmit={async (form) =>
        onSave({
          version: environment?.version,
          name: text(form, "name"),
          ref_kind: ref,
          source_ref: text(form, "source_ref"),
          auto_deploy: ref !== "tag" && form.has("auto"),
          state: form.has("enabled") ? "enabled" : "disabled",
          limits: {
            memory_mb: Number(text(form, "memory")),
            cpus: Number(text(form, "cpus")),
          },
        })
      }
    >
      <h2>{environment ? "Target settings" : "New environment"}</h2>
      <Field
        name="name"
        label="Environment name"
        placeholder="Development or Staging"
        defaultValue={environment?.name}
        required
      />
      <ServicePicker
        label="Source ref"
        value={ref}
        onChange={(value) => changeRef(value as typeof ref)}
        options={[
          { value: "default", label: "Project default branch" },
          { value: "branch", label: "Branch" },
          { value: "tag", label: "Tag" },
        ]}
      />
      {ref !== "default" && (
        <Field
          name="source_ref"
          label={ref === "branch" ? "Branch name" : "Tag name"}
          defaultValue={environment?.source_ref}
          required
        />
      )}
      <label className="inline-check">
        <input
          name="auto"
          type="checkbox"
          disabled={ref === "tag"}
          defaultChecked={environment?.auto_deploy}
        />{" "}
        Deploy on matching pushes
      </label>
      <label className="inline-check">
        <input
          name="enabled"
          type="checkbox"
          defaultChecked={environment?.state !== "disabled"}
        />{" "}
        Accept new deployments
      </label>
      <Field
        name="memory"
        label="Memory limit per container (MiB)"
        type="number"
        min="0"
        defaultValue={environment?.limits.memory_mb}
        placeholder="Default"
      />
      <Field
        name="cpus"
        label="CPU limit per container"
        type="number"
        min="0"
        step="0.01"
        defaultValue={environment?.limits.cpus}
        placeholder="Default"
      />
      <div className="deployment-actions">
        {onArchive && (
          <button type="button" onClick={onArchive}>
            Archive environment
          </button>
        )}
        <button className="primary">
          {environment ? "Save target settings" : "Create environment"}
        </button>
      </div>
    </AsyncForm>
  );
}
