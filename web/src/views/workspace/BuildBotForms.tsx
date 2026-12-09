import { useId, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Icon } from "../../components/Icon";
import { Popover } from "../../components/Popover";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";

type Choice = readonly [string, string];

interface GitHubRepository {
  integration_id: string;
  repository_id: number;
  full_name: string;
  default_branch: string;
}

interface Task {
  name: string;
  runner: string;
  image?: string;
  steps: string[];
  env?: Record<string, string>;
  artifacts?: string[];
}

export interface BuildBotProject {
  id: string;
  name: string;
  git_url?: string;
  github?: {
    integration_id: string;
    repository_id: number;
    repository: string;
  };
  branch: string;
  webhook_secret?: string;
  build_bot: {
    trigger: string;
    source: string;
    workflow?: string;
    tasks?: Task[];
    version: string;
    version_file?: string;
    version_pattern?: string;
    public: boolean;
    sha256_summary: boolean;
    md5_summary: boolean;
    preserve_paths: boolean;
    github_release: boolean;
    github_status: boolean;
  };
}

function newTask(): Task {
  return {
    name: "Build",
    runner: "ubuntu-24.04",
    steps: ["echo 'Configure this step to build or test your source.'"],
  };
}

export function defaultBuildBot(): BuildBotProject {
  return {
    id: "",
    name: "",
    branch: "",
    build_bot: {
      trigger: "manual",
      source: "tasks",
      tasks: [newTask()],
      version: "commit",
      public: false,
      sha256_summary: true,
      md5_summary: true,
      preserve_paths: false,
      github_release: false,
      github_status: false,
    },
  };
}

function ChoiceField({
  label,
  value,
  options,
  onChange,
}: {
  label: string;
  value: string;
  options: readonly Choice[];
  onChange: (value: string) => void;
}) {
  const id = useId();
  return (
    <div className="build-bot-choice">
      <span>{label}</span>
      <Popover
        id={id}
        label={
          label +
          ": " +
          (options.find(([key]) => key === value)?.[1] || "Choose")
        }
        className="button build-bot-choice-button"
        menuRole="listbox"
        fitTrigger
        trigger={
          <>
            {options.find(([key]) => key === value)?.[1] || "Choose"}
            <Icon name="chevron" />
          </>
        }
      >
        {options.map(([key, name]) => (
          <button
            key={key}
            type="button"
            role="option"
            aria-selected={key === value}
            onClick={() => onChange(key)}
          >
            {name}
            {key === value && <Icon name="check" />}
          </button>
        ))}
      </Popover>
    </div>
  );
}

function checked(form: FormData, key: string) {
  return form.has(key);
}

function value(form: FormData, key: string) {
  return String(form.get(key) || "").trim();
}

function Toggle({
  name,
  children,
  enabled,
}: {
  name: string;
  children: string;
  enabled: boolean;
}) {
  return (
    <label className="inline-check">
      <input type="checkbox" name={name} defaultChecked={enabled} />
      {children}
    </label>
  );
}

export function BuildBotSettings({
  api,
  project,
  integrations,
  creating,
  onSave,
}: {
  api: string;
  project: BuildBotProject;
  integrations: boolean;
  creating?: boolean;
  onSave: (project: BuildBotProject) => Promise<void>;
}) {
  const ui = useUI();
  const config = project.build_bot;
  const [repoType, setRepoType] = useState(project.github ? "github" : "url");
  const initialRepo =
    project.github &&
    project.github.integration_id + "/" + project.github.repository_id;
  const [repo, setRepo] = useState(initialRepo || "");
  const [branch, setBranch] = useState(project.branch);
  const [trigger, setTrigger] = useState(config.trigger);
  const [strategy, setStrategy] = useState(config.version);
  const query = useQuery({
    queryKey: [api, "repositories"],
    queryFn: ({ signal }) =>
      request<GitHubRepository[]>(
        api + "/repositories",
        undefined,
        undefined,
        signal,
      ),
    enabled: integrations && repoType === "github",
  });
  const repositories = query.data || [];
  const repoChoices: Choice[] = repositories.map((r) => [
    r.integration_id + "/" + r.repository_id,
    r.full_name,
  ]);
  if (
    initialRepo &&
    project.github &&
    !repoChoices.some(([key]) => key === initialRepo)
  ) {
    repoChoices.unshift([initialRepo, project.github.repository]);
  }
  function changeRepo(key: string) {
    setRepo(key);
    setBranch(
      repositories.find((r) => r.integration_id + "/" + r.repository_id === key)
        ?.default_branch || "",
    );
  }
  return (
    <AsyncForm
      className="build-bot-form"
      onSubmit={async (form) => {
        const selection = repoChoices.find(([key]) => key === repo);
        if (repoType === "github" && !selection)
          throw new Error("Choose a GitHub repository.");
        const [integration_id, repoNumber] = repo.split("/");
        await onSave({
          ...project,
          name: value(form, "name"),
          branch,
          git_url: repoType === "url" ? value(form, "git_url") : undefined,
          github:
            repoType === "github"
              ? {
                  integration_id,
                  repository_id: Number(repoNumber),
                  repository: selection![1],
                }
              : undefined,
          webhook_secret: value(form, "webhook_secret"),
          build_bot: creating
            ? config
            : {
                ...config,
                trigger,
                version: strategy,
                version_file: value(form, "version_file"),
                version_pattern: value(form, "version_pattern"),
                public: checked(form, "public"),
                sha256_summary: checked(form, "sha256_summary"),
                md5_summary: checked(form, "md5_summary"),
                preserve_paths: checked(form, "preserve_paths"),
                github_status: checked(form, "github_status"),
                github_release: checked(form, "github_release"),
              },
        });
      }}
    >
      <section className="panel panel-pad build-bot-section">
        <div>
          <h2>Repository</h2>
          <p>Choose the source and default branch for this build project.</p>
        </div>
        <div className="build-bot-fields">
          <Field
            label="Project name"
            name="name"
            defaultValue={project.name}
            maxLength={60}
            required
          />
          <ChoiceField
            label="Repository source"
            value={repoType}
            options={
              integrations || project.github
                ? [
                    ["url", "HTTPS URL"],
                    ["github", "GitHub App"],
                  ]
                : [["url", "HTTPS URL"]]
            }
            onChange={setRepoType}
          />
          {repoType === "url" ? (
            <Field
              label="Repository URL"
              name="git_url"
              type="url"
              placeholder="https://github.com/owner/repository.git"
              defaultValue={project.git_url}
              required
            />
          ) : (
            <ChoiceField
              label="GitHub repository"
              value={repo}
              options={repoChoices}
              onChange={changeRepo}
            />
          )}
          <Field
            label="Default branch"
            name="branch"
            value={branch}
            placeholder="main"
            onChange={(event) => setBranch(event.target.value)}
          />
        </div>
        {repoType === "github" && <ErrorMessage error={query.error} />}
        {repoType === "github" && !repoChoices.length && (
          <p>
            {query.isFetching
              ? "Loading repositories…"
              : "Connect a repository in Workspace Integrations first."}
          </p>
        )}
      </section>
      {!creating && (
        <>
          <section className="panel panel-pad build-bot-section">
            <div>
              <h2>Triggers and versioning</h2>
              <p>Choose when to build and how to name the artifact version.</p>
            </div>
            <div className="build-bot-fields">
              <ChoiceField
                label="Run on"
                value={trigger}
                options={[
                  ["manual", "Manual only"],
                  ["push", "Default branch push"],
                  ["tag", "Tag push"],
                  ["both", "Branch and tag pushes"],
                ]}
                onChange={setTrigger}
              />
              <ChoiceField
                label="Version strategy"
                value={strategy}
                options={[
                  ["commit", "Commit SHA"],
                  ["git_tag", "Git tag"],
                  ["file", "Repository file"],
                  ["regex", "Regex capture"],
                  ["manual", "Manual entry"],
                ]}
                onChange={setStrategy}
              />
              {["file", "regex"].includes(strategy) && (
                <Field
                  label="Version file"
                  name="version_file"
                  defaultValue={config.version_file}
                  placeholder="VERSION"
                  required
                />
              )}
              {strategy === "regex" && (
                <Field
                  label="Version regex (first capture group)"
                  name="version_pattern"
                  defaultValue={config.version_pattern}
                  placeholder="version=(.+)"
                  required
                />
              )}
            </div>
            {repoType === "url" && trigger !== "manual" && (
              <div className="build-bot-fields">
                <div className="build-bot-choice">
                  <span>GitHub webhook URL</span>
                  <button
                    className="button"
                    type="button"
                    onClick={() =>
                      ui.run(async () => {
                        await navigator.clipboard.writeText(
                          window.location.origin +
                            "/api/webhooks/github/" +
                            project.id,
                        );
                        ui.notify("Webhook URL copied");
                      })
                    }
                  >
                    <Icon name="copy" /> Copy URL
                  </button>
                </div>
                <Field
                  label="Webhook signing secret"
                  name="webhook_secret"
                  type="password"
                  autoComplete="off"
                  defaultValue={project.webhook_secret}
                />
              </div>
            )}
            {repoType === "github" && (
              <div className="build-bot-toggles">
                <Toggle name="github_status" enabled={config.github_status}>
                  Report commit status to GitHub
                </Toggle>
                <Toggle name="github_release" enabled={config.github_release}>
                  Publish artifacts to GitHub Releases for tag builds
                </Toggle>
                <p>
                  Enable Commit statuses: Write or Contents: Write on the
                  installed GitHub App for these options.
                </p>
              </div>
            )}
          </section>
          <section className="panel panel-pad build-bot-section">
            <div>
              <h2>Artifact publication</h2>
              <p>
                Files are versioned and hashed automatically. Summary files and
                public access are optional.
              </p>
            </div>
            <div className="build-bot-toggles">
              <Toggle name="public" enabled={config.public}>
                Allow public downloads
              </Toggle>
              <Toggle name="preserve_paths" enabled={config.preserve_paths}>
                Keep artifact directory structure
              </Toggle>
              <Toggle name="sha256_summary" enabled={config.sha256_summary}>
                Publish summary.sha256
              </Toggle>
              <Toggle name="md5_summary" enabled={config.md5_summary}>
                Publish summary.md5
              </Toggle>
            </div>
          </section>
        </>
      )}
      <div>
        <button className="button primary">
          {creating ? "Create build project" : "Save settings"}
        </button>
      </div>
    </AsyncForm>
  );
}

const runners: Choice[] = [
  ["ubuntu-24.04", "Ubuntu 24.04"],
  ["ubuntu-22.04", "Ubuntu 22.04"],
  ["debian-12", "Debian 12"],
  ["alpine-3.20", "Alpine 3.20"],
  ["windows-cross", "Windows cross-compilation"],
  ["custom", "Custom Docker image"],
];

export function BuildBotTasks({
  project,
  editable,
  onSave,
}: {
  project: BuildBotProject;
  editable: boolean;
  onSave: (project: BuildBotProject) => Promise<void>;
}) {
  const config = project.build_bot;
  const [source, setSource] = useState(config.source);
  const [tasks, setTasks] = useState(() =>
    (config.tasks || [newTask()]).map((task, i) => ({
      ...task,
      key: i,
      environment: Object.entries(task.env || {})
        .map(([key, val]) => key + "=" + val)
        .join("\n"),
      patterns: (task.artifacts || []).join("\n"),
    })),
  );
  const [next, setNext] = useState(tasks.length);
  const update = (key: number, patch: Partial<(typeof tasks)[number]>) =>
    setTasks((items) =>
      items.map((item) => (item.key === key ? { ...item, ...patch } : item)),
    );
  if (!editable) {
    return (
      <section className="panel panel-pad build-bot-section">
        <h2>Workflow source</h2>
        <p>
          {source === "github"
            ? config.workflow
            : source === "startship"
              ? "startship.json"
              : "Dashboard jobs"}
        </p>
        <p>Only workspace managers can change workflow configuration.</p>
      </section>
    );
  }
  return (
    <AsyncForm
      className="build-bot-form"
      onSubmit={async (form) => {
        const parsed =
          source === "tasks"
            ? tasks.map((task) => {
                const env: Record<string, string> = {};
                for (const pair of task.environment
                  .split("\n")
                  .filter((line) => line.trim())) {
                  const i = pair.indexOf("=");
                  if (i < 1)
                    throw new Error("Use KEY=value for environment variables.");
                  env[pair.slice(0, i)] = pair.slice(i + 1);
                }
                return {
                  name: task.name.trim(),
                  runner: task.runner,
                  image: task.image?.trim(),
                  steps: task.steps,
                  env,
                  artifacts: task.patterns
                    .split("\n")
                    .map((line) => line.trim())
                    .filter(Boolean),
                };
              })
            : config.tasks;
        await onSave({
          ...project,
          build_bot: {
            ...config,
            source,
            workflow: value(form, "workflow"),
            tasks: parsed,
          },
        });
      }}
    >
      <section className="panel panel-pad build-bot-section">
        <div>
          <h2>Workflow source</h2>
          <p>
            Choose where Build Bot reads the jobs. Jobs run independently in
            Linux containers.
          </p>
        </div>
        <div className="build-bot-fields">
          <ChoiceField
            label="Read jobs from"
            value={source}
            options={[
              ["tasks", "Dashboard"],
              ["startship", "startship.json"],
              ["github", "GitHub Actions YAML"],
            ]}
            onChange={setSource}
          />
          {source === "github" && (
            <Field
              label="Workflow file"
              name="workflow"
              placeholder=".github/workflows/build.yml"
              defaultValue={config.workflow}
              required
            />
          )}
        </div>
        {source === "startship" && (
          <p>
            Define jobs in the <code>build_bot.tasks</code> array in{" "}
            <code>startship.json</code>.
          </p>
        )}
        {source === "github" && (
          <p>
            Supports shell steps and a runner OS matrix. Use{" "}
            <code>x-startship-artifacts</code> under each job to collect
            outputs.
          </p>
        )}
      </section>
      {source === "tasks" && (
        <section className="build-bot-section">
          <div>
            <h2>Jobs</h2>
            <p>Each job checks out the same commit into a fresh runner.</p>
          </div>
          {tasks.map((task, index) => (
            <div className="panel panel-pad build-bot-section" key={task.key}>
              <div className="row build-bot-between">
                <h3>Job {index + 1}</h3>
                {tasks.length > 1 && (
                  <button
                    className="button"
                    type="button"
                    onClick={() =>
                      setTasks((items) =>
                        items.filter((item) => item.key !== task.key),
                      )
                    }
                  >
                    Remove job
                  </button>
                )}
              </div>
              <div className="build-bot-fields">
                <Field
                  label="Job name"
                  value={task.name}
                  maxLength={80}
                  required
                  onChange={(e) => update(task.key, { name: e.target.value })}
                />
                <ChoiceField
                  label="Runner"
                  value={task.runner}
                  options={runners}
                  onChange={(runner) => update(task.key, { runner })}
                />
                {["custom", "windows-cross"].includes(task.runner) && (
                  <Field
                    label="Docker image"
                    value={task.image || ""}
                    onChange={(e) =>
                      update(task.key, { image: e.target.value })
                    }
                    required
                  />
                )}
              </div>
              <div className="build-bot-section build-bot-steps">
                {task.steps.map((step, i) => (
                  <div className="build-bot-step" key={i}>
                    <label>
                      Shell step {i + 1}
                      <textarea
                        rows={3}
                        required
                        value={step}
                        onChange={(e) =>
                          update(task.key, {
                            steps: task.steps.map((old, j) =>
                              j === i ? e.target.value : old,
                            ),
                          })
                        }
                      />
                    </label>
                    {task.steps.length > 1 && (
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={"Remove step " + (i + 1)}
                        onClick={() =>
                          update(task.key, {
                            steps: task.steps.filter((_, j) => j !== i),
                          })
                        }
                      >
                        <Icon name="trash" />
                      </button>
                    )}
                  </div>
                ))}
                <div>
                  <button
                    type="button"
                    className="button"
                    disabled={task.steps.length >= 50}
                    onClick={() =>
                      update(task.key, { steps: [...task.steps, ""] })
                    }
                  >
                    Add step
                  </button>
                </div>
              </div>
              <div className="build-bot-fields">
                <label>
                  Artifact patterns (one per line)
                  <textarea
                    rows={3}
                    placeholder="dist/**/*.zip"
                    value={task.patterns}
                    onChange={(e) =>
                      update(task.key, { patterns: e.target.value })
                    }
                  />
                </label>
                <label>
                  Environment variables (one KEY=value per line)
                  <textarea
                    rows={3}
                    value={task.environment}
                    onChange={(e) =>
                      update(task.key, { environment: e.target.value })
                    }
                  />
                </label>
              </div>
            </div>
          ))}
          <div>
            <button
              className="button"
              type="button"
              disabled={tasks.length >= 32}
              onClick={() => {
                setTasks((items) => [
                  ...items,
                  { ...newTask(), key: next, environment: "", patterns: "" },
                ]);
                setNext(next + 1);
              }}
            >
              <Icon name="plus" /> Add job
            </button>
          </div>
        </section>
      )}
      <div>
        <button className="button primary">Save workflow</button>
      </div>
    </AsyncForm>
  );
}
