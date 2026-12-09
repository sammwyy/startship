import {
  useId,
  useLayoutEffect,
  useMemo,
  useState,
  type CSSProperties,
} from "react";
import { useQueries, type UseQueryResult } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import { Minus, ScanLine } from "lucide-react";
import { useDashboard } from "../../layouts/DashboardLayout";
import { queries } from "../../services/queries";
import {
  useConnections,
  useNetworks,
  useServices,
  useVolumes,
} from "../../services/services";
import {
  useLiveProjects,
  useLiveStatus,
  useLiveSubscription,
} from "../../providers/LiveProvider";
import { sortReleases } from "../../lib/project";
import {
  buildWorkspaceMap,
  connectedMapNodes,
  mapKey,
  mapKinds,
  mapNodeHeight,
  routeMapEdges,
  type MapEdge,
  type MapKind,
} from "../../lib/map";
import type { DomainRoute, Project } from "../../services/types";
import { Heading } from "../../components/Heading";
import { Empty, ErrorMessage, Loading } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { ProjectIcon } from "../../components/ProjectIcon";
import { EngineIcon } from "../../components/EngineIcon";
import { volumeSize } from "../../components/VolumesPanel";
import { useMapViewport } from "./useMapViewport";
import "./WorkspaceMapView.css";

type Node = {
  key: string;
  kind: MapKind;
  name: string;
  detail: string;
  status: string;
  to: string;
  engine?: string;
  project?: Project;
};
type Curve = ReturnType<typeof routeMapEdges>[number];
const isRunning = (status: string) =>
  ["running", "success", "active"].includes(status);
const kindInfo = {
  projects: { label: "Project", icon: "grid" },
  apps: { label: "App", icon: "app" },
  services: { label: "Service", icon: "database" },
  volumes: { label: "Volume", icon: "hard-drive" },
  networks: { label: "Network", icon: "share" },
  domains: { label: "Domain", icon: "globe" },
} satisfies Record<MapKind, { label: string; icon: string }>;

function combineProjectRoutes(results: UseQueryResult<DomainRoute[]>[]) {
  return {
    data: results.map((q) => q.data),
    error: results.find((q) => q.error)?.error,
    isPending: results.some((q) => q.isPending),
  };
}
const noProjects: Project[] = [];
const plural = (count: number, noun: string) =>
  `${count} ${noun}${count === 1 ? "" : "s"}`;

export function WorkspaceMapView() {
  const id = useParams().workspaceId!,
    { workspace } = useDashboard();
  const [projects, containers, releases, apps, domains] = useQueries({
    queries: [
      queries.projects(id),
      queries.containers(),
      queries.releases(),
      queries.recipeApps(id),
      queries.workspaceDomains(id),
    ],
  });
  const workspaceProjects = projects.data ?? noProjects;
  const projectRoutes = useQueries({
    queries: workspaceProjects.map((project) => queries.routes(project.id)),
    combine: combineProjectRoutes,
  });
  const services = useServices(id),
    volumes = useVolumes(id),
    connections = useConnections(id),
    networks = useNetworks(id);
  const liveError = useLiveSubscription({
    topic: "workspace",
    workspace_id: id,
  });
  const liveStatus = useLiveStatus();
  const appsLiveError = useLiveSubscription({
    topic: "recipe_apps",
    workspace_id: id,
  });
  const domainsLiveError = useLiveSubscription({
    topic: "domain_grants",
    workspace_id: id,
  });
  useLiveProjects(workspaceProjects.map((p) => p.id));
  const graph = useMemo(
    () =>
      buildWorkspaceMap(
        workspaceProjects,
        services.data?.services || [],
        volumes.data?.volumes || [],
        connections.data?.connections || [],
        {
          apps: apps.data?.apps,
          networks: networks.data?.networks,
          domains: domains.data?.domains,
          projectRoutes: workspaceProjects.map((p, i) => ({
            projectId: p.id,
            routes: projectRoutes.data[i] ?? [],
          })),
        },
      ),
    [
      workspaceProjects,
      services.data,
      volumes.data,
      connections.data,
      apps.data,
      networks.data,
      domains.data,
      projectRoutes.data,
    ],
  );
  const columns = useMemo(() => {
    const sorted = sortReleases(releases.data || []);
    const projectNodes: Node[] = graph.projects.map((p) => {
      const owned = (containers.data || []).filter(
        (c) => c.project_id === p.id && c.active_deployment,
      );
      const status =
        sorted.find((r) => r.project_id === p.id)?.status ||
        (owned.some((c) => c.status === "running") ? "running" : "idle");
      return {
        key: mapKey("projects", p.id),
        kind: "projects",
        name: p.name,
        detail: plural(owned.length, "container"),
        status,
        to: `/project/${p.id}`,
        project: p,
      };
    });
    const serviceNodes: Node[] = graph.services.map((s) => ({
      key: mapKey("services", s.id),
      kind: "services",
      name: s.name,
      detail: `${s.engine} · ${s.version}`,
      status: s.status,
      engine: s.engine,
      to: `/workspace/${id}/services/${s.id}`,
    }));
    const volumeNodes: Node[] = graph.volumes.map((v) => {
      const owners = [
        ...projectNodes.filter(
          (p) => p.key === mapKey("projects", v.project_id),
        ),
        ...serviceNodes.filter((s) =>
          graph.edges.some(
            (e) => e.from === s.key && e.to === mapKey("volumes", v.id),
          ),
        ),
      ];
      return {
        key: mapKey("volumes", v.id),
        kind: "volumes",
        name: v.name,
        detail: [
          v.project_id && v.mount_path,
          v.size_updated ? volumeSize(v.size_bytes) : "Size pending",
        ]
          .filter(Boolean)
          .join(" · "),
        status: owners.some((n) => isRunning(n.status))
          ? "running"
          : owners.length
            ? "attached"
            : "unattached",
        to: `/workspace/${id}/volumes`,
      };
    });
    const networkMembers = new Map<string, number>();
    const domainSources = new Map<string, string>();
    for (const { from, to } of graph.edges) {
      if (to.startsWith("networks:"))
        networkMembers.set(to, (networkMembers.get(to) ?? 0) + 1);
      if (to.startsWith("domains:") && !domainSources.has(to))
        domainSources.set(to, from);
    }
    return {
      projects: projectNodes,
      apps: graph.apps.map((app): Node => ({
        key: mapKey("apps", app.id),
        kind: "apps",
        name: app.name,
        detail: app.recipe.name,
        status: app.status || (app.running ? "running" : "stopped"),
        to: `/workspace/${id}/apps/${app.id}`,
      })),
      services: serviceNodes,
      volumes: volumeNodes,
      networks: graph.networks.map((network): Node => {
        const key = mapKey("networks", network.id);
        return {
          key,
          kind: "networks",
          name: network.name,
          detail: plural(networkMembers.get(key) ?? 0, "visible member"),
          status: network.members?.length ? "configured" : "no members",
          to: `/workspace/${id}/networks`,
        };
      }),
      domains: graph.domains.map((domain): Node => {
        const key = mapKey("domains", domain.name);
        const source = domainSources.get(key);
        let to = `/workspace/${id}/domains`;
        if (!domain.registered && source) {
          if (source.startsWith("projects:"))
            to = `/project/${source.slice(9)}/domains`;
          else if (source.startsWith("apps:"))
            to = `/workspace/${id}/apps/${source.slice(5)}`;
        }
        return {
          key,
          kind: "domains",
          name: domain.name,
          detail: plural(domain.routes, "visible route"),
          status: domain.routes ? "routed" : "registered",
          to,
        };
      }),
    };
  }, [graph, containers.data, releases.data, id]);
  const nodes = useMemo(
    () => mapKinds.flatMap((kind) => columns[kind]),
    [columns],
  );
  const displayedKinds = mapKinds.filter(
    (kind) =>
      columns[kind].length ||
      (kind === "services" && graph.serviceSlots.length),
  );
  const pending = [
    projects,
    containers,
    releases,
    services,
    volumes,
    connections,
    networks,
    apps,
    domains,
    projectRoutes,
  ].some((q) => q.isPending);
  const enabled = !pending && nodes.length > 0;
  const [compact, setCompact] = useState(false);
  const [forceCanvas, setForceCanvas] = useState(false);
  const verticalLayout = compact && !forceCanvas;
  const {
    board,
    viewport,
    sheet,
    size,
    zoom,
    canZoomIn,
    canZoomOut,
    zoomIn,
    zoomOut,
    reset,
    focusNode,
    dragging,
    pan,
  } = useMapViewport(verticalLayout, enabled);
  const [curves, setCurves] = useState<Curve[]>([]);
  const [hovered, setHovered] = useState<string | null>(null),
    [focused, setFocused] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const [searchOpen, setSearchOpen] = useState(false);
  const searchResultsId = useId();
  const active = focused || hovered;
  const connected = useMemo(
    () => (active ? connectedMapNodes(active, graph.edges) : null),
    [active, graph.edges],
  );
  const connectionLabels = useMemo(() => {
    const labels = new Map<string, Set<string>>();
    for (const edge of graph.edges) {
      if (!edge.label) continue;
      for (const key of [edge.from, edge.to]) {
        if (!labels.has(key)) labels.set(key, new Set());
        labels.get(key)!.add(edge.label);
      }
    }
    return new Map(
      [...labels].map(([key, values]) => [
        key,
        ` · Connections: ${[...values].join(", ")}`,
      ]),
    );
  }, [graph.edges]);
  const searchTerm = search.trim().toLowerCase();
  const results = useMemo(() => {
    if (!searchTerm) return [];
    const terms = searchTerm.split(/\s+/);
    return nodes
      .filter((node) => {
        const text = [
          node.kind,
          kindInfo[node.kind].label,
          node.name,
          node.detail,
          node.status,
          connectionLabels.get(node.key),
        ]
          .join(" ")
          .toLowerCase();
        return terms.every((term) => text.includes(term));
      })
      .sort(
        (a, b) =>
          Number(b.name.toLowerCase().startsWith(searchTerm)) -
          Number(a.name.toLowerCase().startsWith(searchTerm)),
      );
  }, [searchTerm, nodes, connectionLabels]);
  const resultKeys = new Set(results.map(({ key }) => key));
  const jumpTo = (key: string) => {
    const node = Array.from(
      board.current?.querySelectorAll<HTMLElement>("[data-map-node]") ?? [],
    ).find((element) => element.dataset.mapNode === key);
    if (!node) return;
    setSearchOpen(false);
    focusNode(node);
  };
  useLayoutEffect(() => {
    const element = board.current;
    if (!element) return;
    const measure = () => {
      const bounds = element.getBoundingClientRect();
      const narrow =
        getComputedStyle(element).getPropertyValue("--map-vertical").trim() ===
        "1";
      setCompact(narrow);
      if (narrow && !forceCanvas) {
        setCurves([]);
        return;
      }
      const scale = bounds.width / element.offsetWidth || 1;
      const boxes = new Map(
        Array.from(element.querySelectorAll<HTMLElement>("[data-map-key]")).map(
          (node) => {
            const rect = node.getBoundingClientRect();
            return [
              node.dataset.mapKey!,
              {
                x: (rect.left - bounds.left) / scale,
                y: (rect.top - bounds.top) / scale,
                width: rect.width / scale,
                height: rect.height / scale,
              },
            ] as const;
          },
        ),
      );
      setCurves(routeMapEdges(graph.edges, boxes));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    if (viewport.current) observer.observe(viewport.current);
    element
      .querySelectorAll("[data-map-key]")
      .forEach((node) => observer.observe(node));
    return () => observer.disconnect();
  }, [board, viewport, enabled, graph, columns, verticalLayout, forceCanvas]);
  const error =
    projects.error ||
    containers.error ||
    releases.error ||
    services.error ||
    volumes.error ||
    connections.error ||
    networks.error ||
    apps.error ||
    domains.error ||
    projectRoutes.error ||
    liveError ||
    services.liveError ||
    volumes.liveError ||
    connections.liveError ||
    networks.liveError ||
    appsLiveError ||
    domainsLiveError;
  const nodeByKey = new Map(nodes.map((node) => [node.key, node]));
  const card = (node: Node, alias?: string) => (
    <Link
      data-map-key={verticalLayout ? undefined : node.key}
      data-map-node={node.key}
      key={node.key}
      to={node.to}
      style={
        verticalLayout
          ? undefined
          : { minHeight: mapNodeHeight(node.key, graph.edges) }
      }
      className={`map-node ${(results.length ? !resultKeys.has(node.key) : !verticalLayout && connected && !connected.has(node.key)) ? "is-dimmed" : ""} ${!verticalLayout && connected?.has(node.key) ? "is-connected" : ""} ${resultKeys.has(node.key) ? "is-match" : ""}`}
      onMouseEnter={() => setHovered(node.key)}
      onMouseLeave={() => setHovered(null)}
      onFocus={() => setFocused(node.key)}
      onBlur={() => setFocused(null)}
      title={`${alias ? alias + " → " : ""}${node.name} · ${node.detail} · ${node.status}${connectionLabels.get(node.key) || ""}`}
      aria-label={`${alias ? alias + " → " : ""}${node.name} ${node.detail} ${node.status} · ${kindInfo[node.kind].label}${connectionLabels.get(node.key) || ""}`}
    >
      {node.project ? (
        <ProjectIcon project={node.project} className="map-node-icon" />
      ) : node.engine ? (
        <EngineIcon engine={node.engine} />
      ) : (
        <span className="map-node-icon">
          <Icon name={kindInfo[node.kind].icon} />
        </span>
      )}
      <span className="map-node-copy">
        <strong title={alias ? `${alias} → ${node.name}` : node.name}>
          {alias && <span className="map-tree-alias">{alias} → </span>}
          {node.name}
        </strong>
        <small>
          <span>{node.detail}</span>
        </small>
        <small className="map-node-indicators">
          <span>{kindInfo[node.kind].label}</span>
          <span className="map-node-status">· {node.status}</span>
        </small>
      </span>
    </Link>
  );
  const outgoing = useMemo(() => {
    const result = new Map<string, MapEdge[]>();
    for (const edge of graph.edges) {
      const children = result.get(edge.from) ?? [];
      children.push(edge);
      result.set(edge.from, children);
    }
    return result;
  }, [graph.edges]);
  const children = (key: string) => outgoing.get(key) ?? [];
  const branch = (
    key: string,
    alias: string | undefined,
    seen: Set<string>,
  ) => {
    const node = nodeByKey.get(key);
    if (!node) return null;
    const descendants = seen.has(key) ? [] : children(key);
    seen.add(key);
    return (
      <li key={key}>
        {card(node, alias)}
        {descendants.length > 0 && (
          <ul>
            {descendants.map((edge) => branch(edge.to, edge.label, seen))}
          </ul>
        )}
      </li>
    );
  };
  const supplementalTrees: { title: string; roots: Node[] }[] = [
    { title: "Connected resources", roots: [] },
    { title: "Not connected", roots: [] },
  ];
  const trees = [...columns.projects];
  const branches = (key: string) => {
    const seen = new Set([key]);
    return children(key).map((edge) => branch(edge.to, edge.label, seen));
  };
  if (verticalLayout) {
    const shown = new Set<string>();
    const mark = (start: string) => {
      if (shown.has(start)) return;
      const queue = [start];
      shown.add(start);
      for (const key of queue) {
        for (const { to } of children(key)) {
          if (shown.has(to)) continue;
          shown.add(to);
          queue.push(to);
        }
      }
    };
    columns.projects.forEach((project) => mark(project.key));
    for (const app of columns.apps) {
      if (shown.has(app.key)) continue;
      trees.push(app);
      mark(app.key);
    }
    const reachable = connectedMapNodes(
      trees.map((node) => node.key),
      graph.edges,
    );
    const incoming = new Set(graph.edges.map(({ to }) => to));
    for (const group of [
      nodes.filter((node) => !incoming.has(node.key)),
      nodes,
    ]) {
      for (const node of group) {
        if (shown.has(node.key)) continue;
        supplementalTrees[reachable.has(node.key) ? 0 : 1].roots.push(node);
        mark(node.key);
      }
    }
  }
  return (
    <div className="workspace-map">
      <Heading
        title="Map"
        kicker={workspace?.name}
        subtitle="Explore your workloads, data, and the networks and domains that connect them."
      />
      <ErrorMessage error={error} />
      {pending ? (
        <Loading />
      ) : !nodes.length ? (
        !error && (
          <Empty title="Your workspace, connected">
            Projects, apps, services, volumes, networks and domains will appear
            here as you create them.
          </Empty>
        )
      ) : (
        <>
          <div className="map-meta">
            <span>
              {displayedKinds
                .map((kind) =>
                  plural(
                    columns[kind].length,
                    kindInfo[kind].label.toLowerCase(),
                  ),
                )
                .join(" · ")}
            </span>
            {liveStatus !== "connected" && (
              <span>
                {liveStatus === "disconnected"
                  ? "Updates disconnected"
                  : "Connecting…"}
              </span>
            )}
          </div>
          <div className="map-toolbar">
            <form
              className="map-search"
              role="search"
              onFocus={() => setSearchOpen(true)}
              onBlur={(event) => {
                if (!event.currentTarget.contains(event.relatedTarget))
                  setSearchOpen(false);
              }}
              onSubmit={(event) => {
                event.preventDefault();
                if (results.length) jumpTo(results[0].key);
              }}
            >
              <div className="map-search-field">
                <Icon name="search" />
                <input
                  type="search"
                  aria-label="Search map resources"
                  aria-controls={
                    searchOpen && searchTerm ? searchResultsId : undefined
                  }
                  placeholder="Search map resources…"
                  value={search}
                  onChange={(event) => {
                    setSearch(event.target.value);
                    setSearchOpen(true);
                  }}
                  onKeyDown={(event) => {
                    if (event.key === "Escape") setSearch("");
                  }}
                />
                {searchTerm && (
                  <span className="map-search-count" aria-live="polite">
                    {results.length}{" "}
                    {results.length === 1 ? "match" : "matches"}
                  </span>
                )}
              </div>
              {searchOpen && searchTerm && (
                <div className="map-search-results" id={searchResultsId}>
                  {results.length ? (
                    <ul aria-label="Map search results">
                      {results.map((node) => (
                        <li key={node.key}>
                          <button
                            type="button"
                            onClick={() => jumpTo(node.key)}
                          >
                            <Icon name={kindInfo[node.kind].icon} />
                            <span>{node.name}</span>
                            <small>{kindInfo[node.kind].label}</small>
                          </button>
                        </li>
                      ))}
                    </ul>
                  ) : (
                    <p>No resources match your search.</p>
                  )}
                </div>
              )}
            </form>
            <div className="map-controls">
              <button
                type="button"
                className="map-layout-switch"
                hidden={!compact}
                onClick={() => setForceCanvas(!forceCanvas)}
              >
                {forceCanvas ? "Show list" : "Show canvas"}
              </button>
              {!verticalLayout && (
                <div
                  className="map-zoom"
                  role="group"
                  aria-label="Map navigation"
                >
                  <button
                    type="button"
                    onClick={zoomOut}
                    disabled={!canZoomOut}
                    aria-label="Zoom out"
                    title="Zoom out"
                  >
                    <Minus aria-hidden="true" />
                  </button>
                  <output aria-label="Map zoom">
                    {Math.round(zoom * 100)}%
                  </output>
                  <button
                    type="button"
                    onClick={zoomIn}
                    disabled={!canZoomIn}
                    aria-label="Zoom in"
                    title="Zoom in"
                  >
                    <Icon name="plus" />
                  </button>
                  <button
                    type="button"
                    className="map-reset"
                    onClick={reset}
                    aria-label="Recenter map"
                    title="Recenter map"
                  >
                    <ScanLine aria-hidden="true" />
                  </button>
                </div>
              )}
            </div>
          </div>
          <div
            className={`map-viewport ${verticalLayout ? "is-list" : "is-canvas"} ${dragging ? "is-dragging" : ""}`}
            ref={viewport}
            style={
              { "--map-board-height": `${size.height}px` } as CSSProperties
            }
            {...pan}
          >
            <div
              className="map-sheet"
              ref={sheet}
              style={
                !verticalLayout
                  ? { width: size.width * zoom, height: size.height * zoom }
                  : undefined
              }
            >
              <div
                className="map-board"
                ref={board}
                style={
                  !verticalLayout
                    ? {
                        gridTemplateColumns: `repeat(${displayedKinds.length}, minmax(0, 1fr))`,
                        width: `max(calc(100cqw - 2px), ${displayedKinds.length * 180 + (displayedKinds.length - 1) * 160 + 36}px)`,
                        paddingRight:
                          displayedKinds.length === 1 && graph.edges.length
                            ? 160
                            : undefined,
                        transform: `scale(${zoom})`,
                      }
                    : undefined
                }
              >
                {verticalLayout ? (
                  <div className="map-tree">
                    {trees.map((project) => (
                      <section
                        key={project.key}
                        aria-label={project.name}
                        className="map-tree-project"
                      >
                        {card(project)}
                        {children(project.key).length ? (
                          <ul>{branches(project.key)}</ul>
                        ) : (
                          <p className="map-tree-empty">No connections yet</p>
                        )}
                      </section>
                    ))}
                    {supplementalTrees.map(
                      ({ title, roots }) =>
                        roots.length > 0 && (
                          <section
                            key={title}
                            aria-label={title}
                            className="map-tree-group"
                          >
                            <h2>
                              {title} <span>{roots.length}</span>
                            </h2>
                            <ul>
                              {roots.map((node) =>
                                branch(node.key, undefined, new Set()),
                              )}
                            </ul>
                          </section>
                        ),
                    )}
                  </div>
                ) : (
                  <>
                    <svg className="map-edges" aria-hidden="true">
                      {curves.map((edge, i) => {
                        const live = [edge.from, edge.to].every((key) =>
                          isRunning(nodeByKey.get(key)?.status || ""),
                        );
                        const dim = results.length
                          ? !resultKeys.has(edge.from) &&
                            !resultKeys.has(edge.to)
                          : connected && !connected.has(edge.from);
                        return (
                          <g
                            key={i}
                            className={`${live ? "is-live" : ""} ${dim ? "is-dimmed" : ""}`}
                          >
                            <path d={edge.d} />
                            <circle
                              cx={edge.source.x}
                              cy={edge.source.y}
                              r="2.5"
                            />
                            <circle
                              cx={edge.target.x}
                              cy={edge.target.y}
                              r="2.5"
                            />
                            {edge.label && edge.placement && (
                              <g
                                className="map-edge-label"
                                transform={`translate(${edge.placement.x},${edge.placement.y})`}
                              >
                                <title>{edge.label}</title>
                                <rect
                                  x={-edge.placement.width / 2}
                                  y="-9"
                                  width={edge.placement.width}
                                  height="18"
                                  rx="9"
                                />
                                <text
                                  textAnchor="middle"
                                  dominantBaseline="central"
                                >
                                  {edge.label.length > 18
                                    ? `${edge.label.slice(0, 17)}…`
                                    : edge.label}
                                </text>
                              </g>
                            )}
                          </g>
                        );
                      })}
                    </svg>
                    {displayedKinds.map((kind) => (
                      <section
                        className="map-column"
                        key={kind}
                        aria-label={kind}
                      >
                        <h2>
                          {kind}
                          <span>{columns[kind].length}</span>
                        </h2>
                        <div className="map-node-list">
                          {kind === "services"
                            ? graph.serviceSlots.map((slot) =>
                                slot.lane ? (
                                  <div
                                    key={slot.key}
                                    data-map-key={slot.key}
                                    className="map-lane"
                                    aria-hidden="true"
                                  />
                                ) : (
                                  card(nodeByKey.get(slot.key)!)
                                ),
                              )
                            : columns[kind].map((node) => card(node))}
                        </div>
                      </section>
                    ))}
                  </>
                )}
              </div>
            </div>
          </div>
          {!verticalLayout && (
            <p className="map-hint">
              Drag to pan · Scroll to zoom · Hover or focus to trace connections
            </p>
          )}
        </>
      )}
    </div>
  );
}
