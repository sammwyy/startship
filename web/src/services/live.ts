import type { QueryClient } from "@tanstack/react-query";
import { queries } from "./queries";
import { refreshAccess } from "./api";
import { applyCatalogSnapshot, type CatalogSnapshot } from "./catalogs";
import { boundRuntimeLog } from "../lib/runtimeLog";
import type {
  UserPreferences,
  Container,
  DomainRoute,
  Project,
  ProjectSourceInfo,
  Preview,
  Release,
  SystemVersion,
  DashboardConfig,
  PlatformPolicies,
  DeploymentEnvironment,
  RouterConfig,
  MigrationJob,
  UpdateInfo,
  Service,
  Workspace,
  GitHubIntegrations,
} from "./types";

export type LiveSubscription =
  | { topic: "build_bots"; workspace_id: string }
  | { topic: "build_bot"; workspace_id: string; project_id: string }
  | {
      topic: "build_bot_log";
      workspace_id: string;
      project_id: string;
      run_id: string;
    }
  | { topic: "recipes_catalog" | "services_catalog" }
  | {
      topic: "services" | "volumes" | "connections" | "networks";
      workspace_id: string;
    }
  | { topic: "backup_runs" | "restore_runs"; workspace_id: string }
  | { topic: "recipe_apps"; workspace_id: string }
  | { topic: "certificates"; workspace_id: string }
  | { topic: "domain_grants"; workspace_id: string }
  | { topic: "firewall"; workspace_id: string }
  | { topic: "integrations"; workspace_id: string }
  | { topic: "project"; project_id: string }
  | { topic: "project_source"; project_id: string }
  | { topic: "environments"; project_id: string }
  | { topic: "routing_rules"; project_id: string; environment_id: string }
  | { topic: "canary"; project_id: string; environment_id: string }
  | { topic: "oom"; project_id: string }
  | {
      topic: "deployment_hooks" | "hook_log";
      project_id: string;
      environment_id: string;
      release_id: string;
      run_id?: string;
    }
  | { topic: "uptime"; project_id: string }
  | { topic: "cron"; project_id: string }
  | { topic: "cron_run_log"; project_id: string; run_id: string }
  | { topic: "status_page" | "notifications" | "gitops"; workspace_id: string }
  | { topic: "workspace"; workspace_id: string }
  | { topic: "release_log"; release_id: string }
  | { topic: "container_log"; container_id: string }
  | { topic: "traffic"; project_id: string; window: number }
  | { topic: "requests"; project_id: string; environment_id: string }
  | { topic: "metrics"; project_id: string; environment_id: string }
  | { topic: "metrics"; service_id: string }
  | { topic: "metrics"; node_id: string }
  | {
      topic: "log_tail";
      project_id: string;
      environment_id: string;
      deployment_id?: string;
    }
  | {
      topic:
        | "account_sessions"
        | "account_activity"
        | "account_tokens"
        | "account_preferences"
        | "audit_activity";
    }
  | { topic: "workspace_activity"; workspace_id: string }
  | { topic: "project_activity"; project_id: string }
  | { topic: "system_update" }
  | { topic: "system_dashboard" }
  | { topic: "system_policies" }
  | { topic: "system_router" }
  | { topic: "system_migrations" }
  | { topic: "system_telemetry" }
  | { topic: "nodes" }
  | { topic: "placements"; workspace_id: string }
  | { topic: "workspaces" };
export interface LiveMessage {
  type: "snapshot" | "append" | "upsert" | "delete" | "log" | "error";
  id: string;
  topic: LiveSubscription["topic"];
  data?: unknown;
  kind?: "project" | "container" | "release" | "route" | "preview";
  record?: Project | Container | Release | DomainRoute | Preview;
  record_id?: string;
  reset?: boolean;
  error?: string;
}
export type LiveStatus =
  "connecting" | "connected" | "reconnecting" | "disconnected";
type Listener = (message: LiveMessage) => void;

export class LiveConnection {
  private socket?: WebSocket;
  private timer?: ReturnType<typeof setTimeout>;
  private stopped = true;
  private ready = false;
  private renewing = false;
  private generation = 0;
  private attempt = 0;
  private nextId = 0;
  private subscriptions = new Map<
    string,
    { id: string; spec: LiveSubscription; listeners: Set<Listener> }
  >();
  constructor(
    private onMessage: (spec: LiveSubscription, message: LiveMessage) => void,
    private onStatus: (status: LiveStatus) => void,
    private onReady: (version: SystemVersion) => void,
  ) {}
  connect() {
    this.stopped = false;
    if (this.socket || this.timer || this.renewing) return;
    this.onStatus(this.attempt ? "reconnecting" : "connecting");
    const url = new URL("/api/live", window.location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    const socket = new WebSocket(url);
    this.socket = socket;
    socket.onmessage = (event) => {
      if (this.socket !== socket) return;
      let message;
      try {
        message = JSON.parse(String(event.data));
      } catch {
        return;
      }
      if (!message || typeof message !== "object") return;
      if (message.type === "ready") {
        this.ready = true;
        this.attempt = 0;
        this.onStatus("connected");
        if (
          typeof message.version === "string" &&
          typeof message.commit === "string"
        )
          this.onReady({
            version: message.version,
            commit: message.commit,
            unavailable_engines: message.unavailable_engines,
            ...(message.compose ? { compose: message.compose } : {}),
          });
        for (const sub of this.subscriptions.values())
          this.send({ type: "subscribe", id: sub.id, ...sub.spec });
        return;
      }
      const sub = [...this.subscriptions.values()].find(
        (s) => s.id === message.id && s.spec.topic === message.topic,
      );
      if (
        !sub ||
        !["snapshot", "append", "upsert", "delete", "log", "error"].includes(
          message.type,
        )
      )
        return;
      this.onMessage(sub.spec, message);
      sub.listeners.forEach((listener) => listener(message));
    };
    socket.onclose = (event) => {
      if (this.socket !== socket) return;
      this.socket = undefined;
      const wasReady = this.ready;
      this.ready = false;
      if (this.stopped) return;
      if (event.code === 4401) {
        this.disconnect();
        window.dispatchEvent(new Event("session-expired"));
        return;
      }
      if (event.code === 4408 || (!wasReady && event.code === 1006)) {
        void this.renew();
        return;
      }
      this.reconnect();
    };
  }
  private reconnect() {
    this.onStatus("reconnecting");
    const delay = Math.min(10000, 500 * 2 ** Math.min(this.attempt++, 5));
    this.timer = setTimeout(() => {
      this.timer = undefined;
      this.connect();
    }, delay);
  }
  private async renew() {
    const generation = this.generation;
    this.renewing = true;
    this.onStatus("reconnecting");
    try {
      const ok = await refreshAccess();
      if (generation !== this.generation) return;
      this.renewing = false;
      if (!ok) {
        this.disconnect();
        window.dispatchEvent(new Event("session-expired"));
        return;
      }
      this.reconnect();
    } catch {
      if (generation !== this.generation) return;
      this.renewing = false;
      this.reconnect();
    }
  }
  disconnect() {
    this.stopped = true;
    this.generation++;
    this.renewing = false;
    this.ready = false;
    this.attempt = 0;
    clearTimeout(this.timer);
    this.timer = undefined;
    const socket = this.socket;
    this.socket = undefined;
    socket?.close();
    this.onStatus("disconnected");
  }
  subscribe(spec: LiveSubscription, listener: Listener = () => {}) {
    const key = JSON.stringify(spec);
    let sub = this.subscriptions.get(key);
    if (!sub) {
      sub = { id: `sub-${++this.nextId}`, spec, listeners: new Set() };
      this.subscriptions.set(key, sub);
      this.send({ type: "subscribe", id: sub.id, ...spec });
    }
    sub.listeners.add(listener);
    return () => {
      sub.listeners.delete(listener);
      if (!sub.listeners.size) {
        this.subscriptions.delete(key);
        this.send({ type: "unsubscribe", id: sub.id });
      }
    };
  }
  private send(message: object) {
    if (this.ready && this.socket?.readyState === WebSocket.OPEN)
      this.socket.send(JSON.stringify(message));
  }
}

function replaceRecord<T extends { id: string }>(
  list: T[] | undefined,
  message: LiveMessage,
  merge = true,
): T[] | undefined {
  if (!list) return list;
  if (message.type === "delete")
    return list.filter((record) => record.id !== message.record_id);
  if (!message.record) return list;
  const record = message.record as unknown as T;
  return list.some((r) => r.id === record.id)
    ? list.map((r) =>
        r.id === record.id ? (merge ? { ...r, ...record } : record) : r,
      )
    : [...list, record];
}
export function applyLiveMessage(
  client: QueryClient,
  spec: LiveSubscription,
  event: LiveMessage,
) {
  if (event.type === "error") return;
  if (
    (spec.topic === "recipes_catalog" || spec.topic === "services_catalog") &&
    event.type === "snapshot"
  ) {
    applyCatalogSnapshot(
      client,
      spec.topic === "recipes_catalog" ? "recipes" : "catalog",
      event.data as CatalogSnapshot,
    );
    return;
  }
  if (spec.topic === "integrations" && event.type === "snapshot") {
    client.setQueryData(
      queries.integrations(spec.workspace_id).queryKey,
      event.data as GitHubIntegrations,
    );
    const detail = `workspaces/${spec.workspace_id}/integrations/`;
    void client.invalidateQueries({
      predicate: (q) => String(q.queryKey[0]).startsWith(detail),
    });
    return;
  }
  if (spec.topic === "account_preferences" && event.type === "snapshot") {
    const queryKey = queries.preferences().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<UserPreferences>(
      queryKey,
      event.data as UserPreferences,
    );
    return;
  }
  if (spec.topic === "workspaces" && event.type === "snapshot") {
    const queryKey = queries.workspaces().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<Workspace[]>(queryKey, event.data as Workspace[]);
    return;
  }
  if (spec.topic === "recipe_apps" && event.type === "snapshot") {
    const queryKey = [`workspaces/${spec.workspace_id}/apps`];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
    return;
  }
  if (spec.topic === "domain_grants" && event.type === "snapshot") {
    const queryKey = [`workspaces/${spec.workspace_id}/domains`];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
    return;
  }
  if (
    (spec.topic === "backup_runs" || spec.topic === "restore_runs") &&
    event.type === "snapshot"
  ) {
    const queryKey = [
      `workspaces/${spec.workspace_id}/${spec.topic === "backup_runs" ? "backups" : "restores"}`,
    ];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
    return;
  }
  if (
    (spec.topic === "services" ||
      spec.topic === "volumes" ||
      spec.topic === "connections" ||
      spec.topic === "networks") &&
    event.type === "snapshot"
  ) {
    const queryKey = [`workspaces/${spec.workspace_id}/${spec.topic}`];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
    if (spec.topic === "services") {
      const services = (event.data as { services: Service[] }).services;
      for (const service of services) {
        const key = queries.service(service.id).queryKey;
        void client.cancelQueries({ queryKey: key, exact: true });
        client.setQueryData(key, service);
      }
      void client.invalidateQueries({
        queryKey: [`workspaces/${spec.workspace_id}/connections`],
      });
    }
  } else if (
    (spec.topic === "certificates" || spec.topic === "firewall") &&
    event.type === "snapshot"
  ) {
    const queryKey = [`workspaces/${spec.workspace_id}/${spec.topic}`];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
  } else if (spec.topic === "routing_rules" && event.type === "snapshot") {
    const queryKey = [
      `projects/${spec.project_id}/environments/${spec.environment_id}/routing-rules`,
    ];
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData(queryKey, event.data);
  } else if (spec.topic === "project_source" && event.type === "snapshot") {
    const key = queries.projectSource(spec.project_id).queryKey;
    void client.cancelQueries({ queryKey: key, exact: true });
    client.setQueryData(key, event.data as ProjectSourceInfo);
  } else if (spec.topic === "environments") {
    if (event.type === "snapshot") {
      const key = queries.environments(spec.project_id).queryKey;
      void client.cancelQueries({ queryKey: key, exact: true });
      client.setQueryData(key, event.data as DeploymentEnvironment[]);
      void client.invalidateQueries({
        queryKey: ["deployment-protection", spec.project_id],
      });
    }
  } else if (spec.topic === "project") {
    const key = {
      project: queries.project(spec.project_id).queryKey,
      container: queries.containers(spec.project_id).queryKey,
      release: queries.releases(spec.project_id).queryKey,
      route: queries.routes(spec.project_id).queryKey,
      preview: queries.previews(spec.project_id).queryKey,
    };
    for (const queryKey of [
      ...Object.values(key),
      queries.containers().queryKey,
      queries.releases().queryKey,
    ])
      void client.cancelQueries({ queryKey, exact: true });
    if (event.type === "snapshot") {
      const data = event.data as {
        project: Project;
        containers: Container[];
        releases: Release[];
        routes: DomainRoute[];
        previews: Preview[];
      };
      client.setQueryData(key.project, data.project);
      client.setQueryData(key.container, data.containers);
      client.setQueryData(key.release, data.releases);
      client.setQueryData(key.route, data.routes);
      client.setQueryData(key.preview, data.previews);
      for (const [query, records] of [
        [queries.containers().queryKey, data.containers],
        [queries.releases().queryKey, data.releases],
      ] as const) {
        client.setQueryData<(Container | Release)[]>(query, (old) =>
          old
            ? [
                ...old.filter((r) => r.project_id !== spec.project_id),
                ...records,
              ]
            : undefined,
        );
      }
    } else if (event.kind === "project") {
      if (event.type === "delete")
        void client.resetQueries({ queryKey: key.project, exact: true });
      else client.setQueryData(key.project, event.record as Project);
    } else if (event.kind) {
      client.setQueryData<(Container | Release | DomainRoute | Preview)[]>(
        key[event.kind],
        (old) => replaceRecord(old, event, event.kind !== "preview"),
      );
      if (event.kind === "container")
        client.setQueryData<Container[]>(queries.containers().queryKey, (old) =>
          replaceRecord(old, event),
        );
      if (event.kind === "release")
        client.setQueryData<Release[]>(queries.releases().queryKey, (old) =>
          replaceRecord(old, event),
        );
    }
  } else if (spec.topic === "workspace") {
    const key = queries.projects(spec.workspace_id).queryKey;
    void client.cancelQueries({ queryKey: key, exact: true });
    if (event.type === "snapshot")
      client.setQueryData(
        key,
        (event.data as { projects: Project[] }).projects,
      );
    else
      client.setQueryData<Project[]>(key, (old) => replaceRecord(old, event));
  } else if (spec.topic === "cron_run_log") {
    const key = [`projects/${spec.project_id}/cron/runs/${spec.run_id}`];
    void client.cancelQueries({ queryKey: key, exact: true });
    if (event.type === "snapshot") client.setQueryData(key, event.data);
    else if (event.type === "log")
      client.setQueryData<{ log?: string }>(key, (old) => ({
        ...old,
        log: event.reset
          ? String(event.data ?? "")
          : (old?.log || "") + String(event.data ?? ""),
      }));
  } else if (spec.topic === "container_log") {
    const key = [`containers/${spec.container_id}/logs`];
    void client.cancelQueries({ queryKey: key, exact: true });
    if (event.type === "snapshot")
      client.setQueryData(key, {
        log: boundRuntimeLog((event.data as { log: string }).log),
      });
    else if (event.type === "log")
      client.setQueryData<{ log: string }>(key, (old) => ({
        log: boundRuntimeLog(
          (event.reset ? "" : (old?.log ?? "")) + String(event.data ?? ""),
        ),
      }));
  } else if (spec.topic === "release_log") {
    const key = [`releases/${spec.release_id}`];
    void client.cancelQueries({ queryKey: key, exact: true });
    if (event.type === "snapshot") client.setQueryData(key, event.data);
    else if (event.type === "log")
      client.setQueryData<Partial<Release>>(key, (old) => ({
        ...old,
        log: event.reset
          ? String(event.data ?? "")
          : (old?.log || "") + String(event.data ?? ""),
      }));
    else if (event.record)
      client.setQueryData(key, (old: Partial<Release> | undefined) => ({
        ...old,
        ...event.record,
      }));
  } else if (spec.topic === "traffic" && event.type === "snapshot") {
    void client.cancelQueries({
      queryKey: ["traffic", spec.project_id, spec.window],
      exact: true,
    });
    client.setQueryData(["traffic", spec.project_id, spec.window], event.data);
  } else if (spec.topic === "system_dashboard" && event.type === "snapshot") {
    const queryKey = queries.dashboard().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<DashboardConfig>(
      queryKey,
      event.data as DashboardConfig,
    );
  } else if (spec.topic === "system_policies" && event.type === "snapshot") {
    const queryKey = queries.policies().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<PlatformPolicies>(
      queryKey,
      event.data as PlatformPolicies,
    );
  } else if (spec.topic === "system_router" && event.type === "snapshot") {
    const queryKey = queries.router().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<RouterConfig>(queryKey, event.data as RouterConfig);
  } else if (spec.topic === "system_migrations" && event.type === "snapshot") {
    const queryKey = queries.migrationJobs().queryKey;
    void client.cancelQueries({ queryKey, exact: true });
    client.setQueryData<{ jobs: MigrationJob[] }>(
      queryKey,
      event.data as { jobs: MigrationJob[] },
    );
  } else if (spec.topic === "system_update" && event.type === "snapshot") {
    void client.cancelQueries({
      queryKey: queries.updates().queryKey,
      exact: true,
    });
    client.setQueryData<UpdateInfo>(
      queries.updates().queryKey,
      event.data as UpdateInfo,
    );
  }
}
