import type { Container, Project, Release } from "../services/types";
import { busyRelease } from "./project";

export function projectHealth(
  project: Project,
  containers: Container[],
  latest?: Release,
): keyof typeof healthLabels {
  if (busyRelease(latest)) return "deploying";
  if (project.sleeping) return "sleeping";
  if (
    latest?.status === "failed" ||
    latest?.status === "unhealthy" ||
    containers.some((container) =>
      ["unhealthy", "exited", "dead", "restarting"].includes(
        container.status || "",
      ),
    )
  )
    return "attention";
  if (containers.some((container) => container.status === "running"))
    return "running";
  if (latest?.status === "running") return "running"; // Static releases have no runtime container.
  return "not-deployed";
}

export const healthLabels = {
  sleeping: "Sleeping",
  deploying: "Deploying",
  attention: "Needs attention",
  running: "Running",
  "not-deployed": "Not deployed",
};
