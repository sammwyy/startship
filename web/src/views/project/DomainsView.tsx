import { useEffect, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { remove, request } from "../../services/api";
import type {
  DomainRoute,
  EligibleDomain,
  WorkspaceDomain,
} from "../../services/types";
import { ProjectHeading } from "../../components/ProjectHeading";
import { RouteEditor } from "../../components/RouteEditor";
import { Icon } from "../../components/Icon";
import { useDashboard } from "../../layouts/DashboardLayout";
import { useCertificates } from "../../services/certificates";
import { ErrorMessage } from "../../components/ui";
import { RoutingRulesPanel } from "./RoutingRulesPanel";

function eligibleOptions(entries: EligibleDomain[]): WorkspaceDomain[] {
  const result = new Map<string, WorkspaceDomain>();
  function add(name: string, wildcard: boolean) {
    const previous = result.get(name);
    result.set(name, {
      id: name,
      name,
      routes: 0,
      apex: !wildcard || !!previous?.apex,
      subdomains: wildcard || !!previous?.subdomains,
    });
  }
  for (const entry of entries) {
    if (entry.policy !== "restricted") {
      add(entry.name, entry.coverage === "descendants");
    } else {
      for (const grant of entry.grants ?? []) {
        add(grant.pattern.replace(/^\*\./, ""), grant.pattern_kind !== "host");
      }
    }
  }
  return [...result.values()];
}

export function DomainsView() {
  const [search] = useSearchParams();
  const { environment, environmentsPending, project } = useProject();
  const routing = search.get("tab") === "routing-rules";
  const navigation = (
    <nav
      className="settings-navigation scoped-activity-tabs"
      aria-label="Domains"
    >
      {[false, true].map((value) => {
        const params = new URLSearchParams(search);
        if (value) params.set("tab", "routing-rules");
        else params.delete("tab");
        return (
          <Link
            key={String(value)}
            to={{ search: params.toString() }}
            aria-current={routing === value ? "page" : undefined}
          >
            {value ? "Routing Rules" : "Domains"}
          </Link>
        );
      })}
    </nav>
  );
  if (!routing) return <DomainRoutes navigation={navigation} />;
  return (
    <>
      <ProjectHeading title="Domains" />
      {navigation}
      {environment ? (
        <RoutingRulesPanel
          key={environment.id}
          projectId={project.id}
          environment={environment}
        />
      ) : (
        <p className="note">
          {environmentsPending
            ? "Loading environments…"
            : "No environment is available."}
        </p>
      )}
    </>
  );
}

function DomainRoutes({ navigation }: { navigation: ReactNode }) {
  const { project, environment, containers, routes, refresh } = useProject(),
    { user, can } = useSession(),
    ui = useUI();
  const [editState, setEditor] = useState<{
    route?: DomainRoute;
    domains: WorkspaceDomain[];
    environmentId?: string;
  }>();
  const editor =
    editState?.environmentId === environment?.id ? editState : undefined;
  const [loading, setLoading] = useState(false);
  const { workspace } = useDashboard();
  const certificateAccess =
    !!user?.platform_admin ||
    (!!workspace && can("workspace.domains", workspace));
  const certificates = useCertificates(project.workspace_id, certificateAccess);
  const client = useQueryClient();
  useEffect(() => {
    if (certificates.data)
      void client.invalidateQueries({
        queryKey: [`routes?project_id=${project.id}`],
      });
  }, [certificates.data, client, project.id]);
  const editable = can("domains.manage", project);
  const targetPath = environment
    ? `projects/${project.id}/environments/${environment.id}`
    : `projects/${project.id}`;
  const routesPath = environment ? `${targetPath}/routes` : "routes";
  async function edit(route?: DomainRoute) {
    setLoading(true);
    try {
      const entries = await request<EligibleDomain[]>(
        `${targetPath}/eligible-domains`,
      );
      setEditor({
        route,
        domains: eligibleOptions(entries),
        environmentId: environment?.id,
      });
    } finally {
      setLoading(false);
    }
  }
  return (
    <>
      <ProjectHeading
        title="Domains"
        actions={
          <button
            className="primary"
            disabled={
              !editable ||
              environment?.kind === "preview" ||
              !containers.length ||
              loading ||
              !!editor
            }
            onClick={() => ui.run(() => edit())}
          >
            <Icon name="plus" />
            {loading ? "Loading…" : "Connect domain"}
          </button>
        }
      />
      {navigation}
      <ErrorMessage error={certificates.error || certificates.liveError} />
      {editor && (
        <>
          {!editor.domains.length && !user?.platform_admin && (
            <p className="note">
              No hostname is delegated to this project. Ask a workspace domain
              manager for access in{" "}
              <Link to={`/workspace/${project.workspace_id}/domains`}>
                Workspace Domains
              </Link>
              .
            </p>
          )}
          <RouteEditor
            key={editor.route?.id || "new"}
            containers={containers}
            domains={editor.domains}
            admin={user?.platform_admin}
            route={editor.route}
            certificates={certificates.data?.certificates}
            workspaceId={project.workspace_id}
            certificatesAvailable={
              certificateAccess && !!certificates.data && !certificates.error
            }
            onCancel={() => setEditor(undefined)}
            onSave={async (data) => {
              await request(
                `${routesPath}${editor.route ? `/${editor.route.id}` : ""}`,
                { ...data, project_id: project.id },
                editor.route ? "PATCH" : "POST",
              );
              await refresh();
              setEditor(undefined);
              ui.notify("Route saved");
            }}
          />
        </>
      )}
      {!!routes.length && (
        <div className="panel domain-routes">
          <div className="domain-route-labels">
            <span>Public address</span>
            <span>Destination</span>
          </div>
          {routes.map((route) => {
            const target = containers.find(
              (c) => c.id === (route.container_id || route.app_id),
            );
            return (
              <div className="domain-route" key={route.id}>
                <div className="domain-route-address">
                  <span className="card-icon">
                    <Icon
                      name={
                        route.url?.startsWith("https://") ? "lock" : "globe"
                      }
                    />
                  </span>
                  <div>
                    <a
                      href={
                        route.url && /^https?:\/\//.test(route.url)
                          ? route.url
                          : undefined
                      }
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      {route.url?.startsWith("https://") && (
                        <span className="small muted">https://</span>
                      )}
                      {route.host}
                      <span className="muted">{route.path_prefix}</span>
                      <Icon name="arrow" />
                    </a>
                    <span className="small muted">
                      {route.strip_prefix
                        ? "Path prefix removed"
                        : "Original path forwarded"}
                    </span>
                  </div>
                </div>
                <div className="domain-route-target">
                  <Icon name="next" />
                  <span>
                    <Icon name="box" />
                    {target?.name || "Container unavailable"}
                    <strong>:{route.port || target?.port || "—"}</strong>
                  </span>
                </div>
                <div className="domain-route-actions">
                  <button
                    disabled={!editable || loading}
                    aria-label={`Edit ${route.host}${route.path_prefix}`}
                    onClick={() => ui.run(() => edit(route))}
                  >
                    Edit
                  </button>
                  <button
                    disabled={!editable}
                    aria-label={`Disconnect ${route.host}${route.path_prefix}`}
                    onClick={() =>
                      ui.dialog({
                        title: "Disconnect domain",
                        description: `Disconnect ${route.host}${route.path_prefix}? The container will keep running.`,
                        submit: "Disconnect",
                        onSubmit: async () => {
                          await remove(`${routesPath}/${route.id}`);
                          if (editor?.route?.id === route.id)
                            setEditor(undefined);
                          await refresh();
                        },
                      })
                    }
                  >
                    <Icon name="trash" />
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}
      {!routes.length && !editor && (
        <div className="panel route-empty">
          <span className="card-icon">
            <Icon name="globe" />
          </span>
          <h3>
            {containers.length
              ? "Give your project an address"
              : "Deploy before connecting a domain"}
          </h3>
          <p className="muted">
            {containers.length
              ? "Connect a hostname and path. We’ll forward requests to the right container and port."
              : "Your first deployment detects the containers you can route traffic to."}
          </p>
          {!containers.length && (
            <Link
              className="text-link"
              to={`/project/${project.id}/deployments`}
            >
              Go to deployments <Icon name="next" />
            </Link>
          )}
        </div>
      )}
      {!!routes.length && (
        <p className="note">
          Routes with a longer matching path take priority. Use the same
          hostname with different paths to reach different containers.
        </p>
      )}
    </>
  );
}
