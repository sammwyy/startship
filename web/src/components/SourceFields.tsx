import { useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { archiveFileError } from "../lib/project";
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
  preserveDraft,
}: {
  project?: Project;
  preserveDraft?: boolean;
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
                onChange={() => setSource(value)}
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
        <ArchiveField existing={project?.source_archive} />
      ) : source === "github" ? (
        <GitHubFields project={project} preserveDraft={preserveDraft} />
      ) : (
        <>
          <Field
            label="Repository URL"
            name="git_url"
            type="url"
            defaultValue={project?.github ? "" : project?.git_url}
            required
            placeholder="https://git.example.com/team/project.git"
          />
          <Field
            label="Branch"
            name="branch"
            defaultValue={project?.github ? "main" : project?.branch || "main"}
            required
          />
          <Field
            label={
              project?.has_git_token
                ? "Repository token (leave blank to keep current)"
                : "Repository token (optional)"
            }
            name="git_token"
            type="password"
            autoComplete="off"
          />
        </>
      )}
    </>
  );
}

function archiveSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  const mib = bytes >= 1024 * 1024;
  const size = bytes / (mib ? 1024 * 1024 : 1024);
  return `${new Intl.NumberFormat("en", { maximumFractionDigits: 1 }).format(size)} ${mib ? "MiB" : "KiB"}`;
}

function ArchiveField({ existing }: { existing?: string }) {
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
    </>
  );
}

function GitHubFields({
  project,
  preserveDraft,
}: {
  project?: Project;
  preserveDraft?: boolean;
}) {
  const [branch, setBranch] = useState(
    project?.github ? project.branch || "main" : "main",
  );
  const [selected, setSelected] = useState<GitHubRepository>();
  const [search, setSearch] = useState("");
  const id = useId();
  const connection = useQuery({
    ...queries.github(),
    refetchOnWindowFocus: preserveDraft,
  });
  const repos = useQuery({
    ...queries.githubRepos(),
    enabled: connection.data?.connected === true,
    refetchOnWindowFocus: preserveDraft,
  });
  const groups = new Map<string, GitHubRepository[]>();
  for (const repo of repos.data ?? []) {
    if (!repo.full_name.toLowerCase().includes(search.trim().toLowerCase()))
      continue;
    const group = groups.get(repo.account) || [];
    group.push(repo);
    groups.set(repo.account, group);
  }
  const connectionLink = (
    <>
      {connection.data?.connected ? "Manage" : "Connect GitHub"}
      <Icon name="arrow" />
    </>
  );
  return (
    <>
      <div className="source-connection">
        <span>
          <Icon name="github" />
          {connection.isPending
            ? "Checking GitHub connection…"
            : connection.data?.connected
              ? "GitHub connected"
              : "GitHub connection required"}
        </span>
        {preserveDraft ? (
          <a href="/#/account/connections" target="_blank" rel="noopener">
            {connectionLink}
          </a>
        ) : (
          <Link to="/account/connections">{connectionLink}</Link>
        )}
      </div>
      <ErrorMessage error={connection.error} />
      <input
        type="hidden"
        name="github_repository"
        value={
          selected
            ? JSON.stringify([
                selected.installation_id,
                selected.id,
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
          disabled={!connection.data?.connected}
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
          {repos.isPending && <p className="small">Loading repositories…</p>}
          {repos.isSuccess && groups.size === 0 && (
            <p className="small">
              {search
                ? "No matching repositories."
                : "No authorized repositories."}
            </p>
          )}
          {Array.from(groups, ([account, entries]) => (
            <section key={account} aria-label={account}>
              <strong>{account}</strong>
              {entries.map((repo) => (
                <button
                  type="button"
                  key={repo.id}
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
      <ErrorMessage error={repos.error} />
      {repos.isSuccess && repos.data.length === 0 && (
        <p className="source-hint">
          <a href={connection.data?.install_url}>Install the App on GitHub</a>{" "}
          to authorize repositories.
        </p>
      )}
      <Field
        label="Branch"
        name="branch"
        value={branch}
        onChange={(event) => setBranch(event.target.value)}
        required
      />
    </>
  );
}
