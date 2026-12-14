import type { Container, Project, Release } from "../services/types";

export const projectSections = [
  ["overview", "Overview", "grid"],
  ["deployments", "Deployments", "rocket"],
  ["logs", "Logs", "logs"],
  ["containers", "Containers", "container"],
  ["connections", "Connections", "plug"],
  ["volumes", "Volumes", "hard-drive"],
  ["traffic", "Traffic", "traffic"],
  ["requests", "Requests", "search"],
  ["uptime", "Uptime", "uptime"],
  ["cron", "Scheduled Jobs", "clock"],
  ["domains", "Domains", "globe"],
  ["source", "Source", "branch"],
  ["pipeline", "Pipeline", "pipeline"],
  ["environment", "Environment", "lock"],
  ["settings", "Project settings", "settings"],
] as const;
export const busyRelease = (release?: Release) =>
  !!release &&
  [
    "queued",
    "building",
    "testing",
    "pre_deploy",
    "release",
    "starting",
    "activating",
    "unknown",
  ].includes(release.status);
export const sortReleases = (releases: Release[]) =>
  [...releases].sort((a, b) => Date.parse(b.created) - Date.parse(a.created));
export function projectSummary(
  containers: Container[],
  routes: unknown[],
  sleeping = false,
) {
  const status = sleeping
    ? "sleeping"
    : `${containers.filter((c) => c.status === "running").length} running`;
  return `${containers.length} container${containers.length === 1 ? "" : "s"} · ${status} · ${routes.length} domain route${routes.length === 1 ? "" : "s"}`;
}
export function environmentData(value: string) {
  const env: Record<string, string> = Object.create(null);
  for (const line of value.split("\n")) {
    if (!line.trim() || line.trim().startsWith("#")) continue;
    const i = line.indexOf("=");
    if (i < 1 || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(line.slice(0, i).trim()))
      throw new Error("Use KEY=VALUE, one variable per line.");
    env[line.slice(0, i).trim()] = line.slice(i + 1);
  }
  return env;
}
export const text = (form: FormData, name: string) =>
  String(form.get(name) ?? "");
export const hasProjectSource = (project: Project) =>
  Boolean(project.git_url || project.source_archive);
export function archiveFileError(file: File) {
  if (!/\.zip$/i.test(file.name) || file.size > 512 * 1024 * 1024)
    return "Choose a ZIP file no larger than 512 MiB.";
}
export function sourceRequest(
  form: FormData,
  fields: Record<string, unknown> = {},
) {
  if (form.get("source_kind") !== "zip")
    return { ...fields, ...sourceData(form) };
  const file = form.get("archive");
  if (!(file instanceof File) || !file.name) {
    if (form.get("existing_archive")) return fields;
    throw new Error("Choose a ZIP file.");
  }
  const error = archiveFileError(file);
  if (error) throw new Error(error);
  const body = new FormData();
  body.set("project", JSON.stringify(fields));
  body.set("archive", file);
  return body;
}
export function sourceData(form: FormData): {
  branch: string;
  git_url?: string;
  git_token?: string;
  github?: Project["github"] | null;
} {
  const branch = text(form, "branch");
  if (form.get("source_kind") === "github") {
    const choice = text(form, "github_repository");
    if (!choice && form.get("existing_github")) return { branch };
    if (!choice) throw new Error("Choose a GitHub repository.");
    const [integration_id, repository_id, repository]: [
      string,
      number,
      string,
    ] = JSON.parse(choice);
    return { branch, github: { integration_id, repository_id, repository } };
  }
  return {
    git_url: text(form, "git_url"),
    branch,
    ...(form.get("source_kind") === "manual" ? { github: null } : {}),
    ...(form.get("git_token") ? { git_token: text(form, "git_token") } : {}),
  };
}
