import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ServicePicker } from "../../components/ServiceUI";
import { AsyncForm, ErrorMessage, Field, Loading } from "../../components/ui";
import { text } from "../../lib/project";
import { useLiveFeed } from "../../providers/LiveProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type {
  GitHubIntegrations,
  GitHubRepository,
} from "../../services/types";
import "../../components/services.css";

interface GitOpsConfig {
  enabled: boolean;
  mode: string;
  repository_url: string;
  integration_id: string;
  repository_id: number;
  branch: string;
  path: string;
  interval_seconds: number;
}

interface GitOpsSnapshot {
  config: GitOpsConfig;
  status: {
    result?: string;
    last_commit?: string;
    last_run?: string;
    last_success?: string;
    error?: string;
    drift: {
      create: number;
      update: number;
      delete: number;
      conflicts: number;
    };
  };
}

const results: Record<string, string> = {
  applied: "Changes applied",
  blocked: "Needs attention",
  drift: "Drift detected",
  error: "Check failed",
  in_sync: "In sync",
};

function GitOpsForm({
  id,
  config,
  github,
}: {
  id: string;
  config: GitOpsConfig;
  github: boolean;
}) {
  const ui = useUI();
  const [source, setSource] = useState(
    config.integration_id ? "github" : "url",
  );
  const [integration, setIntegration] = useState(config.integration_id);
  const [repository, setRepository] = useState(config.repository_id || 0);
  const [mode, setMode] = useState(config.mode);
  const useGitHub = source === "github";
  const base = `workspaces/${id}/integrations`;
  const integrations = useQuery({
    enabled: github && useGitHub,
    queryKey: ["gitops-integrations", id],
    queryFn: ({ signal }) =>
      request<GitHubIntegrations>(base, undefined, "GET", signal),
  });
  const repos = useQuery({
    enabled: github && useGitHub && !!integration,
    queryKey: ["gitops-repositories", id, integration],
    queryFn: ({ signal }) =>
      request<{ repositories: GitHubRepository[] }>(
        `${base}/${encodeURIComponent(integration)}`,
        undefined,
        "GET",
        signal,
      ),
  });
  return (
    <AsyncForm
      className="panel panel-pad workspace-settings status-settings"
      onSubmit={async (form) => {
        const { enabled: _, ...previous } = config;
        const next = {
          ...previous,
          mode,
          branch: text(form, "branch"),
          path: text(form, "path"),
          interval_seconds: Number(form.get("interval")),
          repository_url: useGitHub ? "" : text(form, "repository"),
          integration_id: useGitHub ? integration : "",
          repository_id: useGitHub ? repository : 0,
        };
        const enabled = form.has("enabled");
        const toggling = JSON.stringify(previous) === JSON.stringify(next);
        await request(
          `workspaces/${id}/gitops`,
          toggling ? { enabled } : { ...next, enabled },
          toggling ? "PATCH" : "PUT",
        );
        ui.notify("GitOps settings saved");
      }}
    >
      <div>
        <h2>Repository reconciliation</h2>
        <p>
          Compare a StackBlueprint in Git with this workspace. GitOps does not
          deploy projects, start services, or remove resources omitted from the
          file.
        </p>
      </div>
      <label className="status-option">
        <input type="checkbox" name="enabled" defaultChecked={config.enabled} />
        Enable GitOps
      </label>
      {(github || useGitHub) && (
        <div>
          <ServicePicker
            label="Repository source"
            value={source}
            options={[
              { value: "url", label: "Git URL" },
              { value: "github", label: "GitHub App" },
            ]}
            onChange={setSource}
          />
        </div>
      )}
      {useGitHub ? (
        <div className="status-settings-fields">
          <ServicePicker
            label="GitHub connection"
            value={integration}
            options={(integrations.data?.integrations || [])
              .filter((item) => item.status === "active")
              .map((item) => ({ value: item.id, label: item.account_login }))}
            onChange={(value) => {
              setIntegration(value);
              setRepository(0);
            }}
            disabled={!github}
          />
          <ServicePicker
            label="GitHub repository"
            value={repository ? String(repository) : ""}
            options={(repos.data?.repositories || [])
              .filter((repo) => repo.available)
              .map((repo) => ({
                value: String(repo.repository_id),
                label: repo.full_name,
              }))}
            onChange={(value) => setRepository(Number(value))}
            disabled={!github || !integration}
          />
          <ErrorMessage error={integrations.error || repos.error} />
        </div>
      ) : (
        <Field
          label="Repository URL"
          name="repository"
          type="url"
          defaultValue={config.repository_url}
          placeholder="https://github.com/owner/repository.git"
          required
        />
      )}
      <div className="status-settings-fields">
        <Field
          label="Branch"
          name="branch"
          defaultValue={config.branch}
          required
        />
        <Field
          label="Manifest path"
          name="path"
          defaultValue={config.path}
          required
        />
        <Field
          type="number"
          name="interval"
          label="Interval in seconds"
          min={60}
          max={86400}
          defaultValue={config.interval_seconds}
          required
        />
        <ServicePicker
          label="Reconciliation mode"
          value={mode}
          options={[
            { value: "detect", label: "Detect drift only" },
            { value: "apply", label: "Apply changes automatically" },
          ]}
          onChange={setMode}
        />
      </div>
      <div>
        <button className="primary">Save GitOps settings</button>
      </div>
    </AsyncForm>
  );
}

export function GitOpsSettings({
  id,
  github,
}: {
  id: string;
  github: boolean;
}) {
  const ui = useUI();
  const feed = useLiveFeed<GitOpsSnapshot>({
    topic: "gitops",
    workspace_id: id,
  });
  if (feed.error) return <ErrorMessage error={feed.error} />;
  if (!feed.data) return <Loading />;
  const { config, status } = feed.data;
  return (
    <div className="settings-stack">
      <GitOpsForm
        key={JSON.stringify(config)}
        id={id}
        config={config}
        github={github}
      />
      <AsyncForm
        className="panel panel-pad workspace-settings"
        disabled={!config.enabled}
        onSubmit={async () => {
          await request(`workspaces/${id}/gitops/sync`, {});
          ui.notify("GitOps check queued");
        }}
      >
        <h2>Last reconciliation</h2>
        <p>{status.result ? results[status.result] : "No checks yet"}</p>
        {status.last_run && (
          <p>Last checked: {new Date(status.last_run).toLocaleString()}</p>
        )}
        {status.last_success && (
          <p>Last success: {new Date(status.last_success).toLocaleString()}</p>
        )}
        {status.last_commit && (
          <p>
            Commit: <code>{status.last_commit.slice(0, 12)}</code>
          </p>
        )}
        {status.last_run && (
          <p>
            Last comparison: {status.drift.create} to create,{" "}
            {status.drift.update} to update, {status.drift.delete} to delete,{" "}
            {status.drift.conflicts} conflicts.
          </p>
        )}
        <ErrorMessage error={status.error} />
        <div>
          <button>Sync now</button>
        </div>
      </AsyncForm>
    </div>
  );
}
