import { describe, expect, it } from "vitest";
import { projectHealth } from "./projectHealth";
import type { Container, Project, Release } from "../services/types";

const project = { id: "web", name: "Web" } as Project;
const release = (status: string) => ({ status }) as Release;
const container = (status: string) => ({ status }) as Container;

describe("project directory health", () => {
  it("surfaces a failed rollout even when the previous release is running", () => {
    expect(
      projectHealth(project, [container("running")], release("failed")),
    ).toBe("attention");
  });
  it("does not confuse sleeping projects with broken runtimes", () => {
    expect(
      projectHealth(
        { ...project, sleeping: true },
        [container("exited")],
        release("running"),
      ),
    ).toBe("sleeping");
  });
  it("recognizes healthy static releases without containers", () => {
    expect(projectHealth(project, [], release("running"))).toBe("running");
    expect(projectHealth(project, [])).toBe("not-deployed");
  });
  it("shows in-flight releases instead of stale runtime health", () => {
    expect(
      projectHealth(project, [container("exited")], release("activating")),
    ).toBe("deploying");
  });
});
