import type { RecipeApp } from "../services/recipeApps";
import type {
  Connection,
  DomainRoute,
  Endpoint,
  Project,
  Service,
  Volume,
  WorkspaceDomain,
  WorkspaceNetwork,
} from "../services/types";

export const mapKinds = [
  "projects",
  "services",
  "volumes",
  "apps",
  "networks",
  "domains",
] as const;
export type MapKind = (typeof mapKinds)[number];
export interface MapEdge {
  from: string;
  to: string;
  label?: string;
  lane?: string;
}
export const mapKey = (kind: MapKind, id: string) => `${kind}:${id}`;
const endpointKinds = {
  project: "projects",
  app: "apps",
  service: "services",
} as const;
const endpointKey = (e: Endpoint) => mapKey(endpointKinds[e.kind], e.id);

interface MapInventory {
  apps?: RecipeApp[];
  networks?: WorkspaceNetwork[];
  domains?: WorkspaceDomain[];
  projectRoutes?: { projectId: string; routes: DomainRoute[] }[];
}

export function buildWorkspaceMap(
  projects: Project[],
  services: Service[],
  volumes: Volume[],
  connections: Connection[] = [],
  {
    apps = [],
    networks = [],
    domains = [],
    projectRoutes = [],
  }: MapInventory = {},
) {
  const databaseOwners = new Map<string, string[]>();
  for (const c of connections) {
    if (c.to.kind !== "service" || c.from.kind !== "project") continue;
    const owners = databaseOwners.get(c.to.id) ?? [];
    owners.push(c.from.id);
    databaseOwners.set(c.to.id, owners);
  }
  const attachments = (s: Service) => databaseOwners.get(s.id) ?? [];
  const positions = new Map(projects.map((p, i) => [p.id, i]));
  const mean = (ids: string[]) => {
    const values = [...new Set(ids)].flatMap((id) =>
      positions.has(id) ? [positions.get(id)!] : [],
    );
    return values.length
      ? values.reduce((a, b) => a + b, 0) / values.length
      : Infinity;
  };
  const orderedServices = [...services].sort(
    (a, b) => mean(attachments(a)) - mean(attachments(b)),
  );
  const serviceVolumes = new Map<string, Service[]>();
  for (const s of services) {
    if (!s.volume_id) continue;
    const owners = serviceVolumes.get(s.volume_id) ?? [];
    owners.push(s);
    serviceVolumes.set(s.volume_id, owners);
  }
  const serviceIds = new Map(services.map((s) => [s.id, s]));
  const volumeOwners = (v: Volume) => [
    ...new Set([
      ...(serviceVolumes.get(v.id) ?? []).map((s) => s.id),
      ...(v.service_id && serviceIds.has(v.service_id) ? [v.service_id] : []),
    ]),
  ];
  const volumePosition = (v: Volume) =>
    mean([
      v.project_id,
      ...volumeOwners(v).flatMap((id) => attachments(serviceIds.get(id)!)),
    ]);
  const orderedVolumes = [...volumes].sort(
    (a, b) => volumePosition(a) - volumePosition(b),
  );
  const serviceSlots = [
    ...orderedServices.map((s) => ({
      key: mapKey("services", s.id),
      lane: false,
      position: mean(attachments(s)),
    })),
    ...orderedVolumes
      .filter((v) => positions.has(v.project_id))
      .map((v) => ({
        key: `lane:${v.id}`,
        lane: true,
        position: mean([v.project_id]),
      })),
  ]
    .sort((a, b) => a.position - b.position)
    .map(({ key, lane }) => ({ key, lane }));
  const edges: MapEdge[] = [];
  const endpoints = new Set([
    ...projects.map((p) => mapKey("projects", p.id)),
    ...services.map((s) => mapKey("services", s.id)),
    ...apps.map((a) => mapKey("apps", a.id)),
  ]);
  for (const c of connections) {
    const from = endpointKey(c.from);
    const to = endpointKey(c.to);
    if (from !== to && endpoints.has(from) && endpoints.has(to))
      edges.push({ from, to, label: c.alias });
  }
  for (const volume of orderedVolumes) {
    for (const owner of volumeOwners(volume))
      edges.push({
        from: mapKey("services", owner),
        to: mapKey("volumes", volume.id),
      });
    if (positions.has(volume.project_id))
      edges.push({
        from: mapKey("projects", volume.project_id),
        to: mapKey("volumes", volume.id),
        label: volume.mount_path,
        lane: `lane:${volume.id}`,
      });
  }
  for (const network of networks) {
    for (const from of new Set((network.members ?? []).map(endpointKey))) {
      if (endpoints.has(from))
        edges.push({ from, to: mapKey("networks", network.id) });
    }
  }
  const hosts = new Map<
    string,
    { name: string; registered: boolean; routes: number }
  >(
    domains.map((d) => [d.name, { name: d.name, registered: true, routes: 0 }]),
  );
  const addRoutes = (from: string, names: string[]) => {
    if (!endpoints.has(from)) return;
    const counts = new Map<string, number>();
    for (const host of names)
      if (host) counts.set(host, (counts.get(host) ?? 0) + 1);
    for (const [host, count] of counts) {
      const domain = hosts.get(host) ?? {
        name: host,
        registered: false,
        routes: 0,
      };
      domain.routes += count;
      hosts.set(host, domain);
      edges.push({ from, to: mapKey("domains", host) });
    }
  };
  for (const { projectId, routes } of projectRoutes)
    addRoutes(
      mapKey("projects", projectId),
      routes.map((route) => route.host),
    );
  for (const app of apps)
    addRoutes(
      mapKey("apps", app.id),
      (app.domains ?? []).map((route) => route.host),
    );

  return {
    projects: [...projects],
    apps,
    services: orderedServices,
    volumes: orderedVolumes,
    networks,
    domains: [...hosts.values()].sort((a, b) => a.name.localeCompare(b.name)),
    serviceSlots,
    edges,
  };
}

export interface MapBox {
  x: number;
  y: number;
  width: number;
  height: number;
}
export function mapNodeHeight(key: string, edges: MapEdge[]) {
  const count = Math.max(
    edges.filter((edge) => edge.from === key).length,
    edges.filter((edge) => edge.to === key).length,
  );
  return Math.max(76, (count - 1) * 24 + 32);
}

export function routeMapEdges(edges: MapEdge[], boxes: Map<string, MapBox>) {
  const center = (key: string) => {
    const box = boxes.get(key);
    return box ? box.y + box.height / 2 : 0;
  };
  const valid = edges.filter(
    ({ from, to, lane }) =>
      boxes.has(from) && boxes.has(to) && (!lane || boxes.has(lane)),
  );
  const outgoing = new Map<string, MapEdge[]>();
  const incoming = new Map<string, MapEdge[]>();
  for (const edge of valid) {
    for (const [key, group] of [
      [edge.from, outgoing],
      [edge.to, incoming],
    ] as const) {
      const peers = group.get(key) ?? [];
      peers.push(edge);
      group.set(key, peers);
    }
  }
  const centers = (group: Map<string, MapEdge[]>, source: boolean) => {
    const result = new Map<MapEdge, number>();
    for (const [key, peers] of group) {
      peers.sort(
        (a, b) =>
          center(source ? a.to : a.from) - center(source ? b.to : b.from),
      );
      peers.forEach((edge, i) =>
        result.set(edge, center(key) + (i - (peers.length - 1) / 2) * 24),
      );
    }
    return result;
  };
  const sources = centers(outgoing, true);
  const targets = centers(incoming, false);
  const columns = [
    ...new Set([...boxes.values()].map((box) => Math.round(box.x))),
  ].sort((a, b) => a - b);
  const columnIndex = new Map(columns.map((x, i) => [x, i]));
  const curve = (
    from: { x: number; y: number },
    to: { x: number; y: number },
  ) => {
    const bend = (to.x - from.x) / 2;
    return `C${from.x + bend},${from.y} ${to.x - bend},${to.y} ${to.x},${to.y}`;
  };
  return valid.map((edge, index) => {
    const lane = edge.lane ? boxes.get(edge.lane) : undefined;
    const start = boxes.get(edge.from)!;
    const end = boxes.get(edge.to)!;
    const startColumn = columnIndex.get(Math.round(start.x))!;
    const endColumn = columnIndex.get(Math.round(end.x))!;
    const direction = endColumn >= startColumn ? 1 : -1;
    const sameColumn = startColumn === endColumn;
    const source = {
      x: direction > 0 ? start.x + start.width : start.x,
      y: sources.get(edge)!,
    };
    const target = {
      x: direction < 0 || sameColumn ? end.x + end.width : end.x,
      y: targets.get(edge)!,
    };
    const width = edge.label ? Math.min(edge.label.length, 18) * 6 + 16 : 0;
    const lastColumn =
      sameColumn && columns.length > 1 && startColumn === columns.length - 1;
    const labelDirection = lastColumn ? -1 : direction;
    if (lastColumn) {
      source.x = start.x;
      target.x = end.x;
    }
    const labelWidth = width;
    const lead = {
      x: source.x + labelDirection * (labelWidth ? labelWidth + 16 : 12),
      y: source.y,
    };
    let d = `M${source.x},${source.y} L${lead.x},${lead.y} `;
    if (lane) {
      const entry = { x: lane.x, y: lane.y + lane.height / 2 };
      const exit = { x: lane.x + lane.width, y: entry.y };
      d += `${curve(lead, entry)} L${exit.x},${exit.y} ${curve(exit, target)}`;
    } else if (sameColumn) {
      const x = lead.x;
      d += `C${x},${source.y} ${x},${target.y} ${x},${target.y} L${target.x},${target.y}`;
    } else if (Math.abs(endColumn - startColumn) > 1) {
      const rail = 7 + (index % 4) * 5;
      const entry = lead.x + direction * 8;
      const exit = target.x - direction * (24 + (index % 4) * 7);
      d += `Q${entry},${lead.y} ${entry},${lead.y - 8} V${rail + 8} Q${entry},${rail} ${entry + direction * 8},${rail} H${exit - direction * 8} Q${exit},${rail} ${exit},${rail + 8} V${target.y - 8} Q${exit},${target.y} ${exit + direction * 8},${target.y} H${target.x}`;
    } else {
      d += curve(lead, target);
    }
    return {
      ...edge,
      source,
      target,
      d,
      placement: labelWidth
        ? {
            x: source.x + labelDirection * (8 + labelWidth / 2),
            y: source.y,
            width: labelWidth,
          }
        : null,
    };
  });
}

export function connectedMapNodes(start: string | string[], edges: MapEdge[]) {
  const neighbors = new Map<string, string[]>();
  const add = (from: string, to: string) => {
    const adjacent = neighbors.get(from) ?? [];
    adjacent.push(to);
    neighbors.set(from, adjacent);
  };
  for (const { from, to } of edges) {
    add(from, to);
    add(to, from);
  }
  const queue = typeof start === "string" ? [start] : [...start];
  const connected = new Set(queue);
  for (const key of queue) {
    for (const next of neighbors.get(key) ?? []) {
      if (!connected.has(next)) {
        connected.add(next);
        queue.push(next);
      }
    }
  }
  return connected;
}
