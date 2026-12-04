import { useQuery } from "@tanstack/react-query";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useLiveFeed } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { remove, request } from "../services/api";
import { queries } from "../services/queries";
import type { GitHubIntegration, GitHubIntegrations } from "../services/types";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";
import { Empty, ErrorMessage, Loading } from "../components/ui";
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

export function WorkspaceIntegrationsView() {
  const id = useParams().workspaceId!,
    ui = useUI(),
    { user } = useSession(),
    [params] = useSearchParams();
  const fallback = useQuery(queries.integrations(id));
  const live = useLiveFeed<GitHubIntegrations>({
    topic: "integrations",
    workspace_id: id,
  });
  const data = live.data ?? fallback.data;
  const manifest = useGitHubManifest();
  const base = `workspaces/${id}/integrations`;
  const connect = async () => {
    const attempt = await request<{ url: string }>(
      `${base}/github/connect`,
      {},
    );
    window.location.assign(attempt.url);
  };
  return (
    <>
      <Heading
        kicker="Workspace"
        title="Integrations"
        subtitle="GitHub installations that belong to this workspace. Projects deploy through them, so they keep working when members leave."
        actions={
          data?.can_manage && data.configured ? (
            <button
              className="primary"
              onClick={() =>
                connect().catch((error) => ui.notify(String(error)))
              }
            >
              <Icon name="github" />
              Connect GitHub
            </button>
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
        <Empty title="GitHub App not registered">
          {user?.platform_admin ? (
            <span>
              Create the App on GitHub, then choose which repositories this
              workspace can access. For organization-owned Apps or manual
              registration, use{" "}
              <Link
                className="github-app-settings-link"
                to={`/system/github?workspace=${encodeURIComponent(id)}`}
              >
                System settings
              </Link>
              .
            </span>
          ) : (
            "A Platform Admin must register the instance GitHub App first."
          )}
        </Empty>
      ) : data.integrations.length === 0 ? (
        <Empty title="No GitHub integrations">
          {data.can_manage
            ? "Connect a GitHub account or organization to deploy its repositories."
            : "Ask a workspace administrator to connect GitHub."}
        </Empty>
      ) : (
        <div className="panel table-panel">
          <table className="integration-table">
            <thead>
              <tr>
                <th>GitHub account</th>
                <th>Status</th>
                <th>Repositories</th>
                <th>Projects</th>
                <th>Last validated</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {data.integrations.map((i) => (
                <tr key={i.id}>
                  <td>
                    <span className="integration-account">
                      <Icon name="github" />
                      <span>
                        <strong>{i.account_login}</strong>
                        <small>
                          {i.account_type} · connected by {i.connected_actor}
                        </small>
                      </span>
                    </span>
                  </td>
                  <td>
                    <span className="integration-status" data-status={i.status}>
                      {statusLabels[i.status]}
                    </span>
                    {i.remediation && (
                      <small className="integration-remediation">
                        {i.remediation}
                      </small>
                    )}
                  </td>
                  <td>
                    {i.repository_selection === "all"
                      ? `All (${i.repositories})`
                      : i.repositories}
                    {i.unavailable_repositories > 0 && (
                      <small className="integration-remediation">
                        {i.unavailable_repositories} no longer accessible
                      </small>
                    )}
                  </td>
                  <td>{i.projects}</td>
                  <td>{when(i.verified_at)}</td>
                  <td className="row-actions">
                    {i.manage_url && (
                      <a href={i.manage_url} target="_blank" rel="noopener">
                        Configure on GitHub
                      </a>
                    )}
                    {data.can_manage && i.status !== "disconnected" && (
                      <>
                        <button
                          onClick={() =>
                            request(`${base}/${i.id}/refresh`, {})
                              .then(() => ui.notify("Integration refreshed"))
                              .catch((error) => ui.notify(String(error)))
                          }
                        >
                          <Icon name="restore" />
                          Refresh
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
                                ui.notify("Integration disconnected");
                              },
                            })
                          }
                        >
                          Disconnect
                        </button>
                      </>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
