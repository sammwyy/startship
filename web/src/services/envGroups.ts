import { queryOptions } from "@tanstack/react-query";
import { request } from "./api";

export interface EnvGroup {
  id: string;
  name: string;
}

export interface EnvGroupDetail extends EnvGroup {
  keys: string[];
  affected: {
    project_id: string;
    project: string;
    environment_id: string;
    environment: string;
  }[];
}

export interface EnvironmentGroupView {
  available: EnvGroup[];
  linked: EnvGroup[];
  variables: {
    name: string;
    scope: "build" | "runtime";
    group_id?: string;
    group?: string;
    overridden: boolean;
  }[];
  can_link: boolean;
}

export interface DiffSide {
  value: string;
  secret: boolean;
}

export interface EnvironmentDiffRow {
  name: string;
  scope: "build" | "runtime";
  left: DiffSide | null;
  right: DiffSide | null;
  status: "different" | "missing_left" | "missing_right";
}

export function envGroupQuery<T>(path: string, workspace: string) {
  return queryOptions({
    queryKey: ["env-groups", workspace, path],
    queryFn: ({ signal }) => request<T>(path, undefined, "GET", signal),
  });
}
