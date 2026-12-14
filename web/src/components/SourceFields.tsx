import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { archiveFileError } from "../lib/project";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { GitHubRepository, Project } from "../services/types";
import { Icon } from "./Icon";
import { Popover } from "./Popover";
import { ErrorMessage, Field } from "./ui";
import "./SourceFields.css";

const sources = [
  ["zip", "ZIP file", "archive"],
  ["manual", "Git", "branch"],
  ["github", "GitHub", "github"],
] as const;

export function SourceFields({
  project,
  workspaceId = project?.workspace_id,
  preserveDraft,
  previewPipeline,
  onPreview,
  advanced,
}: {
  project?: Project;
  workspaceId?: string;
  preserveDraft?: boolean;
  previewPipeline?: boolean;
  onPreview?: PreviewHandler;
  advanced?: ReactNode;
}) {
  const [source, setSource] = useState<(typeof sources)[number][0]>(
    project?.source_archive ? "zip" : project?.github ? "github" : "manual",
  );
  return (
    <>
      <fieldset className="source-picker">
        <legend>Source</legend>
        <div className="source-options">
          {sources.map(([value, label, icon]) => (
            <label key={value} className="source-option">
              <input
                type="radio"
                name="source_kind"
                value={value}
                checked={source === value}
                onChange={() => {
                  setSource(value);
                  onPreview?.({ status: "idle" });
                }}
              />
              <span>
                <Icon name={icon} />
                {label}
              </span>
            </label>
          ))}
        </div>
      </fieldset>
      {source === "zip" ? (
        <ArchiveField
          existing={project?.source_archive}
          previewWorkspace={previewPipeline ? workspaceId : undefined}
          onPreview={onPreview}
        />
      ) : source === "github" ? (
        <GitHubFields
          project={project}
          workspaceId={workspaceId}
          preserveDraft={preserveDraft}
          previewWorkspace={previewPipeline ? workspaceId : undefined}
          onPreview={onPreview}
        />
      ) : (
        <ManualGitFields
          project={project}
          previewWorkspace={previewPipeline ? workspaceId : undefined}
          onPreview={onPreview}
          advanced={advanced}
        />
      )}
      {source !== "manual" && advanced && (
        <SourceAdvanced>{advanced}</SourceAdvanced>
      )}
    </>
  );
}

export interface GitPipelinePreview {
  root_dir: string;
  name: string;
  template?: string;
  check_static_output?: boolean;
}

export type SourcePreviewState =
  | { status: "idle" | "loading" }
  | { status: "error"; message: string }
  | { status: "ready"; pipelines: GitPipelinePreview[] };
type PreviewHandler = (preview: SourcePreviewState) => void;

function SourceAdvanced({ children }: { children: ReactNode }) {
  return (
    <details className="onboarding-advanced">
      <summary>
        <Icon name="chevron" /> Advanced
      </summary>
      <div>{children}</div>
    </details>
  );
}

function SourcePreview({
  workspaceId,
  checkout,
  file,
  onPreview,
}: {
  workspaceId?: string;
  checkout?: string;
  file?: File;
  onPreview?: PreviewHandler;
}) {
  const [preview, setPreview] = useState<SourcePreviewState>({
    status: "idle",
  });
  const detecting = !!workspaceId && !!(checkout || file);
  useEffect(() => {
    function publish(preview: SourcePreviewState) {
      if (onPreview) onPreview(preview);
      else setPreview(preview);
    }
    publish({ status: detecting ? "loading" : "idle" });
    if (!detecting) return;
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      const source = {
        workspace_id: workspaceId,
        ...(checkout && JSON.parse(checkout)),
      };
      let body = source;
      if (file) {
        const form = new FormData();
        form.set("project", JSON.stringify(source));
        form.set("archive", file);
        body = form;
      }
      void request<GitPipelinePreview[]>(
        "detect/git",
        body,
        "POST",
        controller.signal,
      ).then(
        (result) => {
          if (!controller.signal.aborted) {
            publish({ status: "ready", pipelines: result });
          }
        },
        (error: Error) => {
          if (!controller.signal.aborted)
            publish({ status: "error", message: error.message });
        },
      );
    }, 350);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [detecting, workspaceId, checkout, file, onPreview]);
  if (!detecting || onPreview) return null;
  return (
    <div className="source-pipeline-preview" role="status">
      {preview.status === "error" ? (
        <span>Could not preview the pipeline: {preview.message}</span>
      ) : preview.status === "ready" ? (
        preview.pipelines.map((pipeline) => (
          <div key={pipeline.root_dir}>
            Detected pipeline: <strong>{pipeline.name}</strong>
            {pipeline.root_dir !== "." && <> · {pipeline.root_dir}</>}
            {pipeline.check_static_output && (
              <> · Static output will be checked after build</>
            )}
          </div>
        ))
      ) : (
        <span>Detecting pipeline…</span>
      )}
    </div>
  );
}

function ManualGitFields({
  project,
  previewWorkspace,
  onPreview,
  advanced,
}: {
  project?: Project;
  previewWorkspace?: string;
  onPreview?: PreviewHandler;
  advanced?: ReactNode;
}) {
  const [url, setURL] = useState(project?.github ? "" : project?.git_url || "");
  const [branch, setBranch] = useState(
    project?.github ? "main" : project?.branch || "main",
  );
  const [token, setToken] = useState("");
  const validURL = /^(https?|ssh|file):\/\/[^\s]+$/.test(url.trim());
  const tokenField = (
    <Field
      label={
        project?.has_git_token
          ? "Repository token (leave blank to keep current)"
          : "Repository token (optional)"
      }
      name="git_token"
      type="password"
      autoComplete="off"
      value={token}
      onChange={(e) => setToken(e.target.value)}
    />
  );
  return (
    <>
      <Field
        label="Repository URL"
        name="git_url"
        type="url"
        value={url}
        onChange={(e) => setURL(e.target.value)}
        required
        placeholder="https://git.example.com/team/project.git"
      />
      <Field
        label="Branch"
        name="branch"
        value={branch}
        onChange={(e) => setBranch(e.target.value)}
        required
      />
      {advanced === undefined ? (
        tokenField
      ) : (
        <SourceAdvanced>
          {tokenField}
          {advanced}
        </SourceAdvanced>
      )}
      <SourcePreview
        workspaceId={previewWorkspace}
        onPreview={onPreview}
        checkout={
          validURL && branch.trim()
            ? JSON.stringify({
                git_url: url.trim(),
                branch: branch.trim(),
                git_token: token,
              })
            : undefined
        }
      />
    </>
  );
}

function archiveSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  const mib = bytes >= 1024 * 1024;
  const size = bytes / (mib ? 1024 * 1024 : 1024);
  return `${new Intl.NumberFormat("en", { maximumFractionDigits: 1 }).format(size)} ${mib ? "MiB" : "KiB"}`;
}

function ArchiveField({
  existing,
  previewWorkspace,
  onPreview,
}: {
  existing?: string;
  previewWorkspace?: string;
  onPreview?: PreviewHandler;
}) {
  const input = useRef<HTMLInputElement>(null);
  const hint = useId();
  const [file, setFile] = useState<File>();
  const [error, setError] = useState<string>();
  const [dragging, setDragging] = useState(false);
  const filename = file?.name || existing;
  return (
    <>
      <input type="hidden" name="existing_archive" value={existing || ""} />
      <input
        ref={input}
        type="file"
        name="archive"
        accept=".zip,application/zip"
        hidden
        onChange={(event) => {
          const picked = event.currentTarget.files?.[0];
          const invalid = picked && archiveFileError(picked);
          setError(invalid);
          setFile(invalid ? undefined : picked);
          if (invalid) event.currentTarget.value = "";
        }}
      />
      <button
        type="button"
        className="archive-dropzone"
        data-dragging={dragging || undefined}
        aria-label={filename ? "Replace ZIP file" : "Choose ZIP file"}
        aria-describedby={hint}
        onClick={() => input.current?.click()}
        onDragOver={(event) => {
          event.preventDefault();
          if (event.currentTarget.matches(":disabled")) return;
          event.dataTransfer.dropEffect = "copy";
          setDragging(true);
        }}
        onDragLeave={(event) => {
          if (
            !(event.relatedTarget instanceof Node) ||
            !event.currentTarget.contains(event.relatedTarget)
          )
            setDragging(false);
        }}
        onDrop={(event) => {
          event.preventDefault();
          setDragging(false);
          if (!input.current || input.current.matches(":disabled")) return;
          const files = event.dataTransfer.files;
          if (files.length !== 1) {
            setError("Drop one ZIP file at a time.");
            return;
          }
          const dropped = files[0];
          const invalid = archiveFileError(dropped);
          setError(invalid);
          if (invalid) return;
          input.current.files = files;
          setFile(dropped);
        }}
      >
        <span className="archive-dropzone-icon">
          <Icon name="archive" />
        </span>
        <span className="archive-dropzone-copy" id={hint} aria-live="polite">
          <strong>{filename || "Drop a ZIP file here"}</strong>
          <span>
            {file
              ? archiveSize(file.size)
              : existing
                ? "Current archive"
                : "ZIP archives up to 512 MiB"}
          </span>
        </span>
        <span className="archive-dropzone-action">
          {filename ? "Replace" : "Browse files"}
        </span>
      </button>
      <ErrorMessage error={error} />
      <SourcePreview
        workspaceId={previewWorkspace}
        onPreview={onPreview}
        file={file}
      />
    </>
  );
}

function GitHubFields({
  project,
  workspaceId,
  preserveDraft,
  previewWorkspace,
  onPreview,
}: {
  project?: Project;
  workspaceId?: string;
  preserveDraft?: boolean;
  previewWorkspace?: string;
  onPreview?: PreviewHandler;
}) {
  const [branch, setBranch] = useState(
    project?.github ? project.branch || "main" : "main",
  );
  const [selected, setSelected] = useState<GitHubRepository>();
  const [search, setSearch] = useState("");
  const id = useId();
  const integrations = useQuery({
    ...queries.integrations(workspaceId || ""),
    enabled: !!workspaceId,
    refetchOnWindowFocus: preserveDraft,
  });
  const active = (integrations.data?.integrations ?? []).filter(
    (i) => i.status === "active",
  );
  const details = useQueries({
    queries: active.map((i) => ({
      ...queries.integration(workspaceId!, i.id),
      refetchOnWindowFocus: preserveDraft,
    })),
  });
  const loadingRepos = details.some((d) => d.isPending);
  const reposError = details.find((d) => d.error)?.error;
  const query = search.trim().toLowerCase();
  const groups = active
    .map((integration, index) => ({
      integration,
      repos: (details[index]?.data?.repositories ?? []).filter(
        (r) => r.available && r.full_name.toLowerCase().includes(query),
      ),
    }))
    .filter((group) => group.repos.length);
  const href = `/workspace/${workspaceId}/integrations`;
  const linkLabel = (
    <>
      {active.length ? "Manage integrations" : "Connect GitHub"}
      <Icon name="arrow" />
    </>
  );
  const status = integrations.isPending
    ? "Checking workspace integrations…"
    : integrations.isError
      ? "Workspace integrations unavailable"
      : active.length
        ? `${active.length} GitHub ${active.length === 1 ? "integration" : "integrations"}`
        : "No GitHub integration in this workspace";
  return (
    <>
      <div className="source-connection">
        <span>
          <Icon name="github" />
          {status}
        </span>
        {workspaceId &&
          (preserveDraft ? (
            <a href={`/#${href}`} target="_blank" rel="noopener">
              {linkLabel}
            </a>
          ) : (
            <Link to={href}>{linkLabel}</Link>
          ))}
      </div>
      <ErrorMessage error={integrations.error} />
      <input
        type="hidden"
        name="github_repository"
        value={
          selected
            ? JSON.stringify([
                selected.integration_id,
                selected.repository_id,
                selected.full_name,
              ])
            : ""
        }
      />
      {project?.github && (
        <input type="hidden" name="existing_github" value="true" />
      )}
      <div className="source-repository">
        <span>Repository</span>
        <Popover
          id={id}
          label="GitHub repository"
          className="source-repo-trigger"
          menuClassName="source-repo-menu"
          fitTrigger
          disabled={!active.length}
          trigger={
            <>
              <span>
                {selected?.full_name ||
                  project?.github?.repository ||
                  "Choose a repository"}
              </span>
              <Icon name="chevron" />
            </>
          }
        >
          <Field
            label="Search repositories"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
          />
          {loadingRepos && <p className="small">Loading repositories…</p>}
          {!loadingRepos && groups.length === 0 && (
            <p className="small">
              {search
                ? "No matching repositories."
                : "No authorized repositories."}
            </p>
          )}
          {groups.map(({ integration, repos }) => (
            <section
              key={integration.id}
              aria-label={integration.account_login}
            >
              <strong>{integration.account_login}</strong>
              {repos.map((repo) => (
                <button
                  type="button"
                  key={repo.repository_id}
                  onClick={() => {
                    setSelected(repo);
                    setBranch(repo.default_branch);
                  }}
                >
                  <span>{repo.full_name}</span>
                  <small>{repo.private ? "Private" : "Public"}</small>
                </button>
              ))}
            </section>
          ))}
        </Popover>
      </div>
      <ErrorMessage error={reposError} />
      <Field
        label="Branch"
        name="branch"
        value={branch}
        onChange={(event) => setBranch(event.target.value)}
        required
      />
      <SourcePreview
        workspaceId={previewWorkspace}
        onPreview={onPreview}
        checkout={
          selected && branch.trim()
            ? JSON.stringify({
                branch: branch.trim(),
                github: {
                  integration_id: selected.integration_id,
                  repository_id: selected.repository_id,
                },
              })
            : undefined
        }
      />
    </>
  );
}
