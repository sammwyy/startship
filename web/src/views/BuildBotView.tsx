import { useState } from "react";
import {
  Link,
  NavLink,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router-dom";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";
import { LogPanel } from "../components/LogPanel";
import { Badge, Empty, ErrorMessage, Field, Loading } from "../components/ui";
import { useDashboard } from "../layouts/DashboardLayout";
import { useLiveFeed } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { remove, request } from "../services/api";
import {
  BuildBotSettings,
  BuildBotTasks,
  defaultBuildBot,
  type BuildBotProject,
} from "./workspace/BuildBotForms";
import "./BuildBotView.css";

interface BuildRun {
  id: string;
  status: string;
  commit?: string;
  created: string;
  log?: string;
  build_result: { ref: string; version?: string };
}

interface Artifact {
  path: string;
  bytes: number;
  sha256: string;
  md5: string;
}

interface Version {
  version: string;
  artifacts: Artifact[];
}

interface Detail {
  project: BuildBotProject;
  runs: BuildRun[];
  versions: Version[];
}

const sections = [
  ["runs", "Runs"],
  ["workflow", "Workflow"],
  ["artifacts", "Artifacts"],
  ["settings", "Settings"],
];

export function BuildBotView() {
  const { workspaceId = "", buildBotId, section = "runs" } = useParams();
  const { workspace } = useDashboard();
  const { can } = useSession();
  const base = "/workspace/" + workspaceId + "/build-bot";
  const api = "workspaces/" + workspaceId + "/build-bots";
  const editable =
    workspace?.id === workspaceId && can("workspace.manage", workspace);
  const integrations = editable && can("integrations.view", workspace);
  if (buildBotId === "new") {
    return (
      <NewBuildBot
        api={api}
        base={base}
        editable={editable}
        integrations={integrations}
      />
    );
  }
  if (buildBotId) {
    return (
      <BuildBotDetail
        key={buildBotId}
        workspaceId={workspaceId}
        id={buildBotId}
        api={api}
        base={base}
        section={section}
        editable={editable}
        integrations={integrations}
      />
    );
  }
  return (
    <BuildBotList workspaceId={workspaceId} base={base} editable={editable} />
  );
}

function BuildBotList({
  workspaceId,
  base,
  editable,
}: {
  workspaceId: string;
  base: string;
  editable: boolean;
}) {
  const projects = useLiveFeed<BuildBotProject[]>({
    topic: "build_bots",
    workspace_id: workspaceId,
  });
  return (
    <div className="build-bot-page">
      <Heading
        kicker="Workflows"
        title="Build Bot"
        subtitle="Build and test repositories, then publish versioned artifacts without deploying."
        actions={
          editable && (
            <Link className="button primary" to={base + "/new"}>
              <Icon name="plus" /> New build project
            </Link>
          )
        }
      />
      <ErrorMessage error={projects.error} />
      {!projects.data && !projects.error && (
        <Loading label="Loading build projects" />
      )}
      {projects.data?.length === 0 && (
        <Empty title="No build projects yet">
          <p>Register a repository to run CI and publish its build outputs.</p>
        </Empty>
      )}
      {!!projects.data?.length && (
        <div className="panel build-bot-list">
          {projects.data.map((project) => (
            <Link
              className="build-bot-row"
              to={base + "/" + project.id + "/runs"}
              key={project.id}
            >
              <div>
                <strong>{project.name}</strong>
                <small>{project.github?.repository || project.git_url}</small>
              </div>
              <div className="build-bot-row-meta">
                <span>
                  {project.build_bot.public
                    ? "Public artifacts"
                    : "Private artifacts"}
                </span>
                <Icon name="next" />
              </div>
            </Link>
          ))}
        </div>
      )}
    </div>
  );
}

function NewBuildBot({
  api,
  base,
  editable,
  integrations,
}: {
  api: string;
  base: string;
  editable: boolean;
  integrations: boolean;
}) {
  const navigate = useNavigate();
  const ui = useUI();
  return (
    <div className="build-bot-page">
      <Heading
        kicker="Build Bot"
        title="New build project"
        subtitle="Register a repository, then configure jobs in the Workflow tab."
        actions={
          <Link className="button" to={base}>
            Back to Build Bot
          </Link>
        }
      />
      {editable ? (
        <BuildBotSettings
          api={api}
          project={defaultBuildBot()}
          integrations={integrations}
          creating
          onSave={async (item) => {
            const saved = await request<BuildBotProject>(api, item);
            ui.notify("Build project created");
            navigate(base + "/" + saved.id + "/workflow");
          }}
        />
      ) : (
        <ErrorMessage error="You need permission to manage this workspace." />
      )}
    </div>
  );
}

function BuildBotDetail({
  workspaceId,
  id,
  api,
  base,
  section,
  editable,
  integrations,
}: {
  workspaceId: string;
  id: string;
  api: string;
  base: string;
  section: string;
  editable: boolean;
  integrations: boolean;
}) {
  const navigate = useNavigate();
  const ui = useUI();
  const [search] = useSearchParams();
  const feed = useLiveFeed<Detail>({
    topic: "build_bot",
    workspace_id: workspaceId,
    project_id: id,
  });
  const detail = feed.data;
  const path = api + "/" + id;
  const url = base + "/" + id;
  const tab = sections.some(([key]) => key === section) ? section : "runs";
  const selected = search.get("run") || detail?.runs[0]?.id;
  const logs = useLiveFeed<BuildRun>(
    tab === "runs" && selected
      ? {
          topic: "build_bot_log",
          workspace_id: workspaceId,
          project_id: id,
          run_id: selected,
        }
      : null,
  );
  const saved = async (project: BuildBotProject) => {
    await request(path, project, "PUT");
    ui.notify("Build project saved");
  };
  function trigger(project: BuildBotProject) {
    ui.dialog({
      title: "Run build",
      description: "Build the default branch, or enter a branch or tag below.",
      submit: "Queue build",
      fields: (
        <>
          <Field
            label="Branch (optional)"
            name="branch"
            placeholder={project.branch}
          />
          <Field label="Tag (optional)" name="tag" placeholder="v1.0.0" />
          {project.build_bot.version === "manual" && (
            <Field label="Version" name="version" required />
          )}
        </>
      ),
      onSubmit: async (form) => {
        const run = await request<BuildRun>(
          path + "/runs",
          Object.fromEntries(form),
        );
        ui.notify("Build queued");
        navigate(url + "/runs?run=" + run.id);
      },
    });
  }
  return (
    <div className="build-bot-page">
      <Heading
        kicker="Build Bot"
        title={detail?.project.name || "Build project"}
        subtitle={detail?.project.github?.repository || detail?.project.git_url}
        actions={
          <>
            <Link className="button" to={base}>
              All build projects
            </Link>
            {editable && detail && (
              <button
                className="button primary"
                onClick={() => trigger(detail.project)}
              >
                <Icon name="play" /> Run build
              </button>
            )}
          </>
        }
      />
      <ErrorMessage error={feed.error} />
      {!detail && !feed.error && <Loading label="Loading build project" />}
      {detail && (
        <>
          <nav className="build-bot-tabs" aria-label="Build project sections">
            {sections.map(([key, label]) => (
              <NavLink
                key={key}
                end
                to={url + "/" + key}
                className={tab === key ? "active" : undefined}
                aria-current={tab === key ? "page" : undefined}
              >
                {label}
              </NavLink>
            ))}
          </nav>
          {tab === "runs" && (
            <section className="build-bot-section">
              <h2>Build runs</h2>
              {!detail.runs.length ? (
                <Empty title="No runs yet">
                  <p>
                    Run a build or configure a repository trigger in Settings.
                  </p>
                </Empty>
              ) : (
                <div className="panel build-bot-list">
                  {detail.runs.map((run) => (
                    <Link
                      className="build-bot-row"
                      aria-current={selected === run.id ? "true" : undefined}
                      key={run.id}
                      to={url + "/runs?run=" + run.id}
                    >
                      <div>
                        <strong>
                          {run.build_result.ref.replace(
                            /^refs\/(heads|tags)\//,
                            "",
                          )}
                        </strong>
                        <small>
                          {new Date(run.created).toLocaleString()}
                          {run.commit ? " · " + run.commit.slice(0, 8) : ""}
                        </small>
                      </div>
                      <div className="build-bot-row-meta">
                        <Badge status={run.status} />
                        <Icon name="next" />
                      </div>
                    </Link>
                  ))}
                </div>
              )}
              {selected && (
                <LogPanel
                  title="Run logs"
                  log={logs.data?.log}
                  status={logs.data?.status}
                  error={logs.error}
                  loading={!logs.data && !logs.error}
                  emptyMessage={
                    ["queued", "running"].includes(logs.data?.status || "")
                      ? "Waiting for build output…"
                      : "No output was recorded."
                  }
                />
              )}
            </section>
          )}
          {tab === "workflow" && (
            <BuildBotTasks
              key={id}
              project={detail.project}
              editable={editable}
              onSave={saved}
            />
          )}
          {tab === "artifacts" && (
            <BuildBotArtifacts
              project={detail.project}
              versions={detail.versions}
              workspace={workspaceId}
              settingsURL={url + "/settings"}
            />
          )}
          {tab === "settings" &&
            (editable ? (
              <>
                <BuildBotSettings
                  key={id}
                  api={api}
                  project={detail.project}
                  integrations={integrations}
                  onSave={saved}
                />
                <section className="panel panel-pad build-bot-section">
                  <h2>Delete project</h2>
                  <p>
                    Removes the project, its run history and its published
                    artifacts.
                  </p>
                  <div>
                    <button
                      className="button danger"
                      onClick={() =>
                        ui.dialog({
                          title: "Delete build project?",
                          description:
                            "This permanently removes its runs and artifacts.",
                          submit: "Delete project",
                          onSubmit: async () => {
                            await remove(path);
                            navigate(base);
                            ui.notify("Build project deleted");
                          },
                        })
                      }
                    >
                      Delete project
                    </button>
                  </div>
                </section>
              </>
            ) : (
              <p>Only workspace managers can change project settings.</p>
            ))}
        </>
      )}
    </div>
  );
}

function BuildBotArtifacts({
  project,
  versions,
  workspace,
  settingsURL,
}: {
  project: BuildBotProject;
  versions: Version[];
  workspace: string;
  settingsURL: string;
}) {
  const ui = useUI();
  const [expanded, setExpanded] = useState<string>();
  const active = expanded ?? versions[0]?.version;
  return (
    <section className="build-bot-section">
      <div>
        <h2>Published artifacts</h2>
        <p>
          {project.build_bot.public
            ? "Anyone with a URL can download these files."
            : "Downloads require workspace access."}{" "}
          <Link to={settingsURL}>Artifact settings</Link>
        </p>
      </div>
      {!versions.length && (
        <Empty title="No artifacts yet">
          <p>
            Set artifact patterns in Workflow and complete a build to publish
            files.
          </p>
        </Empty>
      )}
      {versions.map(({ version, artifacts }) => (
        <div className="panel build-bot-list" key={version}>
          <button
            className="build-bot-row"
            aria-expanded={active === version}
            onClick={() => setExpanded(active === version ? "" : version)}
          >
            <strong>{version}</strong>
            <span>
              {artifacts.length} {artifacts.length === 1 ? "file" : "files"}
            </span>
          </button>
          {active === version &&
            artifacts.map((artifact) => {
              const url =
                "/artifacts/" +
                [workspace, project.id, version, ...artifact.path.split("/")]
                  .map(encodeURIComponent)
                  .join("/");
              return (
                <div
                  className="build-bot-row build-bot-artifact"
                  key={artifact.path}
                >
                  <div>
                    <a href={url}>{artifact.path}</a>
                    <small>{artifact.bytes.toLocaleString()} bytes</small>
                    <details>
                      <summary>Checksums</summary>
                      <small>
                        SHA-256 <code>{artifact.sha256}</code>
                      </small>
                      <small>
                        MD5 <code>{artifact.md5}</code>
                      </small>
                    </details>
                  </div>
                  <button
                    className="icon-button"
                    aria-label={"Copy URL for " + artifact.path}
                    onClick={() =>
                      ui.run(async () => {
                        await navigator.clipboard.writeText(
                          new URL(url, window.location.origin).href,
                        );
                        ui.notify("Artifact URL copied");
                      })
                    }
                  >
                    <Icon name="copy" />
                  </button>
                </div>
              );
            })}
        </div>
      ))}
    </section>
  );
}
