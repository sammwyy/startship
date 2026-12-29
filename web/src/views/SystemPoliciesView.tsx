import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ServiceModal } from "../components/ServiceUI";
import { ErrorMessage, Loading } from "../components/ui";
import { useLiveSubscription } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { PlatformPolicies } from "../services/types";
import "./SystemPoliciesView.css";

type PolicyDraft = {
  [Section in keyof PlatformPolicies]?: Partial<PlatformPolicies[Section]>;
};

const tokenImpact =
  "While this policy is on, personal access tokens are blocked for both the API and MCP.";

type TOTPImpact = {
  users_needing_enrollment: number;
  tokens_newly_blocked: number;
  tokens_used_recently: number;
};

function TOTPImpactPreview() {
  const { data, isError, isFetching } = useQuery({
    queryKey: ["totp-impact"],
    queryFn: ({ signal }) =>
      request<TOTPImpact>("system/totp-impact", undefined, "GET", signal),
    gcTime: 0,
    retry: false,
    staleTime: 0,
    refetchOnWindowFocus: false,
  });

  return (
    <div className="service-config-body" aria-live="polite">
      {data && !isFetching && !isError ? (
        <>
          <dl className="totp-impact-counts">
            <dt>Users who need to enroll</dt>
            <dd>{data.users_needing_enrollment.toLocaleString()}</dd>
            <dt>Personal tokens that would stop working</dt>
            <dd>{data.tokens_newly_blocked.toLocaleString()}</dd>
            <dt>Of those, used in the last 7 days</dt>
            <dd>{data.tokens_used_recently.toLocaleString()}</dd>
          </dl>
          <p className="small muted">
            Recent use does not identify which automations rely on these tokens.
          </p>
        </>
      ) : (
        <p className="small muted">
          {isError ? "Impact preview unavailable." : "Checking impact…"}
        </p>
      )}
    </div>
  );
}

function changedFields<T>(draft: Partial<T> | undefined, saved: T) {
  const changes: Partial<T> = {};
  if (draft) {
    for (const field in draft) {
      if (draft[field] !== saved[field]) changes[field] = draft[field];
    }
  }
  return Object.keys(changes).length ? changes : undefined;
}

export function SystemPoliciesView() {
  const { user } = useSession();
  const admin = !!user?.platform_admin;
  const client = useQueryClient();
  const query = queries.policies();
  const status = useQuery(query);
  useLiveSubscription({ topic: "system_policies" });

  const [draft, setDraft] = useState<PolicyDraft>({});
  const [confirmEnable, setConfirmEnable] = useState(false);
  const save = useMutation({
    mutationFn: (body: PolicyDraft) =>
      request<PlatformPolicies>("system/policies", body, "PUT"),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: query.queryKey, exact: true });
      setDraft({});
    },
  });

  const saved = status.data;
  const changes: PolicyDraft = {};
  if (admin && saved) {
    const gitSource = changedFields(draft.git_source, saved.git_source);
    const domains = changedFields(draft.domains, saved.domains);
    const security = changedFields(draft.security, saved.security);
    if (gitSource) changes.git_source = gitSource;
    if (domains) changes.domains = domains;
    if (security) changes.security = security;
  }
  const changed = Object.keys(changes).length > 0;
  const current = saved && {
    git_source: { ...saved.git_source, ...changes.git_source },
    domains: { ...saved.domains, ...changes.domains },
    security: { ...saved.security, ...changes.security },
  };

  const updateDraft = <
    Section extends keyof PlatformPolicies,
    Field extends keyof PlatformPolicies[Section],
  >(
    section: Section,
    field: Field,
    value: PlatformPolicies[Section][Field],
  ) => {
    if (!saved) return;
    setDraft((prev) => {
      const fields: Partial<PlatformPolicies[Section]> = {
        ...(prev[section] ?? {}),
      };
      if (value === saved[section][field]) delete fields[field];
      else fields[field] = value;
      return { ...prev, [section]: fields };
    });
    if (save.isError) save.reset();
  };

  return (
    <div className="settings-stack">
      {status.isPending && <Loading />}
      <ErrorMessage error={status.error} />
      {current && (
        <form
          className="settings-stack"
          onSubmit={(event) => {
            event.preventDefault();
            if (admin && changed && !save.isPending) {
              if (changes.security?.require_totp) setConfirmEnable(true);
              else save.mutate(changes);
            }
          }}
        >
          <section
            className="panel panel-pad"
            aria-labelledby="two-factor-policy"
          >
            <div className="section-head">
              <div>
                <h2 id="two-factor-policy">Sign-in security</h2>
                <p className="small muted">
                  Require an authenticator for every user. Unverified sessions
                  must complete setup or verify a code before they can continue.
                </p>
              </div>
            </div>
            <label className="inline-check">
              <input
                type="checkbox"
                checked={current.security.require_totp ?? false}
                disabled={!admin || save.isPending}
                onChange={(event) =>
                  updateDraft("security", "require_totp", event.target.checked)
                }
              />
              <span>Require two-factor authentication</span>
            </label>
            <p className="small" role="note">
              {tokenImpact}
            </p>
          </section>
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
            <div
              className="check-options"
              role="group"
              aria-labelledby="git-source-policy-title"
            >
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.git_source.allow_local}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft(
                      "git_source",
                      "allow_local",
                      event.target.checked,
                    )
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
                    updateDraft(
                      "git_source",
                      "allow_private_network",
                      event.target.checked,
                    )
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
            <div
              className="check-options"
              role="group"
              aria-labelledby="domain-policy-title"
            >
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={current.domains.require_dns_verification}
                  disabled={!admin || save.isPending}
                  onChange={(event) =>
                    updateDraft(
                      "domains",
                      "require_dns_verification",
                      event.target.checked,
                    )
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
                    updateDraft(
                      "domains",
                      "restrict_project_domains",
                      event.target.checked,
                    )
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
                    updateDraft("domains", "admin_bypass", event.target.checked)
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
      {admin && confirmEnable && changes.security?.require_totp && (
        <ServiceModal
          title="Require two-factor authentication?"
          eyebrow=""
          description={tokenImpact}
          onClose={() => setConfirmEnable(false)}
          className="totp-impact-modal"
        >
          <TOTPImpactPreview />
          <div className="service-modal-foot">
            <button type="button" onClick={() => setConfirmEnable(false)}>
              Cancel
            </button>
            <button
              className="primary"
              type="button"
              onClick={() => {
                setConfirmEnable(false);
                save.mutate(changes);
              }}
            >
              Require two-factor authentication
            </button>
          </div>
        </ServiceModal>
      )}
    </div>
  );
}
