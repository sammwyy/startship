import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { request } from "../services/api";
import type {
  DomainCoverage,
  DomainGrant,
  DomainPattern,
  Project,
  WorkspaceDomain,
} from "../services/types";
import { queries } from "../services/queries";
import { useUI } from "../providers/UIProvider";
import { ServicePicker } from "./ServiceUI";
import { AsyncForm, Field } from "./ui";

export const policyOptions = [
  { value: "all", label: "All projects" },
  { value: "selected", label: "Selected projects" },
  { value: "restricted", label: "Restricted" },
];
const policyOptionsWithDisabled = [
  ...policyOptions,
  { value: "", label: "Not covered" },
];

function DetachConfirmation() {
  return (
    <label className="inline-check">
      <input name="detach" type="checkbox" />
      Detach public routes that would no longer be allowed
    </label>
  );
}

export function domainMutationPath(path: string, form: FormData) {
  return form.has("detach") ? `${path}?detach=true` : path;
}

export function DomainPolicyEditor({
  domain,
  grants,
  workspace,
  path,
  onChange,
}: {
  domain: WorkspaceDomain;
  grants: DomainGrant[];
  workspace: string;
  path: string;
  onChange: () => Promise<unknown>;
}) {
  const ui = useUI();
  const [apex, setApex] = useState(domain.policies?.apex ?? "");
  const [descendants, setDescendants] = useState(
    domain.policies?.descendants ?? "",
  );
  const [coverage, setCoverage] = useState<DomainCoverage>(
    domain.policies?.apex && domain.policies.apex !== "all"
      ? "apex"
      : "descendants",
  );
  const [project, setProject] = useState("");
  const [environment, setEnvironment] = useState("");
  const [pattern, setPattern] = useState<DomainPattern>("host");
  const projects = useQuery(queries.projects(workspace)).data ?? [];
  const environments = useQuery({
    queryKey: [`projects/${project}/environments`],
    queryFn: () =>
      request<{ id: string; name: string; state: string }[]>(
        `projects/${project}/environments`,
      ),
    enabled: !!project,
  }).data;
  const zones = (["apex", "descendants"] as const).filter(
    (zone) => domain.policies?.[zone] && domain.policies[zone] !== "all",
  );
  const zone = zones.includes(coverage) ? coverage : zones[0];
  const restricted = domain.policies?.[zone] === "restricted";
  const patternKind = zone === "apex" ? "host" : pattern;
  return (
    <div className="panel panel-pad service-form">
      <div className="section-head">
        <div>
          <h2>{domain.name}</h2>
          <p className="small">
            The closest matching zone decides access. A denied hostname cannot
            fall back to a broader zone.
          </p>
        </div>
      </div>
      <AsyncForm
        className="service-form"
        onSubmit={async (form) => {
          await request(
            domainMutationPath(path, form),
            { policies: { apex, descendants } },
            "PATCH",
          );
          await onChange();
          ui.notify("Domain policies saved");
        }}
      >
        <div className="split">
          <ServicePicker
            label="Apex policy"
            value={apex}
            options={policyOptionsWithDisabled}
            onChange={setApex}
          />
          <ServicePicker
            label="Descendant policy"
            value={descendants}
            options={policyOptionsWithDisabled}
            onChange={setDescendants}
          />
        </div>
        <p className="small muted">
          Changing a policy clears that zone’s existing assignments. By default
          a change is blocked if it would disconnect public routes.
        </p>
        <DetachConfirmation />
        <div>
          <button className="primary" disabled={!apex && !descendants}>
            Save policies
          </button>
        </div>
      </AsyncForm>
      <div className="section-head">
        <div>
          <h3>Project assignments</h3>
          <p className="small">
            An assignment allows a project to claim a hostname. The first
            environment to claim it owns every path until its last route is
            detached.
          </p>
        </div>
      </div>
      {grants.length > 0 && (
        <table className="domain-table">
          <thead>
            <tr>
              <th>Project</th>
              <th>Environment</th>
              <th>Access</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {grants.map((grant) => (
              <tr key={grant.id}>
                <td>
                  {projects.find((p: Project) => p.id === grant.project_id)
                    ?.name ?? grant.project_id}
                </td>
                <td>
                  {grant.environment_id ??
                    "All environments (including previews)"}
                </td>
                <td>
                  {grant.coverage}: {grant.pattern || "Entire zone"}
                  {grant.pattern_kind === "namespace" && " (descendants only)"}
                </td>
                <td className="row-actions">
                  <button
                    className="danger"
                    type="button"
                    onClick={() =>
                      ui.dialog({
                        title: "Remove assignment",
                        description:
                          "If another assignment does not cover an active route, removal is blocked unless you choose to detach that route.",
                        fields: <DetachConfirmation />,
                        submit: "Remove assignment",
                        onSubmit: async (form) => {
                          await request(
                            domainMutationPath(
                              `${path}/grants/${grant.id}`,
                              form,
                            ),
                            undefined,
                            "DELETE",
                          );
                          await onChange();
                          ui.notify("Assignment removed");
                        },
                      })
                    }
                  >
                    Remove assignment
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {zone ? (
        <AsyncForm
          className="service-form"
          onSubmit={async (form, element) => {
            await request(`${path}/grants`, {
              coverage: zone,
              project_id: project,
              ...(environment ? { environment_id: environment } : {}),
              pattern_kind: restricted ? patternKind : "zone",
              pattern: restricted
                ? zone === "apex"
                  ? domain.name
                  : String(form.get("pattern") ?? "")
                : "",
            });
            element.reset();
            await onChange();
            ui.notify("Assignment added");
          }}
        >
          <div className="split">
            <ServicePicker
              label="Coverage zone"
              value={zone}
              options={zones.map((z) => ({
                value: z,
                label: z === "apex" ? "Apex hostname" : "Descendants",
              }))}
              onChange={(value) => setCoverage(value as DomainCoverage)}
            />
            <ServicePicker
              label="Project"
              value={project}
              options={projects.map((p) => ({
                value: p.id,
                label: p.name,
              }))}
              onChange={(value) => {
                setProject(value);
                setEnvironment("");
              }}
            />
            <ServicePicker
              label="Environment"
              value={environment}
              options={[
                { value: "", label: "All environments (including previews)" },
                ...(environments ?? [])
                  .filter((env) => env.state === "enabled")
                  .map((env) => ({
                    value: env.id,
                    label: env.name,
                  })),
              ]}
              onChange={setEnvironment}
            />
          </div>
          {restricted && zone === "descendants" && (
            <div className="split">
              <ServicePicker
                label="Assignment pattern"
                value={patternKind}
                options={[
                  { value: "host", label: "Exact hostname" },
                  { value: "wildcard", label: "One-label wildcard" },
                  { value: "namespace", label: "Subdomain namespace" },
                ]}
                onChange={(value) => setPattern(value as DomainPattern)}
              />
              <Field
                label="Pattern"
                name="pattern"
                required
                placeholder={
                  patternKind === "wildcard"
                    ? `*.${domain.name}`
                    : `app.${domain.name}`
                }
              />
            </div>
          )}
          {restricted && zone === "descendants" && (
            <p className="small muted">
              A wildcard matches one label. A namespace matches descendants at
              any depth, but not its own apex.
            </p>
          )}
          <div>
            <button className="primary" disabled={!project}>
              Add assignment
            </button>
          </div>
        </AsyncForm>
      ) : (
        <p className="small muted">
          All projects can use this coverage. Use Selected projects or
          Restricted to add assignments.
        </p>
      )}
    </div>
  );
}
