import { useState } from "react";
import {
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useLiveSubscription } from "../../providers/LiveProvider";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { queries } from "../../services/queries";
import type {
  ProjectGitHubPushStatus,
  ProjectSourceInfo,
} from "../../services/types";
import { sourceRequest, text } from "../../lib/project";
import { SourceFields } from "../../components/SourceFields";
import { ProjectHeading } from "../../components/ProjectHeading";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";

type ExternalConfig = {
  file: string;
  platform: string;
  fields: { name: string; target: string; source: string; value: unknown }[];
  warnings: string[];
};

type ExternalRoot = { root_dir: string; configs: ExternalConfig[] };

const fieldStatus: Record<string, string> = {
  external: "Applied",
  manual: "Dashboard override",
  "startship.yaml": "startship.yaml override",
  "other external config": "Another config takes precedence",
  unsupported: "Not applied",
  compose: "Not applied to Docker Compose",
};

function ExternalConfigPreview({ projectId }: { projectId: string }) {
  const [preview, setPreview] = useState<ExternalRoot[]>();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>();

  async function inspect() {
    setPending(true);
    setError(undefined);
    try {
      setPreview(
        await request<ExternalRoot[]>(
          `projects/${projectId}/source/external-config`,
        ),
      );
    } catch (e) {
      setPreview(undefined);
      setError(e);
    } finally {
      setPending(false);
    }
  }

  return (
    <section className="source-settings-webhook source-external-config">
      <h3>External configuration</h3>
      <p className="small muted">
        Preview the files Startship reads from your production source. Settings
        in <code>startship.yaml</code> take priority over dashboard overrides,
        then external files and auto-detection.
      </p>
      <button type="button" onClick={inspect} disabled={pending}>
        {pending
          ? "Checking source…"
          : preview
            ? "Refresh preview"
            : "Check source"}
      </button>
      <ErrorMessage error={error} />
      <div aria-live="polite">
        {preview?.length === 0 && (
          <p className="small muted">No external configuration files found.</p>
        )}
        {preview?.map(({ root_dir, configs }) =>
          configs.map((config) => (
            <article
              key={`${root_dir}:${config.file}`}
              className="source-config-file"
            >
              <h4>
                {config.platform}{" "}
                <code>
                  {root_dir === "."
                    ? config.file
                    : `${root_dir}/${config.file}`}
                </code>
              </h4>
              {config.fields.length ? (
                <dl className="source-config-fields">
                  {config.fields.map((field) => (
                    <div key={field.target}>
                      <dt>
                        <code>{field.name}</code>
                        <code className="small muted">{field.target}</code>
                      </dt>
                      <dd>
                        <span className="small muted">
                          {fieldStatus[field.source] || "Not applied"}
                        </span>
                        {field.value !== null && (
                          <code>
                            {typeof field.value === "string"
                              ? field.value || '""'
                              : JSON.stringify(field.value)}
                          </code>
                        )}
                      </dd>
                    </div>
                  ))}
                </dl>
              ) : (
                <p className="small muted">
                  No supported settings found in this file.
                </p>
              )}
              {!!config.warnings.length && (
                <>
                  <h5>Warnings</h5>
                  <ul className="small muted">
                    {config.warnings.map((warning, i) => (
                      <li key={i}>{warning}</li>
                    ))}
                  </ul>
                </>
              )}
            </article>
          )),
        )}
      </div>
    </section>
  );
}

function formatPushTime(unixSeconds: number) {
  return new Date(unixSeconds * 1000).toLocaleString();
}

function pushBadge(status: ProjectGitHubPushStatus): {
  label: string;
  tone: "ok" | "warn" | "bad" | "neutral";
} {
  if (status.evidence === "pending_delivery") {
    return { label: "Pending", tone: "neutral" };
  }
  if (status.evidence === "failed_delivery") {
    return { label: "Failed", tone: "bad" };
  }
  if (status.evidence === "recorded" && status.latest) {
    switch (status.latest.outcome) {
      case "queued":
        return { label: "Queued", tone: "ok" };
      case "skipped":
        return { label: "Skipped", tone: "warn" };
      case "failed":
        return { label: "Failed", tone: "bad" };
      default:
        return { label: "Deleted", tone: "neutral" };
    }
  }
  if (status.missing_reason === "source_unavailable") {
    return { label: "Unavailable", tone: "warn" };
  }
  return { label: "No evidence", tone: "neutral" };
}

function LatestGitHubPush({
  projectId,
  sourceInfo,
}: {
  projectId: string;
  sourceInfo: UseQueryResult<ProjectSourceInfo>;
}) {
  const status = sourceInfo.data?.push_status;

  if (sourceInfo.isPending && !status) {
    return (
      <div className="source-push-status" aria-live="polite">
        <p className="small muted">Checking latest GitHub push…</p>
      </div>
    );
  }
  if (sourceInfo.isError && !status) {
    return (
      <div className="source-push-status" aria-live="polite">
        <ErrorMessage error={sourceInfo.error} />
      </div>
    );
  }
  if (!status) return null;

  const badge = pushBadge(status);
  const latest = status.latest;
  const pending = status.pending_delivery;

  let headline = "No signed push recorded yet";
  let detail = status.missing_detail;

  if (status.evidence === "pending_delivery") {
    headline = "Push arrived; queued for processing";
    detail =
      "A signed GitHub App push arrived and is waiting for Startship to evaluate deployment rules.";
  } else if (status.evidence === "failed_delivery") {
    headline = "Push delivery failed";
    detail = pending?.attempts
      ? `A signed GitHub App push arrived, but Startship could not process it after ${pending.attempts} ${pending.attempts === 1 ? "attempt" : "attempts"}.`
      : "A signed GitHub App push arrived, but Startship could not process it.";
  } else if (status.evidence === "recorded" && latest) {
    headline = latest.summary;
    detail = latest.detail;
  } else if (status.missing_reason === "source_unavailable") {
    headline = "GitHub source unavailable";
  } else if (status.missing_reason === "source_unconfigured") {
    headline = "No repository connected";
  }

  return (
    <div className="source-push-status" aria-live="polite">
      <div className="source-push-header">
        <span className="source-push-kicker">Latest GitHub push</span>
        <span className={`source-push-badge source-push-badge-${badge.tone}`}>
          {badge.label}
        </span>
      </div>
      <p className="source-push-summary">{headline}</p>
      {detail && <p className="small muted source-push-detail">{detail}</p>}
      {status.evidence === "recorded" && latest && (
        <div className="source-push-meta small muted">
          {(latest.branch || latest.ref) && (
            <code>{latest.branch || latest.ref}</code>
          )}
          {latest.commit_sha && <code>{latest.commit_sha.slice(0, 7)}</code>}
          <span>
            {latest.source === "github_app" ? "GitHub App" : "Webhook"}
          </span>
          <time>{formatPushTime(latest.received_at)}</time>
          {latest.deployment_id && (
            <Link to={`/project/${projectId}/deployments`}>
              View deployments
            </Link>
          )}
        </div>
      )}
      {(status.evidence === "pending_delivery" ||
        status.evidence === "failed_delivery") &&
        pending && (
          <div className="source-push-meta small muted">
            <span>GitHub App</span>
            <time>{formatPushTime(pending.received_at)}</time>
            {latest && <span>Previous: {latest.summary}</span>}
          </div>
        )}
    </div>
  );
}

function GitHubWebhookSettings() {
  const { project, refresh } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const canEditAutoDeploy = can("environments.manage", project);
  const filters = project.webhook_filters;
  const currentFilters = {
    branches: filters?.branches ?? [],
    include_paths: filters?.include_paths ?? [],
    exclude_paths: filters?.exclude_paths ?? [],
    skip_markers: filters?.skip_markers ?? ["[skip ci]", "[ci skip]"],
  };

  return (
    <AsyncForm
      key={project.id}
      disabled={!can("project.settings", project)}
      onSubmit={async (form) => {
        const lines = (name: string) =>
          text(form, name)
            .split("\n")
            .map((line) => line.trim())
            .filter(Boolean);
        const updatedFilters = {
          branches: lines("webhook_branches"),
          include_paths: lines("webhook_include"),
          exclude_paths: lines("webhook_exclude"),
          skip_markers: lines("webhook_markers"),
        };
        await request(
          `projects/${project.id}`,
          {
            ...(canEditAutoDeploy
              ? { auto_deploy: form.has("auto_deploy") }
              : {}),
            ...(JSON.stringify(updatedFilters) !==
            JSON.stringify(currentFilters)
              ? { webhook_filters: updatedFilters }
              : {}),
          },
          "PATCH",
        );
        await refresh();
        ui.notify("Automatic deployment settings saved");
      }}
    >
      <label className="inline-check">
        <input
          type="checkbox"
          name="auto_deploy"
          defaultChecked={project.auto_deploy}
          disabled={!canEditAutoDeploy}
        />
        Auto-deploy on push
      </label>
      <div className="webhook-filters">
        <div>
          <h4>Webhook deploy filters</h4>
          <p className="small muted">
            One pattern per line. Use <code>*</code> within a path segment and
            <code> ** </code> for any depth. At least one changed file must
            match an include pattern (if set) without matching an exclude
            pattern. Production still deploys only the shared branch.
          </p>
        </div>
        <div className="split">
          <label>
            Branches
            <textarea
              name="webhook_branches"
              rows={2}
              placeholder="main&#10;feature/**"
              defaultValue={currentFilters.branches.join("\n")}
            />
          </label>
          <label>
            Skip markers
            <textarea
              name="webhook_markers"
              rows={2}
              defaultValue={currentFilters.skip_markers.join("\n")}
            />
          </label>
        </div>
        <div className="split">
          <label>
            Include paths
            <textarea
              name="webhook_include"
              rows={2}
              placeholder="src/**"
              defaultValue={currentFilters.include_paths.join("\n")}
            />
          </label>
          <label>
            Exclude paths
            <textarea
              name="webhook_exclude"
              rows={2}
              placeholder="docs/**"
              defaultValue={currentFilters.exclude_paths.join("\n")}
            />
          </label>
        </div>
      </div>
      <button type="submit" className="primary">
        Save automatic deployments
      </button>
    </AsyncForm>
  );
}

function GitHubWebhook() {
  const { project } = useProject();
  const [reveal, setReveal] = useState(false);
  useLiveSubscription({ topic: "project_source", project_id: project.id });
  const sourceInfo = useQuery(queries.projectSource(project.id));
  return (
    <section className="source-settings-webhook">
      <h3>Automatic deployments</h3>
      <p className="small muted">
        {project.github
          ? "The GitHub App delivers signed events automatically. A manually configured webhook is not needed for this source."
          : "A signed GitHub push queues a project deployment when automatic deployment is enabled and its webhook filters match."}
      </p>
      <GitHubWebhookSettings />
      <LatestGitHubPush projectId={project.id} sourceInfo={sourceInfo} />
      {!project.github && (
        <>
          <Field
            label="Payload URL"
            readOnly
            value={
              project.webhook_secret
                ? (sourceInfo.data?.webhook_url ??
                  `${location.origin}/api/webhooks/github/${project.id}`)
                : ""
            }
          />
          <Field
            label="Webhook secret"
            readOnly
            type={reveal ? "text" : "password"}
            value={project.webhook_secret || "Connect a source first"}
          />
          <button onClick={() => setReveal(!reveal)}>
            {reveal ? "Hide secret" : "Show secret"}
          </button>
          <p className="small muted">
            Content type: application/json · Event: push
          </p>
        </>
      )}
    </section>
  );
}

export function SourceView() {
  const { project, refresh } = useProject(),
    { can } = useSession(),
    client = useQueryClient(),
    ui = useUI(),
    [saved, setSaved] = useState(0);
  return (
    <>
      <ProjectHeading title="Source" />
      <div className="source-layout">
        <section className="panel panel-pad source-settings">
          <h2>Project source</h2>
          <p className="small muted">
            Changes take effect on the next deployment.
          </p>
          <AsyncForm
            key={`${project.id}:${saved}`}
            disabled={!can("project.source", project)}
            onSubmit={async (form) => {
              await request(
                `projects/${project.id}`,
                sourceRequest(form),
                "PATCH",
              );
              await refresh();
              void client.invalidateQueries({
                queryKey: queries.projectSource(project.id).queryKey,
              });
              setSaved((value) => value + 1);
              ui.notify("Project source saved");
            }}
          >
            <SourceFields project={project} />
            <button type="submit" className="primary">
              Save source
            </button>
          </AsyncForm>
          {can("project.settings", project) &&
            (project.source_archive || project.git_url || project.github) && (
              <ExternalConfigPreview
                key={`${project.id}:${saved}`}
                projectId={project.id}
              />
            )}
          {project.source_archive ? (
            <p className="small muted source-settings-hint">
              Deploy ZIP updates from the Deployments page. ZIP sources don’t
              use webhooks.
            </p>
          ) : (
            <GitHubWebhook key={`webhook:${project.id}:${saved}`} />
          )}
        </section>
      </div>
    </>
  );
}
