import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { text } from "../../lib/project";
import { request } from "../../services/api";
import { queries } from "../../services/queries";
import { PanelHeading } from "./AccountView";

export function GitHubPanel() {
  const connection = useQuery(queries.github());
  const client = useQueryClient();
  const app = connection.data;
  return (
    <section className="panel account-panel">
      <PanelHeading
        title="GitHub connection"
        description="Authorize repositories through a GitHub App. Projects that you connect use your installation, including for automatic deployments."
      />
      <ErrorMessage error={connection.error} />
      {connection.isPending && <p className="small">Loading connection…</p>}
      {app?.connected ? (
        <AsyncForm
          className="account-form"
          onSubmit={async () => {
            await request("me/github", undefined, "DELETE");
            await Promise.all([
              client.invalidateQueries(queries.github()),
              client.invalidateQueries(queries.githubRepos()),
            ]);
          }}
        >
          <p className="small">
            Connected as GitHub App <strong>{app.slug}</strong>.
          </p>
          <p className="small">
            <a href={app.install_url}>Install on GitHub</a> to choose an account
            or organization and grant access to all or selected repositories.
          </p>
          <p className="small">
            Disconnecting prevents new clones using this App. It does not
            uninstall the App on GitHub; you can{" "}
            <a href={app.manage_url}>manage it on GitHub</a>.
          </p>
          <button type="submit">Disconnect GitHub</button>
        </AsyncForm>
      ) : (
        app && (
          <AsyncForm
            className="account-form"
            onSubmit={async (form) => {
              const { url } = await request<{ url: string }>(
                "me/github/connect",
                { organization: text(form, "organization") },
              );
              window.location.assign(url);
            }}
          >
            <Field
              label="App owner organization (optional)"
              name="organization"
              autoComplete="off"
            />
            <button type="submit">Connect GitHub</button>
          </AsyncForm>
        )
      )}
    </section>
  );
}
