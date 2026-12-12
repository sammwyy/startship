import {
  Outlet,
  useOutletContext,
  useParams,
  useSearchParams,
} from "react-router-dom";
import {
  useQuery,
  useQueryClient,
  useSuspenseQueries,
} from "@tanstack/react-query";
import { useState } from "react";
import { queries } from "../services/queries";
import { busyRelease, sortReleases } from "../lib/project";
import { useLiveSubscription } from "../providers/LiveProvider";
import type {
  Container,
  DomainRoute,
  Project,
  Preview,
  Release,
  DeploymentEnvironment,
  ProjectStrategy,
} from "../services/types";

interface ProjectContext {
  project: Project;
  previews: Preview[];
  containers: Container[];
  productionContainers: Container[];
  releases: Release[];
  routes: DomainRoute[];
  environments: DeploymentEnvironment[];
  environmentsPending: boolean;
  environment?: DeploymentEnvironment;
  setEnvironment: (id: string) => void;
  strategy?: ProjectStrategy;
  refresh: () => Promise<void>;
}
export const useProject = () => useOutletContext<ProjectContext>();
export function ProjectLayout() {
  const id = useParams().projectId!,
    client = useQueryClient();
  useLiveSubscription({ topic: "project", project_id: id });
  useLiveSubscription({ topic: "environments", project_id: id });
  const { data: environments = [], isPending: environmentsPending } = useQuery(
    queries.environments(id),
  );
  const { data: strategy } = useQuery(queries.strategy(id));
  const [selected, setSelected] = useState<{ project: string; id: string }>();
  const [search, setSearch] = useSearchParams();
  const linkedEnvironment = search.get("environment");
  const environment =
    environments.find((env) => env.id === linkedEnvironment) ??
    environments.find(
      (env) => selected?.project === id && env.id === selected.id,
    ) ??
    environments.find((env) => env.production) ??
    environments[0];
  const [
    { data: project },
    { data: allContainers },
    { data: rawReleases },
    { data: allRoutes },
    { data: previews },
  ] = useSuspenseQueries({
    queries: [
      queries.project(id),
      queries.containers(id),
      queries.releases(id),
      queries.routes(id),
      queries.previews(id),
    ],
  });
  const belongs = (item: { environment_id?: string; preview_id?: string }) =>
    environment?.kind === "preview"
      ? item.preview_id === environment.id
      : environment && !environment.production
        ? item.environment_id === environment.id
        : !item.preview_id &&
          (!item.environment_id || item.environment_id === environment?.id);
  const releases = sortReleases(rawReleases.filter(belongs));
  const targetContainers = allContainers.filter(belongs);
  const routes = allRoutes.filter(belongs);
  const containers = targetContainers.some((c) => c.active_deployment)
    ? targetContainers.filter(
        (c) =>
          c.active_deployment ||
          (busyRelease(releases[0]) && c.release_id === releases[0].id),
      )
    : targetContainers;
  const refresh = async () => {
    await client.invalidateQueries();
  };
  return (
    <Outlet
      context={
        {
          project,
          previews,
          containers,
          productionContainers: allContainers.filter((c) => !c.environment_id),
          releases,
          routes,
          environments,
          environmentsPending,
          environment,
          setEnvironment: (env) => {
            setSelected({ project: id, id: env });
            if (linkedEnvironment) {
              const next = new URLSearchParams(search);
              next.set("environment", env);
              setSearch(next, { replace: true });
            }
          },
          strategy,
          refresh,
        } satisfies ProjectContext
      }
    />
  );
}
