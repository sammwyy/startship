import { useQueryClient, useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useParams } from "react-router-dom";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import type { DomainGrant, WorkspaceDomain } from "../services/types";
import { normalizeDomainName } from "../lib/domains";
import { Heading } from "../components/Heading";
import { AsyncForm, Empty, Field } from "../components/ui";
import { domainPatterns } from "../components/HostPicker";
import { Icon } from "../components/Icon";
import { ServicePicker } from "../components/ServiceUI";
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
        subtitle="Add domains your projects can use, then point their DNS to this server."
      />
      <section className="workspace-domains">
        {data.can_manage && (
          <WorkspaceDomainForm
            key={id}
            path={path}
            onAdded={async (domain, policy) => {
              await refresh();
              setEditing(policy === "all" ? "" : domain.id);
            }}
          />
        )}
        {data.domains.length ? (
          <div className="panel table-panel workspace-domain-list">
            <table className="domain-table">
              <thead>
                <tr>
                  <th>Domain</th>
                  <th>DNS</th>
                  <th>Project access</th>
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
                        <span>{d.name}</span>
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
                    <td data-label="DNS">
                      {d.verified ? "Verified" : "Unverified"}
                    </td>
                    <td data-label="Project access">
                      <div className="workspace-domain-patterns">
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
                    <td data-label="Routes">{d.routes}</td>
                    <td className="row-actions">
                      {data.can_manage && (
                        <div className="workspace-domain-actions">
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
                              ? "Close access"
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
                        </div>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty title="No domains yet">
            {data.can_manage
              ? "Add a domain above to make it available to your projects."
              : "A workspace administrator adds the domains projects can use."}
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
      </section>
    </>
  );
}

function WorkspaceDomainForm({
  path,
  onAdded,
}: {
  path: string;
  onAdded: (domain: WorkspaceDomain, policy: string) => Promise<void>;
}) {
  const ui = useUI();
  const [name, setName] = useState("");
  const [policy, setPolicy] = useState("restricted");
  const [subdomains, setSubdomains] = useState(false);
  const normalized = normalizeDomainName(name);
  const wildcard = normalized.startsWith("*.");
  return (
    <AsyncForm
      className="panel panel-pad workspace-domain-form"
      clearErrorOnChange
      onSubmit={async (form, element) => {
        const domain = await request<WorkspaceDomain>(
          domainMutationPath(path, form),
          {
            name: normalized,
            subdomains: wildcard || subdomains,
            policies: {
              ...(!wildcard && { apex: policy }),
              ...((wildcard || subdomains) && { descendants: policy }),
            },
          },
        );
        await onAdded(domain, policy);
        element.reset();
        setName("");
        setSubdomains(false);
        setPolicy("restricted");
        ui.notify(
          policy === "all"
            ? "Domain added — available to all projects"
            : "Domain added — assign project access below",
        );
      }}
    >
      <div className="workspace-domain-fields">
        <div>
          <Field
            label="Domain"
            name="name"
            required
            placeholder="example.com or *.example.com"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            value={name}
            onChange={(event) => setName(event.target.value)}
            onBlur={() => setName(normalized)}
          />
          {!wildcard && (
            <label className="inline-check workspace-domain-subdomains">
              <input
                type="checkbox"
                checked={subdomains}
                onChange={(event) => setSubdomains(event.target.checked)}
              />
              Also allow subdomains, such as app.example.com
            </label>
          )}
          {wildcard && (
            <p className="small muted">
              Only subdomains are included. Add the root domain separately if
              you need it.
            </p>
          )}
        </div>
        <div>
          <ServicePicker
            label="Project access"
            value={policy}
            options={policyOptions}
            onChange={setPolicy}
          />
          <p className="small muted">
            {policy === "all"
              ? "Every project in this workspace can connect this domain."
              : "Choose which projects can use this domain after adding it."}
          </p>
        </div>
      </div>
      <details>
        <summary>Advanced options</summary>
        <label className="inline-check">
          <input type="checkbox" name="detach" />
          Detach public routes that would no longer be allowed under this
          more-specific domain
        </label>
      </details>
      <div className="workspace-domain-submit">
        <button className="primary">
          <Icon name="plus" />
          Add domain
        </button>
      </div>
    </AsyncForm>
  );
}
