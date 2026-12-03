import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Icon } from "../../components/Icon";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { text } from "../../lib/project";
import { request } from "../../services/api";
import { queries } from "../../services/queries";

export function GitHubPanel() {
  const connection = useQuery(queries.github());
  const client = useQueryClient();
  const app = connection.data;
  return (
    <section
      className="panel account-panel connection-card"
      aria-labelledby="github-connection"
    >
      <header className="connection-heading">
        <span className="connection-mark">
          <Icon name="github" />
        </span>
        <div>
          <div className="connection-title">
            <h2 id="github-connection">GitHub</h2>
            {app && (
              <span
                className={
                  app.connected
                    ? "connection-status is-connected"
                    : "connection-status"
                }
              >
                {app.connected && <Icon name="check" />}
                {app.connected ? "Connected" : "Not connected"}
              </span>
            )}
          </div>
          <p>Deploy from personal and organization repositories.</p>
        </div>
      </header>
      <ErrorMessage error={connection.error} />
      {connection.isPending && (
        <p className="connection-empty">Loading GitHub connection…</p>
      )}
      {app?.connected ? (
        <>
          <div className="connection-accounts">
            <div className="connection-accounts-heading">
              <h3>Installed accounts</h3>
              <a href={app.manage_url}>
                Manage App <Icon name="arrow" />
              </a>
            </div>
            {app.accounts?.length ? (
              <ul>
                {app.accounts.map((account) => (
                  <li key={account}>
                    <Icon name="github" /> {account}
                  </li>
                ))}
              </ul>
            ) : (
              <p>
                No installations yet. Install the App to authorize repositories.
              </p>
            )}
          </div>
          <AsyncForm
            className="connection-actions"
            onSubmit={async () => {
              await request("me/github", undefined, "DELETE");
              await Promise.all([
                client.invalidateQueries(queries.github()),
                client.invalidateQueries(queries.githubRepos()),
              ]);
            }}
          >
            <a className="button primary" href={app.install_url}>
              Install on GitHub <Icon name="arrow" />
            </a>
            <button type="submit" title="Disables new clones that use this App">
              Disconnect GitHub
            </button>
          </AsyncForm>
        </>
      ) : (
        app && (
          <AsyncForm
            className="connection-actions"
            onSubmit={async (form) => {
              const { url } = await request<{ url: string }>(
                "me/github/connect",
                { organization: text(form, "organization") },
              );
              window.location.assign(url);
            }}
          >
            <details>
              <summary>Register the App with an organization</summary>
              <Field
                label="Organization login"
                name="organization"
                autoComplete="off"
              />
            </details>
            <button type="submit" className="primary">
              Connect GitHub <Icon name="arrow" />
            </button>
          </AsyncForm>
        )
      )}
    </section>
  );
}
