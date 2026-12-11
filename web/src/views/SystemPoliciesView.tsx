import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ErrorMessage, Loading } from "../components/ui";
import { useLiveSubscription } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { PlatformPolicies } from "../services/types";

export function SystemPoliciesView() {
  const { user } = useSession();
  const admin = !!user?.platform_admin;
  const client = useQueryClient();
  const query = queries.policies();
  const status = useQuery(query);
  useLiveSubscription({ topic: "system_policies" });

  const [draft, setDraft] = useState<PlatformPolicies>();
  const save = useMutation({
    mutationFn: (body: PlatformPolicies) =>
      request<PlatformPolicies>("system/policies", body, "PUT"),
    onSuccess: (data) => {
      void client.cancelQueries({ queryKey: query.queryKey, exact: true });
      client.setQueryData(query.queryKey, data);
      setDraft(undefined);
    },
  });

  const saved = status.data;
  const current = (admin ? draft : undefined) ?? saved;
  const changed =
    !!saved &&
    !!current &&
    (current.git_source.allow_local !== saved.git_source.allow_local ||
      current.git_source.allow_private_network !==
        saved.git_source.allow_private_network ||
      current.domains.require_dns_verification !==
        saved.domains.require_dns_verification ||
      current.domains.restrict_project_domains !==
        saved.domains.restrict_project_domains ||
      current.domains.admin_bypass !== saved.domains.admin_bypass);

  const updateDraft = (
    updater: (prev: PlatformPolicies) => PlatformPolicies,
  ) => {
    if (!current) return;
    setDraft(updater(current));
    if (save.isError) save.reset();
  };

  return (
    <div className="stack">
      {status.isPending && <Loading />}
      <ErrorMessage error={status.error} />
      {current && (
        <form
          className="stack"
          onSubmit={(event) => {
            event.preventDefault();
            if (admin && changed && !save.isPending) {
              save.mutate(current);
            }
          }}
        >
          <section
            className="panel panel-pad"
            aria-labelledby="git-source-policy-title"
          >
            <div className="section-head">
              <div>
                <h2 id="git-source-policy-title">Git source policy</h2>
                <p className="small muted">
                  Control which Git repository locations deployments and build
                  bots are allowed to clone.
                </p>
              </div>
            </div>
            <div className="stack">
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.git_source.allow_local}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft((prev) => ({
                      ...prev,
                      git_source: {
                        ...prev.git_source,
                        allow_local: event.target.checked,
                      },
                    }))
                  }
                />
                <span>
                  Allow host-local Git repositories (<code>file://</code> and
                  local filesystem paths)
                </span>
              </label>
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.git_source.allow_private_network}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft((prev) => ({
                      ...prev,
                      git_source: {
                        ...prev.git_source,
                        allow_private_network: event.target.checked,
                      },
                    }))
                  }
                />
                <span>
                  Allow private-network and link-local Git hosts (for
                  self-hosted Git servers on LAN or VPN)
                </span>
              </label>
            </div>
          </section>

          <section
            className="panel panel-pad"
            aria-labelledby="domain-policy-title"
          >
            <div className="section-head">
              <div>
                <h2 id="domain-policy-title">Domain policy</h2>
                <p className="small muted">
                  Control DNS ownership verification and workspace-level domain
                  restrictions across the instance.
                </p>
              </div>
            </div>
            <div className="stack">
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.domains.require_dns_verification}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft((prev) => ({
                      ...prev,
                      domains: {
                        ...prev.domains,
                        require_dns_verification: event.target.checked,
                      },
                    }))
                  }
                />
                <span>
                  Require DNS TXT challenge verification before a workspace
                  domain can be attached to routes or certificates
                </span>
              </label>
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.domains.restrict_project_domains}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft((prev) => ({
                      ...prev,
                      domains: {
                        ...prev.domains,
                        restrict_project_domains: event.target.checked,
                      },
                    }))
                  }
                />
                <span>
                  Restrict projects to domains allowed by their workspace
                  (disable to allow any project to attach any unused domain)
                </span>
              </label>
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.domains.admin_bypass}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft((prev) => ({
                      ...prev,
                      domains: {
                        ...prev.domains,
                        admin_bypass: event.target.checked,
                      },
                    }))
                  }
                />
                <span>
                  Allow Platform Admins to attach any unused domain in any
                  project or workspace without DNS verification
                </span>
              </label>
            </div>
          </section>

          <ErrorMessage error={save.error} />
          {admin ? (
            <div className="form-actions">
              <button className="primary" disabled={!changed || save.isPending}>
                {save.isPending ? "Saving…" : "Save policies"}
              </button>
            </div>
          ) : (
            <p className="small muted">
              Only Platform Admins can change platform security policies.
            </p>
          )}
        </form>
      )}
    </div>
  );
}
