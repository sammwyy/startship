import { useId, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { queries } from "../services/queries";
import type { GitHubRepository, Project } from "../services/types";
import { Popover } from "./Popover";
import { ErrorMessage, Field } from "./ui";

export function SourceFields({ project }: { project?: Project }) {
  const [github, setGitHub] = useState(!!project?.github);
  const [branch, setBranch] = useState(project?.branch || "main");
  const [selected, setSelected] = useState<GitHubRepository>();
  const [search, setSearch] = useState("");
  const id = useId();
  const repos = useQuery({ ...queries.githubRepos(), enabled: github });
  const groups = new Map<string, GitHubRepository[]>();
  for (const repo of repos.data ?? []) {
    if (!repo.full_name.toLowerCase().includes(search.trim().toLowerCase()))
      continue;
    const group = groups.get(repo.account) || [];
    group.push(repo);
    groups.set(repo.account, group);
  }
  return (
    <>
      <div className="split" role="group" aria-label="Repository source">
        <button
          type="button"
          aria-pressed={!github}
          onClick={() => setGitHub(false)}
        >
          Git URL
        </button>
        <button
          type="button"
          aria-pressed={github}
          onClick={() => setGitHub(true)}
        >
          GitHub
        </button>
      </div>
      <input
        type="hidden"
        name="source_kind"
        value={github ? "github" : "manual"}
      />
      {github ? (
        <>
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
          <Popover
            id={id}
            label="GitHub repository"
            trigger={
              selected?.full_name ||
              project?.github?.repository ||
              "Choose a GitHub repository"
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
                <strong className="small">{account}</strong>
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
          <ErrorMessage error={repos.error} />
          {repos.isSuccess && repos.data.length === 0 && (
            <p className="small">
              <Link to="/account/github">
                Connect GitHub or install the App
              </Link>{" "}
              to authorize repositories.
            </p>
          )}
        </>
      ) : (
        <Field
          label="Project repository URL"
          name="git_url"
          type="url"
          defaultValue={project?.git_url}
          required
          placeholder="https://github.com/you/project"
        />
      )}
      <Field
        label="Shared branch"
        name="branch"
        value={branch}
        onChange={(event) => setBranch(event.target.value)}
        required
      />
      {!github && (
        <Field
          label="Repository token (leave blank to keep existing)"
          name="git_token"
          type="password"
          autoComplete="off"
        />
      )}
    </>
  );
}
