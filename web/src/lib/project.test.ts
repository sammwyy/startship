import { describe, expect, it } from "vitest";
import {
  busyRelease,
  environmentData,
  projectSections,
  projectSummary,
  sortReleases,
  sourceData,
  sourceRequest,
} from "./project";
import type { Container, Release } from "../services/types";

describe("project configuration", () => {
  it("uploads a ZIP as multipart with project metadata and rejects other files", () => {
    const form = new FormData();
    form.set("source_kind", "zip");
    const file = new File(["content"], "site.zip");
    form.set("archive", file);
    const body = sourceRequest(form, { name: "Website" }) as FormData;
    expect([...body.keys()]).toEqual(["project", "archive"]);
    expect(body.get("project")).toBe('{"name":"Website"}');
    expect(body.get("archive")).toBe(file);
    form.set("archive", new File(["content"], "site.tar"));
    expect(() => sourceRequest(form)).toThrow("Choose a ZIP file");
  });
  it("keeps project-centred sidebar sections without user-managed apps", () => {
    expect(projectSections.map(([key]) => key)).toEqual([
      "overview",
      "deployments",
      "logs",
      "containers",
      "connections",
      "volumes",
      "traffic",
      "requests",
      "uptime",
      "cron",
      "domains",
      "source",
      "pipeline",
      "environment",
      "settings",
    ]);
  });
  it("parses environment values without losing equals signs or whitespace", () => {
    expect(environmentData("TOKEN=a=b\n#comment\nNAME= hello \n")).toEqual({
      TOKEN: "a=b",
      NAME: " hello ",
    });
    expect(() => environmentData("BAD NAME=value")).toThrow("KEY=VALUE");
    expect(() => environmentData("NO_SEPARATOR")).toThrow("KEY=VALUE");
  });
  it("does not let environment names mutate the object prototype", () => {
    const env = environmentData("__proto__=value");
    expect(Object.getPrototypeOf(env)).toBeNull();
    expect(env.__proto__).toBe("value");
  });
  it("leaves stored repository credentials alone when no replacement is entered", () => {
    const form = new FormData();
    form.set("git_url", "file:///repository");
    form.set("branch", "main");
    expect(sourceData(form)).toEqual({
      git_url: "file:///repository",
      branch: "main",
    });
    form.set("git_token", "replacement");
    expect(sourceData(form).git_token).toBe("replacement");
  });
  it("counts running containers live and sorts releases without mutating cached data", () => {
    expect(
      projectSummary(
        [{ status: "running" }, { status: "failed" }] as Container[],
        [{}],
      ),
    ).toBe("2 containers · 1 running · 1 domain route");
    const releases = [
      { id: "old", created: "2026-01-01", status: "running" },
      { id: "new", created: "2026-01-02", status: "building" },
    ] as Release[];
    expect(sortReleases(releases)[0].id).toBe("new");
    expect(releases[0].id).toBe("old");
    expect(busyRelease(releases[1])).toBe(true);
    expect(busyRelease(releases[0])).toBe(false);
    expect(busyRelease({ ...releases[0], status: "activating" })).toBe(true);
  });
  it("selects an installation repository and preserves an existing connection without a new selection", () => {
    const form = new FormData();
    form.set("source_kind", "github");
    form.set("branch", "trunk");
    expect(() => sourceData(form)).toThrow("Choose a GitHub repository");
    form.set("existing_github", "true");
    expect(sourceData(form)).toEqual({ branch: "trunk" });
    form.set(
      "github_repository",
      JSON.stringify(["integration-3", 56, "org/private"]),
    );
    expect(sourceData(form)).toEqual({
      branch: "trunk",
      github: {
        integration_id: "integration-3",
        repository_id: 56,
        repository: "org/private",
      },
    });
    form.set("source_kind", "manual");
    form.set("git_url", "https://example.com/repo");
    expect(sourceData(form)).toEqual({
      branch: "trunk",
      github: null,
      git_url: "https://example.com/repo",
    });
  });
  it("describes sleeping projects without reporting their stopped containers as running", () => {
    expect(
      projectSummary([{ status: "running" }] as Container[], [{}], true),
    ).toBe("1 container · sleeping · 1 domain route");
    expect(projectSummary([], [], true)).toBe(
      "0 containers · sleeping · 0 domain routes",
    );
    expect(projectSummary([], [])).toBe(
      "0 containers · 0 running · 0 domain routes",
    );
  });
});
