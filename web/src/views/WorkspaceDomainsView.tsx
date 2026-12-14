import { useQueryClient, useSuspenseQuery } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";
import { useParams } from "react-router-dom";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import type { DomainGrant, WorkspaceDomain } from "../services/types";
import { normalizeDomainName } from "../lib/domains";
import { Heading } from "../components/Heading";
import { AsyncForm, Field } from "../components/ui";
import { Icon } from "../components/Icon";
import { CopyValue, ServicePicker } from "../components/ServiceUI";
import {
  DomainPolicyEditor,
  domainMutationPath,
  policyOptions,
} from "../components/DomainPolicyEditor";
import { useLiveSubscription } from "../providers/LiveProvider";
import "./WorkspaceDomainsView.css";

export function WorkspaceDomainsView() {
  const id = useParams().workspaceId!,
    ui = useUI(),
    client = useQueryClient();
  const path = `workspaces/${id}/domains`;
  const [editing, setEditing] = useState("");
  const [verifying, setVerifying] = useState("");
  const [adding, setAdding] = useState(false);
  const [search, setSearch] = useState("");
  const [needsDNS, setNeedsDNS] = useState(false);
  const addButton = useRef<HTMLButtonElement>(null);
  const focusEditor = useCallback((element: HTMLDivElement | null) => {
    if (!element) return;
    element.focus({ preventScroll: true });
    element.scrollIntoView?.({ block: "start" });
  }, []);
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
  const unverified = data.domains.filter((domain) => !domain.verified).length;
  const routes = data.domains.reduce(
    (total, domain) => total + domain.routes,
    0,
  );
  const visible = data.domains.filter(
    (domain) =>
      (!needsDNS || !domain.verified) &&
      domain.name.toLowerCase().includes(search.trim().toLowerCase()),
  );
  const closeForm = () => {
    setAdding(false);
    addButton.current?.focus();
  };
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
        subtitle="Your workspace’s public addresses. Connect a domain, then put it to work."
        actions={
          data.can_manage && (
            <button
              ref={addButton}
              className={adding ? "" : "primary"}
              aria-expanded={adding}
              aria-controls="workspace-domain-create"
              onClick={() => setAdding(!adding)}
            >
              <Icon name={adding ? "close" : "plus"} />
              {adding ? "Cancel" : "Add domain"}
            </button>
          )
        }
      />
      <section className="domain-directory">
        {data.can_manage && adding && (
          <WorkspaceDomainForm
            key={id}
            path={path}
            onCancel={closeForm}
            onAdded={async (domain, policy) => {
              await refresh();
              setSearch("");
              setNeedsDNS(false);
              setEditing(policy === "all" ? "" : domain.id);
              if (policy === "all") closeForm();
              else setAdding(false);
            }}
          />
        )}
        {data.domains.length ? (
          <>
            <div className="domain-directory-overview">
              <span>
                <strong>{data.domains.length}</strong>{" "}
                {data.domains.length === 1 ? "domain" : "domains"}
              </span>
              <span className="domain-directory-verified">
                <Icon name="shield-check" /> {data.domains.length - unverified}{" "}
                DNS verified
              </span>
              <span>
                <Icon name="share" /> {routes}{" "}
                {routes === 1 ? "route" : "routes"}
              </span>
            </div>
            <div className="domain-directory-surface">
              <div className="domain-directory-toolbar">
                <div
                  className="domain-directory-filters"
                  aria-label="Filter domains"
                >
                  <button
                    aria-pressed={!needsDNS}
                    onClick={() => setNeedsDNS(false)}
                  >
                    All domains
                  </button>
                  <button
                    aria-pressed={needsDNS}
                    onClick={() => setNeedsDNS(true)}
                  >
                    Needs DNS <span>{unverified}</span>
                  </button>
                </div>
                <label className="domain-directory-search">
                  <Icon name="search" />
                  <input
                    aria-label="Search domains"
                    placeholder="Find a domain…"
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                  />
                </label>
              </div>
              <div className="domain-directory-entries">
                {visible.map((d) => (
                  <div className="domain-entry-group" key={d.id}>
                    <article className="domain-entry" aria-label={d.name}>
                      <div className="domain-entry-identity">
                        <span className="domain-entry-mark" aria-hidden="true">
                          <Icon name="globe" />
                        </span>
                        <div>
                          <h2>{d.name}</h2>
                          <div
                            className="domain-entry-status"
                            data-verified={!!d.verified}
                          >
                            <Icon name={d.verified ? "check" : "clock"} />
                            {d.verified
                              ? "DNS verified"
                              : "Awaiting DNS verification"}
                          </div>
                        </div>
                      </div>
                      <div
                        className="domain-entry-access"
                        aria-label="Project access"
                      >
                        {(["apex", "descendants"] as const)
                          .filter((zone) =>
                            zone === "apex" ? d.apex : d.subdomains,
                          )
                          .map((zone) => (
                            <div key={zone}>
                              <span>
                                {zone === "apex" ? "Root domain" : "Subdomains"}
                              </span>
                              <strong>
                                <Icon
                                  name={
                                    d.policies?.[zone] === "all"
                                      ? "users"
                                      : "lock"
                                  }
                                />
                                {policyOptions.find(
                                  (option) =>
                                    option.value === d.policies?.[zone],
                                )?.label ?? "Not assigned"}
                              </strong>
                            </div>
                          ))}
                        <span className="domain-entry-routes">
                          {d.routes} {d.routes === 1 ? "route" : "routes"}{" "}
                          connected
                        </span>
                      </div>
                      {data.can_manage && (
                        <div className="domain-entry-actions">
                          {!d.verified && (
                            <button
                              className="domain-entry-verify"
                              disabled={verifying === d.id}
                              onClick={() => void verifyDomain(d)}
                            >
                              {verifying === d.id ? "Verifying…" : "Verify DNS"}
                            </button>
                          )}
                          <button
                            className="domain-entry-manage"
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
                            className="icon-button domain-entry-remove"
                            aria-label={`Remove ${d.name}`}
                            title="Remove domain"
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
                          </button>
                        </div>
                      )}
                    </article>
                    {!d.verified &&
                      d.verification_record &&
                      d.verification_token && (
                        <details className="domain-entry-dns">
                          <summary>
                            <Icon name="terminal" /> DNS setup instructions
                          </summary>
                          <p>
                            Add this TXT record at your DNS provider, then
                            select Verify DNS.
                          </p>
                          <dl>
                            <div>
                              <dt>Type</dt>
                              <dd>TXT</dd>
                            </div>
                            <div>
                              <dt>Name</dt>
                              <dd>
                                <CopyValue value={d.verification_record} />
                              </dd>
                            </div>
                            <div>
                              <dt>Value</dt>
                              <dd>
                                <CopyValue value={d.verification_token} />
                              </dd>
                            </div>
                          </dl>
                        </details>
                      )}
                    {data.can_manage && editing === d.id && (
                      <div
                        ref={focusEditor}
                        className="domain-entry-editor"
                        role="region"
                        aria-label={`${d.name} project access`}
                        tabIndex={-1}
                      >
                        <DomainPolicyEditor
                          key={`${d.id}:${JSON.stringify(d.policies)}`}
                          domain={d}
                          grants={data.grants?.[d.id] ?? []}
                          workspace={id}
                          path={`${path}/${d.id}`}
                          onChange={refresh}
                        />
                      </div>
                    )}
                  </div>
                ))}
                {!visible.length && (
                  <div className="domain-directory-no-results">
                    <Icon name="search" />
                    <h2>No matching domains</h2>
                    <p>Try a different name or clear your filters.</p>
                    <button
                      onClick={() => {
                        setSearch("");
                        setNeedsDNS(false);
                      }}
                    >
                      Clear filters
                    </button>
                  </div>
                )}
              </div>
            </div>
          </>
        ) : (
          <div className="domain-directory-empty">
            <div className="domain-directory-empty-mark">
              <Icon name="globe" />
            </div>
            <span className="eyebrow">A home for your projects</span>
            <h2>Your next address starts here.</h2>
            <p>
              {data.can_manage
                ? "Bring a domain you own. Choose which projects can use it, then connect your DNS."
                : "A workspace administrator can add domains and make them available to your projects."}
            </p>
          </div>
        )}
      </section>
    </>
  );
}

function WorkspaceDomainForm({
  path,
  onAdded,
  onCancel,
}: {
  path: string;
  onAdded: (domain: WorkspaceDomain, policy: string) => Promise<void>;
  onCancel: () => void;
}) {
  const ui = useUI();
  const [name, setName] = useState("");
  const [policy, setPolicy] = useState("restricted");
  const [subdomains, setSubdomains] = useState(false);
  const normalized = normalizeDomainName(name);
  const wildcard = normalized.startsWith("*.");
  return (
    <section
      id="workspace-domain-create"
      className="domain-create"
      aria-label="Add a domain"
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onCancel();
        }
      }}
    >
      <div className="domain-create-heading">
        <Icon name="globe" />
        <h2>New domain</h2>
        <span>One address. Any project.</span>
      </div>
      <AsyncForm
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
        <div className="domain-create-fields">
          <Field
            label="Domain"
            name="name"
            required
            autoFocus
            placeholder="example.com or *.example.com"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            value={name}
            onChange={(event) => setName(event.target.value)}
            onBlur={() => setName(normalized)}
          />
          <ServicePicker
            label="Project access"
            value={policy}
            options={policyOptions}
            onChange={setPolicy}
          />
          <div className="domain-create-options">
            {!wildcard && (
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={subdomains}
                  onChange={(event) => setSubdomains(event.target.checked)}
                />
                Include all subdomains
              </label>
            )}
            {wildcard && (
              <p>
                Only subdomains are included. Add the root domain separately if
                you need it.
              </p>
            )}
            <details>
              <summary>Advanced options</summary>
              <label className="inline-check">
                <input type="checkbox" name="detach" />
                Detach public routes that would no longer be allowed under this
                more-specific domain
              </label>
            </details>
            <p className="domain-create-policy-note" aria-live="polite">
              {policy === "all"
                ? "Available to every project in this workspace."
                : "You’ll choose which projects can use this domain next."}
            </p>
          </div>
          <button className="primary domain-create-submit">
            <Icon name="plus" />
            Add domain
          </button>
        </div>
      </AsyncForm>
    </section>
  );
}
