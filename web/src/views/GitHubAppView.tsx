import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { GitHubAppSettings } from "../services/types";
import { text } from "../lib/project";
import { AsyncForm, ErrorMessage, Field, Loading } from "../components/ui";
import "./WorkspaceIntegrationsView.css";

export function GitHubAppView() {
  const ui = useUI(),
    client = useQueryClient();
  const app = useQuery(queries.githubApp());
  const test = useMutation({
    mutationFn: () =>
      request<{ ok: boolean; installations: number; slug: string }>(
        "system/github-app/test",
        {},
      ),
  });
  if (!app.data)
    return app.isError ? <ErrorMessage error={app.error} /> : <Loading />;
  const v = app.data;
  return (
    <div className="settings-grid">
      <section className="panel panel-pad" aria-label="GitHub App registration">
        <h2>
          {v.configured ? `GitHub App ${v.slug}` : "Register a GitHub App"}
        </h2>
        <p className="small muted">
          One App serves this Startship instance. Workspaces connect its
          installations from their Integrations page.
          {v.configured &&
            ` ${v.integrations} workspace integration${v.integrations === 1 ? "" : "s"} use it.`}
        </p>
        <AsyncForm
          key={v.updated_at || 0}
          onSubmit={async (form) => {
            const optional = (name: string) =>
              text(form, name) ? { [name]: text(form, name) } : {};
            const saved = await request<GitHubAppSettings>(
              "system/github-app",
              {
                app_id: Number(text(form, "app_id")),
                slug: text(form, "slug"),
                client_id: text(form, "client_id"),
                ...optional("client_secret"),
                ...optional("private_key"),
                ...optional("webhook_secret"),
              },
              "PUT",
            );
            client.setQueryData(queries.githubApp().queryKey, saved);
            ui.notify("GitHub App saved");
          }}
        >
          <Field
            label="App ID"
            name="app_id"
            inputMode="numeric"
            defaultValue={v.app_id || ""}
            disabled={v.configured && v.integrations > 0}
            required
          />
          {v.configured && v.integrations > 0 && (
            <input type="hidden" name="app_id" value={v.app_id} />
          )}
          <Field label="App slug" name="slug" defaultValue={v.slug} required />
          <Field
            label="Client ID"
            name="client_id"
            defaultValue={v.client_id}
            required
          />
          <Field
            label={
              v.has_client_secret
                ? "Client secret (leave blank to keep current)"
                : "Client secret"
            }
            name="client_secret"
            type="password"
            autoComplete="off"
            required={!v.has_client_secret}
          />
          <label>
            {v.configured
              ? "Private key (leave blank to keep current)"
              : "Private key (PEM)"}
            <textarea
              name="private_key"
              rows={4}
              spellCheck={false}
              required={!v.configured}
              placeholder="-----BEGIN RSA PRIVATE KEY-----"
            />
          </label>
          <Field
            label={
              v.configured
                ? "Webhook secret (leave blank to keep current)"
                : "Webhook secret"
            }
            name="webhook_secret"
            type="password"
            autoComplete="off"
            required={!v.configured}
          />
          <div className="actions">
            <button type="submit" className="primary">
              {v.configured ? "Save changes" : "Register App"}
            </button>
            {v.configured && (
              <button
                type="button"
                disabled={test.isPending}
                onClick={() => test.mutate()}
              >
                {test.isPending ? "Testing…" : "Test connection"}
              </button>
            )}
          </div>
        </AsyncForm>
        <ErrorMessage error={test.error} />
        {test.data && (
          <p className="note" role="status">
            Authenticated as {test.data.slug}; {test.data.installations}{" "}
            installation{test.data.installations === 1 ? "" : "s"} visible.
          </p>
        )}
      </section>
      <section
        className="panel panel-pad github-app-checklist"
        aria-label="GitHub App settings checklist"
      >
        <h2>Set up on GitHub</h2>
        <dl className="kv">
          <dt>Webhook URL</dt>
          <dd>
            <code>{v.webhook_url}</code>
          </dd>
          <dt>Setup and callback URL</dt>
          <dd>
            <code>{v.callback_url}</code>
          </dd>
        </dl>
        <div>
          <strong>Repository permissions</strong>
          <ul>
            {v.permissions.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </div>
        <div>
          <strong>Subscribe to events</strong>
          <ul>
            {v.events.map((e) => (
              <li key={e}>{e}</li>
            ))}
          </ul>
        </div>
        <p className="small muted">
          Enable “Request user authorization (OAuth) during installation” so
          Startship can verify who installs the App.
        </p>
        {v.settings_url && (
          <a href={v.settings_url} target="_blank" rel="noopener">
            Open App settings on GitHub
          </a>
        )}
      </section>
    </div>
  );
}
