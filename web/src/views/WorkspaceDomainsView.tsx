import { useQueryClient, useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useParams } from "react-router-dom";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import type { DomainGrant, WorkspaceDomain } from "../services/types";
import { text } from "../lib/project";
import { Heading } from "../components/Heading";
import { AsyncForm, Empty, Field } from "../components/ui";
import { domainPatterns } from "../components/HostPicker";
import { Icon } from "../components/Icon";
import {
  DomainPolicyEditor,
  domainMutationPath,
  policyOptions,
} from "../components/DomainPolicyEditor";
import { useLiveSubscription } from "../providers/LiveProvider";

export function WorkspaceDomainsView() {
  const id = useParams().workspaceId!,
    ui = useUI(),
    client = useQueryClient();
  const path = `workspaces/${id}/domains`;
  const [editing, setEditing] = useState("");
  const [verifying, setVerifying] = useState("");
  useLiveSubscription({ topic: "domain_grants", workspace_id: id });
  const { data } = useSuspenseQuery({
    queryKey: [path],
    queryFn: () =>
      request<{
        domains: WorkspaceDomain[];
        can_manage: boolean;
        grants?: Record<string, DomainGrant[]>;
      }>(path),
  });
  const current = data.domains.find((domain) => domain.id === editing);
  const refresh = () => client.invalidateQueries({ queryKey: [path] });
  const verifyDomain = async (d: WorkspaceDomain) => {
    setVerifying(d.id);
    try {
      await request(`${path}/${d.id}/verify`, undefined, "POST");
      await refresh();
      ui.notify(`Verified ${d.name}`);
    } catch (err) {
      ui.notify(err instanceof Error ? err.message : "DNS verification failed");
    } finally {
      setVerifying("");
    }
  };
  return (
    <>
      <Heading
        kicker="Workspace"
        title="Domains"
        subtitle="Manage hostname ownership and delegate access to projects and environments."
      />
      <section className="workspace-domains">
        {data.domains.length ? (
          <div className="panel table-panel">
            <table className="domain-table">
              <thead>
                <tr>
                  <th>Domain</th>
                  <th>DNS</th>
                  <th>Coverage and access</th>
                  <th>Routes</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {data.domains.map((d) => (
                  <tr key={d.id}>
                    <td>
                      <span className="domain-name">
                        <Icon name="globe" />
                        {d.name}
                      </span>
                      {!d.verified &&
                        d.verification_record &&
                        d.verification_token && (
                          <div className="small muted">
                            TXT <code>{d.verification_record}</code>{" "}
                            <code>{d.verification_token}</code>
                          </div>
                        )}
                    </td>
                    <td>{d.verified ? "Verified" : "Unverified"}</td>
                    <td>
                      <div className="chips">
                        {domainPatterns(d).map((p) => (
                          <code className="domain-pattern" key={p}>
                            {p}
                            {d.policies?.[
                              p.startsWith("*.") ? "descendants" : "apex"
                            ] && (
                              <>
                                {" "}
                                ·{" "}
                                {
                                  policyOptions.find(
                                    (option) =>
                                      option.value ===
                                      d.policies?.[
                                        p.startsWith("*.")
                                          ? "descendants"
                                          : "apex"
                                      ],
                                  )?.label
                                }
                              </>
                            )}
                          </code>
                        ))}
                      </div>
                    </td>
                    <td>{d.routes}</td>
                    <td className="row-actions">
                      {data.can_manage && (
                        <>
                          {!d.verified && (
                            <button
                              disabled={verifying === d.id}
                              onClick={() => void verifyDomain(d)}
                            >
                              {verifying === d.id ? "Verifying…" : "Verify DNS"}
                            </button>
                          )}
                          <button
                            aria-expanded={editing === d.id}
                            onClick={() =>
                              setEditing(editing === d.id ? "" : d.id)
                            }
                          >
                            {editing === d.id
                              ? "Close policies"
                              : "Manage access"}
                          </button>
                          <button
                            className="danger"
                            onClick={() =>
                              ui.dialog({
                                title: `Remove ${d.name}`,
                                description:
                                  "This removes the coverage and its assignments. The change is blocked if it invalidates a public route unless you explicitly detach it.",
                                fields: (
                                  <label className="inline-check">
                                    <input type="checkbox" name="detach" />
                                    Detach public routes that would no longer be
                                    allowed
                                  </label>
                                ),
                                submit: "Remove domain",
                                onSubmit: async (form) => {
                                  await request(
                                    domainMutationPath(`${path}/${d.id}`, form),
                                    undefined,
                                    "DELETE",
                                  );
                                  await refresh();
                                  ui.notify("Domain removed");
                                },
                              })
                            }
                          >
                            <Icon name="trash" />
                            Remove
                          </button>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty title="No domains yet">
            A workspace administrator adds the domains projects can use.
          </Empty>
        )}
        {data.can_manage && current && (
          <DomainPolicyEditor
            key={`${current.id}:${JSON.stringify(current.policies)}`}
            domain={current}
            grants={data.grants?.[current.id] ?? []}
            workspace={id}
            path={`${path}/${current.id}`}
            onChange={refresh}
          />
        )}
        {data.can_manage && (
          <AsyncForm
            className="panel panel-pad domain-form"
            onSubmit={async (form, element) => {
              await request(domainMutationPath(path, form), {
                name: text(form, "name"),
                subdomains: form.has("subdomains"),
              });
              element.reset();
              await refresh();
              ui.notify("Domain added");
            }}
          >
            <Field
              label="Domain"
              name="name"
              required
              placeholder="example.com or *.example.com"
              autoComplete="off"
            />
            <label className="inline-check">
              <input type="checkbox" name="subdomains" />
              Include descendant coverage
            </label>
            <p className="small muted">
              New coverage starts Restricted. Add assignments or change its
              policy after registering.
            </p>
            <label className="inline-check">
              <input type="checkbox" name="detach" />
              Detach public routes that would no longer be allowed under this
              more-specific domain
            </label>
            <button className="primary">
              <Icon name="plus" />
              Add domain
            </button>
          </AsyncForm>
        )}
      </section>
    </>
  );
}
