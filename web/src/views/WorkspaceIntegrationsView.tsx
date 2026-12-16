import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useLiveFeed } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { text } from "../lib/project";
import { remove, request } from "../services/api";
import { queries } from "../services/queries";
import type {
  GitHubIntegration,
  GitHubIntegrations,
  GitHubRepository,
} from "../services/types";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";
import { ErrorMessage, Field, Loading } from "../components/ui";
import { useGitHubManifest } from "./useGitHubManifest";
import "./WorkspaceIntegrationsView.css";

const statusLabels: Record<GitHubIntegration["status"], string> = {
  active: "Active",
  suspended: "Suspended on GitHub",
  revoked: "Uninstalled on GitHub",
  permissions: "Permissions changed",
  disconnected: "Disconnected",
};

function when(seconds?: number) {
  return seconds ? new Date(seconds * 1000).toLocaleString() : "Never";
}

function GitHubAccountAvatar({
  integration,
}: {
  integration: GitHubIntegration;
}) {
  const [failedUrl, setFailedUrl] = useState<string | null>(null);
  const src = integration.account_avatar_url;
  const showImage = !!src && failedUrl !== src;
  return (
    <span
      className={
        showImage ? "integration-avatar has-avatar" : "integration-avatar"
      }
      aria-hidden="true"
    >
      {showImage ? (
        <img
          src={src}
          alt=""
          loading="lazy"
          referrerPolicy="no-referrer"
          onError={() => setFailedUrl(src)}
        />
      ) : (
        <Icon name="github" />
      )}
    </span>
  );
}

function IntegrationRepositories({
  workspaceId,
  integrationId,
}: {
  workspaceId: string;
  integrationId: string;
}) {
  const [filter, setFilter] = useState("");
  const detail = useQuery(queries.integration(workspaceId, integrationId));
  if (detail.isPending) {
    return (
      <div className="integration-repos-drawer">
        <Loading label="Loading repositories…" />
      </div>
    );
  }
  if (detail.isError) {
    return (
      <div className="integration-repos-drawer">
        <ErrorMessage error={detail.error} />
      </div>
    );
  }
  const repos: GitHubRepository[] = detail.data?.repositories ?? [];
  const query = filter.trim().toLowerCase();
  const visible = query
    ? repos.filter((r) => r.full_name.toLowerCase().includes(query))
    : repos;

  return (
    <div className="integration-repos-drawer">
      <div className="integration-repos-head">
        <span className="small muted">
          {repos.length} synced{" "}
          {repos.length === 1 ? "repository" : "repositories"}
        </span>
        {repos.length > 5 && (
          <label className="integration-repos-search">
            <Icon name="search" />
            <input
              type="search"
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
              placeholder="Filter repositories…"
              aria-label="Filter repositories"
            />
          </label>
        )}
      </div>
      {visible.length === 0 ? (
        <p className="small muted integration-repos-empty">
          {repos.length === 0
            ? "No repositories synced for this installation yet."
            : "No repositories match your filter."}
        </p>
      ) : (
        <ul className="integration-repos-list">
          {visible.map((repo) => (
            <li
              key={repo.repository_id}
              className={
                repo.available
                  ? "integration-repo-row"
                  : "integration-repo-row unavailable"
              }
            >
              <a
                className="integration-repo-name"
                href={`https://github.com/${repo.full_name}`}
                target="_blank"
                rel="noopener"
              >
                {repo.full_name}
              </a>
              <span className="integration-repo-meta">
                {repo.default_branch && (
                  <span className="integration-pill">
                    <Icon name="branch" />
                    {repo.default_branch}
                  </span>
                )}
                <span className="integration-pill">
                  {repo.private ? "Private" : "Public"}
                </span>
                {!repo.available && (
                  <span className="integration-pill warning">Unavailable</span>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function WorkspaceIntegrationsView() {
  const id = useParams().workspaceId!,
    ui = useUI(),
    client = useQueryClient(),
    { user } = useSession(),
    [params] = useSearchParams();
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [refreshingId, setRefreshingId] = useState<string | null>(null);
  const fallback = useQuery(queries.integrations(id));
  const live = useLiveFeed<GitHubIntegrations>({
    topic: "integrations",
    workspace_id: id,
  });
  const data = live.data ?? fallback.data;
  const manifest = useGitHubManifest();
  const base = `workspaces/${id}/integrations`;
  const connect = async (installation?: string) => {
    const query =
      installation === undefined
        ? ""
        : "?" + new URLSearchParams({ installation_id: installation });
    const attempt = await request<{ url: string }>(
      `${base}/github/connect${query}`,
      {},
    );
    window.location.assign(attempt.url);
  };
  const connectExisting = () =>
    ui.dialog({
      title: "Connect existing installation",
      description:
        "Open Configure for this installation on GitHub. Enter the number at the end of the URL, after /installations/.",
      submit: "Continue to GitHub",
      fields: <Field label="Installation ID" name="installation_id" required />,
      onSubmit: (form) => connect(text(form, "installation_id")),
    });

  const integrations = data?.integrations ?? [];
  const activeCount = integrations.filter((i) => i.status === "active").length;
  const totalRepos = integrations.reduce(
    (sum, i) => sum + (i.status === "active" ? i.repositories : 0),
    0,
  );
  const totalUnavailable = integrations.reduce(
    (sum, i) => sum + i.unavailable_repositories,
    0,
  );
  const totalProjects = integrations.reduce((sum, i) => sum + i.projects, 0);

  return (
    <>
      <Heading
        kicker="Workspace"
        title="Integrations"
        subtitle="GitHub installations that belong to this workspace. Projects deploy through them, so they keep working when members leave."
        actions={
          data?.configured ? (
            <>
              {user?.platform_admin && (
                <Link
                  className="button"
                  to={`/system/github?workspace=${encodeURIComponent(id)}`}
                >
                  <Icon name="settings" />
                  App settings
                </Link>
              )}
              {data.can_manage && (
                <>
                  <button className="button" onClick={connectExisting}>
                    Connect existing installation
                  </button>
                  <button
                    className="primary"
                    onClick={() =>
                      connect().catch((error) => ui.notify(String(error)))
                    }
                  >
                    <Icon name="github" />
                    Connect GitHub
                  </button>
                </>
              )}
            </>
          ) : data &&
            !data.configured &&
            data.can_manage &&
            user?.platform_admin ? (
            <button
              className="primary"
              disabled={manifest.isPending}
              onClick={() => manifest.mutate({ workspace_id: id })}
            >
              <Icon name="github" />
              {manifest.isPending ? "Opening GitHub…" : "Create GitHub App"}
            </button>
          ) : undefined
        }
      />
      {params.get("error") && <ErrorMessage error={params.get("error")} />}
      <ErrorMessage error={manifest.error} />
      {params.get("connected") && (
        <p className="note" role="status">
          GitHub installation connected.
        </p>
      )}
      {!data ? (
        fallback.isError ? (
          <ErrorMessage error={fallback.error} />
        ) : (
          <Loading />
        )
      ) : !data.configured ? (
        <section className="panel panel-pad github-hud-empty">
          <span className="github-hud-mark" aria-hidden="true">
            <Icon name="github" />
          </span>
          <div className="github-hud-empty-body">
            <h2>GitHub App not registered</h2>
            <p className="small muted">
              {user?.platform_admin ? (
                <>
                  Create the App on GitHub, then choose which repositories this
                  workspace can access. Connected accounts also sync their
                  avatar as the workspace logo. For organization-owned Apps or
                  manual registration, use{" "}
                  <Link
                    className="github-app-settings-link"
                    to={`/system/github?workspace=${encodeURIComponent(id)}`}
                  >
                    System settings
                  </Link>
                  .
                </>
              ) : (
                "A Platform Admin must register the instance GitHub App first."
              )}
            </p>
          </div>
        </section>
      ) : integrations.length === 0 ? (
        <section className="panel panel-pad github-hud-empty">
          <span className="github-hud-mark" aria-hidden="true">
            <Icon name="github" />
          </span>
          <div className="github-hud-empty-body">
            <h2>No GitHub integrations</h2>
            <p className="small muted">
              {data.can_manage
                ? "Connect a GitHub account or organization to deploy its repositories and sync its avatar as this workspace's logo."
                : "Ask a workspace administrator to connect GitHub."}
            </p>
            {data.app_slug && (
              <p className="small muted">
                Instance App: <code>{data.app_slug}</code>
              </p>
            )}
          </div>
        </section>
      ) : (
        <div className="github-hud">
          <div className="stats github-hud-stats">
            <div className={activeCount > 0 ? "stat stat-positive" : "stat"}>
              <div>
                <strong>
                  {activeCount === integrations.length
                    ? activeCount
                    : `${activeCount} / ${integrations.length}`}
                </strong>
                <span>
                  Connected {integrations.length === 1 ? "account" : "accounts"}
                  {data.app_slug ? ` · ${data.app_slug}` : ""}
                </span>
              </div>
              <Icon name="github" />
            </div>
            <div className="stat">
              <div>
                <strong>{totalRepos}</strong>
                <span>
                  Accessible {totalRepos === 1 ? "repository" : "repositories"}
                  {totalUnavailable > 0
                    ? ` · ${totalUnavailable} unavailable`
                    : ""}
                </span>
              </div>
              <Icon name="branch" />
            </div>
            <div className="stat">
              <div>
                <strong>{totalProjects}</strong>
                <span>
                  Linked {totalProjects === 1 ? "project" : "projects"}
                </span>
              </div>
              <Icon name="layers" />
            </div>
          </div>

          <div className="github-hud-list">
            {integrations.map((i) => {
              const isOpen = !!expanded[i.id];
              const isRefreshing = refreshingId === i.id;
              const isWorkspaceLogo = data.avatar_integration_id === i.id;
              return (
                <article
                  key={i.id}
                  className="panel github-hud-card"
                  data-status={i.status}
                >
                  <div className="github-hud-card-head">
                    <div className="integration-account">
                      <GitHubAccountAvatar integration={i} />
                      <div className="integration-identity">
                        <div className="integration-title-row">
                          {i.account_url ? (
                            <a
                              className="integration-login"
                              href={i.account_url}
                              target="_blank"
                              rel="noopener"
                            >
                              <strong>{i.account_login}</strong>
                            </a>
                          ) : (
                            <strong className="integration-login">
                              {i.account_login}
                            </strong>
                          )}
                          <span className="integration-pill">
                            {i.account_type}
                          </span>
                          {isWorkspaceLogo && (
                            <span className="integration-pill accent">
                              Workspace logo
                            </span>
                          )}
                        </div>
                        <small>
                          Connected by {i.connected_actor}
                          {i.installation_id
                            ? ` · Installation #${i.installation_id}`
                            : ""}
                        </small>
                      </div>
                    </div>
                    <span className="integration-status" data-status={i.status}>
                      {statusLabels[i.status]}
                    </span>
                  </div>

                  {i.remediation && (
                    <div className="integration-remediation-box" role="note">
                      {i.remediation}
                    </div>
                  )}

                  <dl className="github-hud-meta">
                    <div>
                      <dt>Repositories</dt>
                      <dd>
                        <span>
                          {i.repository_selection === "all"
                            ? `All (${i.repositories})`
                            : i.repositories}
                        </span>
                        {i.unavailable_repositories > 0 && (
                          <small className="integration-remediation">
                            {i.unavailable_repositories} no longer accessible
                          </small>
                        )}
                      </dd>
                    </div>
                    <div>
                      <dt>Linked projects</dt>
                      <dd>{i.projects}</dd>
                    </div>
                    <div>
                      <dt>Connected</dt>
                      <dd>{when(i.connected_at)}</dd>
                    </div>
                    <div>
                      <dt>Last validated</dt>
                      <dd>{when(i.verified_at)}</dd>
                    </div>
                  </dl>

                  <div className="github-hud-actions">
                    <button
                      type="button"
                      aria-expanded={isOpen}
                      onClick={() =>
                        setExpanded((prev) => ({
                          ...prev,
                          [i.id]: !prev[i.id],
                        }))
                      }
                    >
                      <Icon name="branch" />
                      {isOpen ? "Hide repositories" : "Repositories"}
                      <span className="integration-count">
                        {i.repositories}
                      </span>
                    </button>
                    <div className="github-hud-actions-right">
                      {i.manage_url && (
                        <a
                          className="button"
                          href={i.manage_url}
                          target="_blank"
                          rel="noopener"
                        >
                          Configure on GitHub
                          <Icon name="arrow" />
                        </a>
                      )}
                      {data.can_manage && i.status !== "disconnected" && (
                        <>
                          <button
                            disabled={isRefreshing}
                            onClick={() => {
                              setRefreshingId(i.id);
                              request(`${base}/${i.id}/refresh`, {})
                                .then(() => {
                                  client.invalidateQueries(
                                    queries.integration(id, i.id),
                                  );
                                  client.invalidateQueries(
                                    queries.workspaces(),
                                  );
                                  ui.notify("Integration refreshed");
                                })
                                .catch((error) => ui.notify(String(error)))
                                .finally(() => setRefreshingId(null));
                            }}
                          >
                            <Icon name="restore" />
                            {isRefreshing ? "Refreshing…" : "Refresh"}
                          </button>
                          <button
                            className="danger"
                            onClick={() =>
                              ui.dialog({
                                title: `Disconnect ${i.account_login}`,
                                description:
                                  i.projects > 0
                                    ? `${i.projects} project${i.projects === 1 ? "" : "s"} will stop deploying from GitHub until another integration is selected. The App stays installed on GitHub.`
                                    : "The App stays installed on GitHub; uninstall it there if it is no longer needed.",
                                submit: "Disconnect",
                                onSubmit: async () => {
                                  await remove(`${base}/${i.id}`);
                                  client.invalidateQueries(
                                    queries.workspaces(),
                                  );
                                  ui.notify("Integration disconnected");
                                },
                              })
                            }
                          >
                            Disconnect
                          </button>
                        </>
                      )}
                    </div>
                  </div>

                  {isOpen && (
                    <IntegrationRepositories
                      workspaceId={id}
                      integrationId={i.id}
                    />
                  )}
                </article>
              );
            })}
          </div>
        </div>
      )}
    </>
  );
}
