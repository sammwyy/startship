import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import { Icon } from "../components/Icon";
import { ServicePicker } from "../components/ServiceUI";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type {
  GitHubAppSettings,
  GitHubWebhookDiagnostics,
} from "../services/types";
import { text } from "../lib/project";
import { AsyncForm, ErrorMessage, Field, Loading } from "../components/ui";
import { useGitHubManifest } from "./useGitHubManifest";
import "./WorkspaceIntegrationsView.css";

const diagnosticLabels: Record<GitHubWebhookDiagnostics["status"], string> = {
  mismatch: "URL mismatch",
  delivery_failed: "Delivery failed",
  no_deliveries: "No deliveries",
  ok: "Matched",
};

function WebhookDiagnostics({ result }: { result: GitHubWebhookDiagnostics }) {
  const delivery = result.latest_delivery;
  return (
    <section
      className="github-webhook-diagnostics"
      aria-label="Webhook delivery check"
      aria-live="polite"
    >
      <header>
        <h3>Webhook delivery check</h3>
        <span className="integration-pill" data-status={result.status}>
          {result.status === "mismatch" && result.url_matches
            ? "Content type mismatch"
            : diagnosticLabels[result.status]}
        </span>
      </header>
      <p className="small muted">{result.summary}</p>
      <dl className="github-webhook-urls">
        <div>
          <dt>Expected by Startship</dt>
          <dd>
            <code>{result.expected_url || "Not set"}</code>
          </dd>
        </div>
        <div>
          <dt>Configured on GitHub</dt>
          <dd>
            <code>{result.github_url || "Not set"}</code>
          </dd>
          {result.content_type !== "json" && (
            <dd className="small muted">
              Content type: {result.content_type || "Not set"} (expected JSON)
            </dd>
          )}
        </div>
      </dl>
      <h4>Latest GitHub delivery</h4>
      {delivery ? (
        <dl className="github-webhook-delivery">
          <div>
            <dt>Result</dt>
            <dd>
              {delivery.status_code
                ? `HTTP ${delivery.status_code}`
                : "No HTTP response"}
              {delivery.status && ` · ${delivery.status}`}
            </dd>
          </div>
          <div>
            <dt>Event</dt>
            <dd>
              {delivery.event || "Unknown"}
              {delivery.action && ` · ${delivery.action}`}
            </dd>
          </div>
          <div>
            <dt>Attempted at</dt>
            <dd>
              {delivery.delivered_at ? (
                <time dateTime={delivery.delivered_at}>
                  {new Date(delivery.delivered_at).toLocaleString()}
                </time>
              ) : (
                "Not reported"
              )}
            </dd>
          </div>
          <div>
            <dt>Duration</dt>
            <dd>{delivery.duration} s</dd>
          </div>
          <div>
            <dt>Redelivery</dt>
            <dd>{delivery.redelivery ? "Yes" : "No"}</dd>
          </div>
        </dl>
      ) : (
        <p className="small muted">No delivery history reported by GitHub.</p>
      )}
      <div className="github-webhook-guidance">
        <h4>Next steps</h4>
        <p className="small">{result.guidance}</p>
      </div>
    </section>
  );
}

export function GitHubAppView() {
  const ui = useUI(),
    client = useQueryClient();
  const app = useQuery(queries.githubApp());
  const workspaces = useQuery({
    ...queries.workspaces(),
    enabled: app.data?.configured === false,
  });
  const [params] = useSearchParams();
  const [workspace, setWorkspace] = useState(params.get("workspace") || "");
  const [organization, setOrganization] = useState("");
  const manifest = useGitHubManifest();
  const test = useMutation({
    mutationFn: () =>
      request<{ ok: boolean; installations: number; slug: string }>(
        "system/github-app/test",
        {},
      ),
  });
  const diagnostics = useMutation({
    mutationFn: () =>
      request<GitHubWebhookDiagnostics>(
        "system/github-app/webhook-diagnostics",
      ),
  });
  const sync = useMutation({
    mutationFn: () =>
      request<{ ok: boolean; webhook_url: string }>(
        "system/github-app/sync-webhook",
        {},
        "POST",
      ),
    onSuccess: () => diagnostics.reset(),
  });
  if (!app.data)
    return app.isError ? <ErrorMessage error={app.error} /> : <Loading />;
  const v = app.data;
  return (
    <section className="panel panel-pad" aria-label="GitHub App registration">
      <h2>{v.configured ? `GitHub App ${v.slug}` : "Register a GitHub App"}</h2>
      <p className="small muted">
        One App serves this Startship instance. Workspaces connect its
        installations from their Integrations page.
        {v.configured &&
          ` ${v.integrations} workspace integration${v.integrations === 1 ? "" : "s"} use it.`}
      </p>
      <ErrorMessage error={params.get("error")} />
      {params.has("created") && (
        <p className="note" role="status">
          GitHub App created. Open a workspace’s Integrations page to connect
          it.
        </p>
      )}
      {!v.configured ? (
        <div className="github-app-setup">
          <p className="small muted">
            Startship configures the webhook and permissions and saves the
            credentials automatically.
          </p>
          {!v.public_webhook && (
            <p className="note">
              Without a <Link to="/system/network">public webhook URL</Link>,
              GitHub must be able to reach the dashboard address for deliveries.
            </p>
          )}
          <div className="settings-grid">
            <ServicePicker
              label="Connect to workspace (optional)"
              value={workspace}
              options={[
                { value: "", label: "Create App without connecting" },
                ...(workspaces.data ?? []).map((ws) => ({
                  value: ws.id,
                  label: ws.name,
                })),
              ]}
              onChange={setWorkspace}
            />
            <Field
              label="GitHub organization (optional)"
              value={organization}
              onChange={(event) => setOrganization(event.target.value)}
              placeholder="Leave blank to create under your account"
              autoComplete="off"
            />
          </div>
          <div className="actions">
            <button
              className="primary"
              disabled={manifest.isPending}
              onClick={() =>
                manifest.mutate({
                  workspace_id: workspace,
                  organization,
                })
              }
            >
              <Icon name="github" />
              {manifest.isPending ? "Opening GitHub…" : "Create GitHub App"}
            </button>
          </div>
          <ErrorMessage error={manifest.error} />
        </div>
      ) : (
        <>
          <Field label="Webhook URL" value={v.webhook_url} readOnly />
          <div className="app-actions">
            <button disabled={test.isPending} onClick={() => test.mutate()}>
              {test.isPending ? "Testing…" : "Test connection"}
            </button>
            <button disabled={sync.isPending} onClick={() => sync.mutate()}>
              {sync.isPending ? "Syncing…" : "Sync webhook URL"}
            </button>
            <button
              disabled={diagnostics.isPending || sync.isPending}
              onClick={() => diagnostics.mutate()}
            >
              {diagnostics.isPending ? "Checking…" : "Check webhook delivery"}
            </button>
            {workspace && (
              <Link
                className="button"
                to={`/workspace/${encodeURIComponent(workspace)}/integrations`}
              >
                Back to workspace Integrations
              </Link>
            )}
            {v.settings_url && (
              <a
                className="button"
                href={v.settings_url}
                target="_blank"
                rel="noopener"
              >
                Open App settings on GitHub
              </a>
            )}
          </div>
          <ErrorMessage error={sync.error} />
          {sync.data && (
            <p className="note" role="status">
              GitHub App webhook synced to <code>{sync.data.webhook_url}</code>.
            </p>
          )}
          <ErrorMessage error={diagnostics.error} />
          {diagnostics.data && <WebhookDiagnostics result={diagnostics.data} />}
        </>
      )}
      <ErrorMessage error={test.error} />
      {test.data && (
        <p className="note" role="status">
          Authenticated as {test.data.slug}; {test.data.installations}{" "}
          installation{test.data.installations === 1 ? "" : "s"} visible.
        </p>
      )}
      <details className="github-app-manual">
        <summary>
          {v.configured
            ? "Edit credentials manually"
            : "Enter credentials manually"}
        </summary>
        <div className="settings-grid">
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
              diagnostics.reset();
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
            <Field
              label="App slug"
              name="slug"
              defaultValue={v.slug}
              required
            />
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
            </div>
          </AsyncForm>
          <section
            className="github-app-checklist"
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
              <strong>GitHub App permissions</strong>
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
          </section>
        </div>
      </details>
    </section>
  );
}
