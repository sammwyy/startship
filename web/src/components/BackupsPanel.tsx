import { useState } from "react";
import { Link } from "react-router-dom";
import { useUI } from "../providers/UIProvider";
import { useSession } from "../providers/SessionProvider";
import { request, remove } from "../services/api";
import { useBackups, useRestores } from "../services/services";
import type {
  BackupDestination,
  BackupDestinationKind,
  BackupPolicy,
  BackupRun,
  BackupTarget,
  RestoreRun,
  Service,
  Workspace,
} from "../services/types";
import { Badge, Empty, ErrorMessage, Loading } from "./ui";
import { Icon } from "./Icon";
import { EngineIcon } from "./EngineIcon";
import { ServicePicker } from "./ServiceUI";
import { volumeSize } from "./VolumesPanel";
import "./BackupsPanel.css";

export interface BackupPermissions {
  view: boolean;
  manage: boolean;
  destinations: boolean;
  restore: boolean;
  download: boolean;
}
export function useBackupPermissions(
  workspace?: Workspace | null,
): BackupPermissions {
  const { can } = useSession(),
    scope = workspace || undefined;
  return {
    view: can("backups.view", scope),
    manage: can("backups.manage", scope) && can("services.manage", scope),
    destinations: can("backup_destinations.manage", scope),
    restore: can("backups.restore", scope) && can("services.manage", scope),
    download: can("backups.download", scope),
  };
}

const when = (value: string) =>
  new Date(value).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
const triggers: Record<BackupRun["trigger"], string> = {
  schedule: "Scheduled",
  manual: "Manual",
  deploy: "Before deploy",
  import: "Imported",
};
const runStates: Record<BackupRun["state"], string> = {
  queued: "queued",
  capturing: "capturing",
  uploading: "uploading",
  verifying: "verifying",
  completed: "completed",
  failed: "failed",
  deleting: "deleting",
};
export const runActive = (r: BackupRun) =>
  ["queued", "capturing", "uploading", "verifying", "deleting"].includes(
    r.state,
  );
const restoreActive = (r: RestoreRun) =>
  ["queued", "verifying", "restoring", "validating", "switching"].includes(
    r.state,
  );
export const presets = [
  { value: "", label: "Manual only" },
  { value: "0 * * * *", label: "Every hour" },
  { value: "0 3 * * *", label: "Daily at 03:00" },
  { value: "0 3 * * 0", label: "Weekly on Sunday" },
];
export function scheduleLabel(p?: BackupPolicy | null) {
  if (!p?.enabled || !p.schedule) return "Not scheduled";
  const preset = presets.find((x) => x.value === p.schedule);
  return `${preset ? preset.label : p.schedule} · ${p.timezone}`;
}
const shortDigest = (d: string) => d.replace(/^sha256:/, "").slice(0, 12);
export function destinationLocation(d: BackupDestination) {
  if (d.kind === "local") return d.config.path;
  return `${d.config.bucket}${d.config.prefix ? "/" + d.config.prefix : ""} · ${d.config.endpoint}`;
}
export function serviceTarget(targets: BackupTarget[], service: Service) {
  return targets.find(
    (t) => t.kind === "managed_service" && t.resource_id === service.id,
  );
}
async function ensureTarget(
  workspaceId: string,
  targets: BackupTarget[],
  service: Service,
) {
  return (
    serviceTarget(targets, service) ||
    (await request<BackupTarget>(`workspaces/${workspaceId}/backup-targets`, {
      kind: "managed_service",
      resource_id: service.id,
    }))
  );
}

function VerifiedLabel({ run }: { run: BackupRun }) {
  if (run.state !== "completed") return null;
  if (run.error_code === "verify_failed")
    return <span className="backup-check failed">Verification failed</span>;
  if (!run.verified_at)
    return <span className="backup-check">Not verified</span>;
  return (
    <span
      className="backup-check ok"
      title={`Verified ${when(run.verified_at)}`}
    >
      <Icon name="check" />
      Verified {when(run.verified_at)}
    </span>
  );
}

function RestoreTarget({
  run,
  services,
  preferred,
}: {
  run: BackupRun;
  services: Service[];
  preferred?: string;
}) {
  const targets = restoreTargets(run, services),
    original = run.target.resource_id,
    [value, setValue] = useState(
      targets.some((s) => s.id === (preferred || original))
        ? preferred || original
        : targets[0]?.id || "",
    );
  return (
    <>
      {targets.length ? (
        <ServicePicker
          label="Restore into"
          value={value}
          options={targets.map((s) => ({
            value: s.id,
            label: `${s.name} · ${s.version}${s.id === original ? " (original)" : ""}`,
          }))}
          onChange={setValue}
        />
      ) : (
        <p className="danger small">
          No {run.target.engine} {run.target.engine_version} service with
          persistent storage exists in this workspace.
        </p>
      )}
      <input type="hidden" name="service_id" value={value} />
      <label className="backup-confirm-check">
        <input type="checkbox" name="confirm" required />
        <span>
          I understand the service restarts on restored data. Its current volume
          is kept until I confirm or roll back.
        </span>
      </label>
    </>
  );
}
export function restoreTargets(run: BackupRun, services: Service[]) {
  return services.filter(
    (s) =>
      s.volume_id &&
      s.engine === run.target.engine &&
      s.version === run.target.engine_version,
  );
}

export function BackupsPanel({
  workspaceId,
  services,
  service,
  perms,
}: {
  workspaceId: string;
  services: Service[];
  service?: Service;
  perms: BackupPermissions;
}) {
  const ui = useUI(),
    data = useBackups(workspaceId),
    restores = useRestores(workspaceId),
    destinations = data.data?.destinations || [],
    targets = data.data?.targets || [],
    target = service ? serviceTarget(targets, service) : undefined,
    rows = (data.data?.runs || []).filter(
      (r) => !service || (target && r.target_id === target.id),
    ),
    restoring = (restores.data?.restores || []).some(
      (x) =>
        (restoreActive(x) || x.awaiting_confirmation) &&
        (!service || x.target.service_id === service.id),
    ),
    busy = rows.some(runActive);
  function backupNow() {
    if (!service) return;
    const usable = destinations.filter((d) => d.enabled);
    if (!usable.length) {
      ui.notify("Add a backup destination first");
      return;
    }
    const preferred = target?.policy?.destination_id;
    const start = async (destination: string) => {
      const t = await ensureTarget(workspaceId, targets, service);
      await request(`workspaces/${workspaceId}/backup-targets/${t.id}/runs`, {
        destination_id: destination,
      });
      ui.notify("Backup queued");
    };
    if (preferred || usable.length === 1) {
      ui.run(() => start(preferred || usable[0].id));
      return;
    }
    ui.dialog({
      title: "Back up now",
      description:
        "The archive is written to the destination and only appears in the catalog once its manifest is published.",
      fields: <DestinationChoice destinations={usable} />,
      submit: "Back up",
      onSubmit: (form) => start(String(form.get("destination_id"))),
    });
  }
  function restore(run: BackupRun) {
    ui.dialog({
      title: "Restore this backup?",
      description: `The archive from ${when(run.created_at)} is verified, unpacked into a new volume and attached to the service. The service restarts on the restored data.`,
      fields: (
        <RestoreTarget run={run} services={services} preferred={service?.id} />
      ),
      submit: "Restore",
      onSubmit: async (form) => {
        const target = String(form.get("service_id") || "");
        if (!target) throw new Error("Choose a service to restore into");
        await request(`workspaces/${workspaceId}/restores`, {
          backup_id: run.id,
          service_id: target,
        });
        ui.notify("Restore started");
      },
    });
  }
  const base = `workspaces/${workspaceId}/backup-runs`;
  return (
    <section className="panel backup-history">
      <div className="service-section-head backup-history-head">
        <h2>
          {service ? "Backups" : "Catalog"}
          <span className="count">{rows.length}</span>
        </h2>
        {service && perms.manage && (
          <button
            disabled={busy || restoring || !service.volume_id}
            onClick={backupNow}
          >
            <Icon name="history" />
            Back up now
          </button>
        )}
      </div>
      <ErrorMessage error={data.error || data.liveError} />
      {data.isPending ? (
        <Loading layout="table" label="Loading backups…" />
      ) : !rows.length ? (
        <Empty title="No backups yet">
          <p>
            {!destinations.length
              ? "Add a destination, then back up a service or set a policy."
              : service
                ? "Take a backup now or set a policy."
                : "Back up a service from its Backups tab, or import existing backups from a destination."}
          </p>
        </Empty>
      ) : (
        <ul className="backup-list">
          {rows.map((r) => (
            <li key={r.id} className="backup-row">
              {service ? (
                <span className="volume-mark">
                  <Icon name={r.pinned ? "lock" : "archive"} />
                </span>
              ) : (
                <EngineIcon engine={r.target.engine || ""} />
              )}
              <div className="backup-main">
                <strong>
                  {service ? (
                    when(r.created_at)
                  ) : services.some((s) => s.id === r.target.resource_id) ? (
                    <Link
                      to={`/workspace/${workspaceId}/services/${r.target.resource_id}?tab=backups`}
                    >
                      {r.target.name}
                    </Link>
                  ) : (
                    <span title="This service does not exist in the workspace">
                      {r.target.name}
                    </span>
                  )}
                  {r.pinned && !service && (
                    <span
                      className="backup-chip"
                      title="Kept regardless of retention"
                    >
                      Pinned
                    </span>
                  )}
                </strong>
                <span>
                  {!service && `${when(r.created_at)} · `}
                  {triggers[r.trigger]} ·{" "}
                  {r.destination_name || "Removed destination"}
                  {r.state === "completed" &&
                    ` · ${volumeSize(r.size_bytes)} · ${shortDigest(r.digest)}`}
                  {r.attempt > 1 && runActive(r) && ` · attempt ${r.attempt}`}
                </span>
                <VerifiedLabel run={r} />
                {r.stale && (
                  <span className="danger">
                    No progress reported recently; the worker will retry it.
                  </span>
                )}
                {r.error && r.error_code !== "verify_failed" && (
                  <span className={r.state === "failed" ? "danger" : ""}>
                    {r.error}
                  </span>
                )}
              </div>
              <Badge status={runStates[r.state]} />
              <div className="backup-actions">
                {perms.download && r.state === "completed" && (
                  <a
                    className="button icon-button"
                    href={`/api/${base}/${r.id}/download`}
                    download
                    aria-label={`Download backup from ${when(r.created_at)}`}
                    title="Download bundle"
                  >
                    <Icon name="download" />
                  </a>
                )}
                {perms.manage && r.state === "completed" && (
                  <button
                    className="icon-button"
                    aria-label={`Verify backup from ${when(r.created_at)}`}
                    title="Verify against the destination"
                    onClick={() =>
                      ui.run(async () => {
                        await request(`${base}/${r.id}/verify`, {});
                        ui.notify("Verification started");
                      })
                    }
                  >
                    <Icon name="shield-check" />
                  </button>
                )}
                {perms.manage && r.state === "completed" && (
                  <button
                    className="icon-button"
                    aria-pressed={r.pinned}
                    aria-label={`${r.pinned ? "Unpin" : "Pin"} backup from ${when(r.created_at)}`}
                    title={
                      r.pinned
                        ? "Unpin: retention may remove it"
                        : "Pin: keep it regardless of retention"
                    }
                    onClick={() =>
                      ui.run(() =>
                        request(
                          `${base}/${r.id}`,
                          { pinned: !r.pinned },
                          "PATCH",
                        ),
                      )
                    }
                  >
                    <Icon name="lock" />
                  </button>
                )}
                {perms.restore && r.state === "completed" && (
                  <button
                    className="icon-button"
                    disabled={restoring}
                    aria-label={`Restore backup from ${when(r.created_at)}`}
                    title="Restore"
                    onClick={() => restore(r)}
                  >
                    <Icon name="restore" />
                  </button>
                )}
                {perms.manage &&
                  (r.state === "completed" || r.state === "failed") && (
                    <button
                      className="icon-button"
                      aria-label={`Delete backup from ${when(r.created_at)}`}
                      title="Delete"
                      onClick={() =>
                        ui.dialog({
                          title: "Delete this backup?",
                          description:
                            "The archive and manifest are removed from the destination. This cannot be undone.",
                          submit: "Delete backup",
                          onSubmit: () => remove(`${base}/${r.id}`),
                        })
                      }
                    >
                      <Icon name="trash" />
                    </button>
                  )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function DestinationChoice({
  destinations,
  initial,
}: {
  destinations: BackupDestination[];
  initial?: string;
}) {
  const [value, setValue] = useState(initial || destinations[0]?.id || "");
  return (
    <>
      <ServicePicker
        label="Destination"
        value={value}
        options={destinations.map((d) => ({
          value: d.id,
          label: `${d.name} · ${d.kind === "s3" ? "S3" : "Local"}`,
        }))}
        onChange={setValue}
      />
      <input type="hidden" name="destination_id" value={value} />
    </>
  );
}

const restoreLabels: Record<RestoreRun["state"], string> = {
  queued: "Queued",
  verifying: "Verifying archive",
  restoring: "Unpacking into a new volume",
  validating: "Checking the service starts",
  switching: "Switching volumes",
  completed: "Restored",
  failed: "Failed",
  unknown: "Needs attention",
};
export function RestoresPanel({
  workspaceId,
  service,
  perms,
}: {
  workspaceId: string;
  service?: Service;
  perms: BackupPermissions;
}) {
  const ui = useUI(),
    data = useRestores(workspaceId),
    rows = (data.data?.restores || [])
      .filter((x) => !service || x.target.service_id === service.id)
      .slice(0, service ? 5 : 10);
  if (!rows.length && !data.error) return null;
  const act = (x: RestoreRun, op: "confirm" | "rollback") =>
    ui.dialog({
      title:
        op === "confirm"
          ? "Keep the restored data?"
          : "Roll back this restore?",
      description:
        op === "confirm"
          ? `The previous volume of ${x.target.service_name} is deleted. You cannot roll back afterwards.`
          : `${x.target.service_name} is switched back to its previous volume and the restored volume is deleted.`,
      submit: op === "confirm" ? "Keep restored data" : "Roll back",
      onSubmit: async () => {
        await request(`workspaces/${workspaceId}/restores/${x.id}/${op}`, {});
        ui.notify(op === "confirm" ? "Restore confirmed" : "Rolled back");
      },
    });
  return (
    <section className="panel backup-history backup-restores">
      <div className="service-section-head backup-history-head">
        <h2>
          Restores<span className="count">{rows.length}</span>
        </h2>
      </div>
      <ErrorMessage error={data.error || data.liveError} />
      <ul className="backup-list">
        {rows.map((x) => (
          <li
            key={x.id}
            className={`backup-row${x.awaiting_confirmation ? " awaiting" : ""}`}
          >
            <EngineIcon engine={x.target.engine} />
            <div className="backup-main">
              <strong>
                {service ? when(x.created_at) : x.target.service_name}
              </strong>
              <span>
                {!service && `${when(x.created_at)} · `}
                {restoreLabels[x.state]}
                {x.confirmed_at && ` · confirmed ${when(x.confirmed_at)}`}
              </span>
              {x.awaiting_confirmation && (
                <span className="backup-warning">
                  The previous volume is kept until you confirm. Check the
                  service, then keep the restored data or roll back.
                </span>
              )}
              {x.error && <span className="danger">{x.error}</span>}
            </div>
            <Badge status={x.awaiting_confirmation ? "awaiting" : x.state} />
            <div className="backup-actions">
              {perms.restore && x.awaiting_confirmation && (
                <>
                  <button onClick={() => act(x, "rollback")}>Roll back</button>
                  <button className="primary" onClick={() => act(x, "confirm")}>
                    Keep
                  </button>
                </>
              )}
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

function DestinationFields({
  destination,
}: {
  destination?: BackupDestination;
}) {
  const [kind, setKind] = useState<BackupDestinationKind>(
      destination?.kind || "s3",
    ),
    [iam, setIam] = useState(!!destination?.config.iam);
  const c = destination?.config;
  return (
    <div className="backup-destination-fields">
      <label>
        Name
        <input
          name="name"
          required
          maxLength={64}
          defaultValue={destination?.name}
          placeholder="offsite"
        />
      </label>
      {!destination && (
        <div className="backup-frequency" role="group" aria-label="Kind">
          {(["s3", "local"] as const).map((k) => (
            <button
              type="button"
              key={k}
              aria-pressed={kind === k}
              onClick={() => setKind(k)}
            >
              {k === "s3" ? "S3-compatible" : "Local directory"}
            </button>
          ))}
        </div>
      )}
      <input type="hidden" name="kind" value={kind} />
      {kind === "local" ? (
        <label>
          Directory
          <input
            name="path"
            required
            defaultValue={c?.path}
            placeholder="/mnt/backups/startship"
          />
          <span className="small muted">
            Must be inside a directory the operator allowed with
            STARTSHIP_BACKUP_LOCAL_ROOTS. Local copies share the host&apos;s
            failure domain.
          </span>
        </label>
      ) : (
        <>
          <label>
            Endpoint
            <input
              name="endpoint"
              required
              defaultValue={c?.endpoint}
              placeholder="https://s3.eu-west-1.amazonaws.com"
            />
          </label>
          <div className="backup-field-row">
            <label>
              Bucket
              <input name="bucket" required defaultValue={c?.bucket} />
            </label>
            <label>
              Region
              <input
                name="region"
                defaultValue={c?.region}
                placeholder="auto"
              />
            </label>
          </div>
          <label>
            Prefix
            <input
              name="prefix"
              defaultValue={c?.prefix}
              placeholder="startship/production"
            />
          </label>
          <label className="backup-confirm-check">
            <input
              type="checkbox"
              name="path_style"
              defaultChecked={c?.path_style}
            />
            <span>
              Path-style requests (MinIO, Ceph, most self-hosted stores)
            </span>
          </label>
          <label className="backup-confirm-check">
            <input
              type="checkbox"
              name="iam"
              checked={iam}
              onChange={(e) => setIam(e.target.checked)}
            />
            <span>Use the host&apos;s IAM role instead of access keys</span>
          </label>
          {!iam && (
            <div className="backup-field-row">
              <label>
                Access key ID
                <input
                  name="access_key_id"
                  autoComplete="off"
                  required={!destination?.has_credentials}
                  placeholder={destination?.has_credentials ? "Unchanged" : ""}
                />
              </label>
              <label>
                Secret access key
                <input
                  name="secret_access_key"
                  type="password"
                  autoComplete="new-password"
                  required={!destination?.has_credentials}
                  placeholder={destination?.has_credentials ? "Unchanged" : ""}
                />
              </label>
            </div>
          )}
        </>
      )}
    </div>
  );
}
export function destinationBody(form: FormData, existing?: BackupDestination) {
  const get = (k: string) => String(form.get(k) || "").trim();
  const kind = (existing?.kind || get("kind")) as BackupDestinationKind;
  const body: Record<string, unknown> = { name: get("name") };
  if (!existing) body.kind = kind;
  if (kind === "local") {
    body.config = { path: get("path") };
    return body;
  }
  const iam = form.get("iam") === "on";
  body.config = {
    endpoint: get("endpoint"),
    bucket: get("bucket"),
    region: get("region") || undefined,
    prefix: get("prefix") || undefined,
    path_style: form.get("path_style") === "on" || undefined,
    iam: iam || undefined,
  };
  if (!iam && (get("access_key_id") || get("secret_access_key")))
    body.credentials = {
      access_key_id: get("access_key_id"),
      secret_access_key: get("secret_access_key"),
    };
  return body;
}

export function DestinationsPanel({
  workspaceId,
  perms,
}: {
  workspaceId: string;
  perms: BackupPermissions;
}) {
  const ui = useUI(),
    data = useBackups(workspaceId),
    list = data.data?.destinations || [],
    base = `workspaces/${workspaceId}/backup-destinations`;
  const edit = (d?: BackupDestination) =>
    ui.dialog({
      title: d ? `Edit ${d.name}` : "Add destination",
      description: d
        ? "Leave the keys empty to keep the stored credentials."
        : "Backups are written outside Startship's database so they can be restored on a fresh host. Credentials are encrypted and never shown again.",
      fields: <DestinationFields destination={d} />,
      submit: d ? "Save" : "Add destination",
      onSubmit: async (form) => {
        const body = destinationBody(form, d);
        const saved = d
          ? await request<BackupDestination>(`${base}/${d.id}`, body, "PATCH")
          : await request<BackupDestination>(base, body);
        await request(`${base}/${saved.id}/test`, {});
        ui.notify(
          d ? "Destination saved" : "Destination added; testing access",
        );
      },
    });
  return (
    <section className="panel service-panel backup-destinations">
      <div className="service-section-head">
        <h2>Destinations</h2>
        {perms.destinations ? (
          <button
            className="icon-button"
            title="Add destination"
            aria-label="Add destination"
            onClick={() => edit()}
          >
            <Icon name="plus" />
          </button>
        ) : (
          <Icon name="server" />
        )}
      </div>
      {data.isPending ? (
        <Loading label="Loading destinations…" />
      ) : !list.length ? (
        <p>
          No destinations yet. Add an S3-compatible bucket so backups survive
          the loss of this host.
        </p>
      ) : (
        <ul className="backup-destination-list">
          {list.map((d) => (
            <li key={d.id}>
              <div className="backup-destination-head">
                <strong>{d.name}</strong>
                <span className={`backup-chip ${d.off_host ? "ok" : "warn"}`}>
                  {d.kind === "s3" ? "S3" : "Local"}
                  {!d.off_host && " · same host"}
                </span>
                {!d.enabled && <span className="backup-chip">Disabled</span>}
              </div>
              <code title={destinationLocation(d)}>
                {destinationLocation(d)}
              </code>
              <span className="small muted">
                {d.backups} backup{d.backups === 1 ? "" : "s"} ·{" "}
                {d.last_error ? (
                  <span className="danger">{d.last_error}</span>
                ) : d.verified_at ? (
                  `reachable ${when(d.verified_at)}`
                ) : (
                  "not tested"
                )}
              </span>
              {(perms.destinations || perms.manage) && (
                <div className="backup-destination-actions">
                  {perms.destinations && (
                    <button
                      onClick={() =>
                        ui.run(async () => {
                          await request(`${base}/${d.id}/test`, {});
                          ui.notify("Testing access");
                        })
                      }
                    >
                      Test
                    </button>
                  )}
                  {perms.manage && (
                    <button
                      title="Scan the destination for manifests this server does not know about"
                      onClick={() =>
                        ui.run(async () => {
                          const res = await request<{
                            imported: number;
                            existing: number;
                            invalid: string[];
                          }>(`workspaces/${workspaceId}/backup-imports`, {
                            destination_id: d.id,
                          });
                          ui.notify(
                            `Imported ${res.imported} backup${res.imported === 1 ? "" : "s"}${res.invalid.length ? `, ${res.invalid.length} invalid` : ""}`,
                          );
                        })
                      }
                    >
                      Import
                    </button>
                  )}
                  {perms.destinations && (
                    <>
                      <button onClick={() => edit(d)}>Edit</button>
                      <button
                        onClick={() =>
                          ui.run(() =>
                            request(
                              `${base}/${d.id}`,
                              { enabled: !d.enabled },
                              "PATCH",
                            ),
                          )
                        }
                      >
                        {d.enabled ? "Disable" : "Enable"}
                      </button>
                      <button
                        className="icon-button"
                        aria-label={`Delete ${d.name}`}
                        title="Delete"
                        onClick={() =>
                          ui.dialog({
                            title: `Delete ${d.name}?`,
                            description:
                              "Startship forgets this destination. Objects already stored there are left untouched.",
                            submit: "Delete destination",
                            onSubmit: () => remove(`${base}/${d.id}`),
                          })
                        }
                      >
                        <Icon name="trash" />
                      </button>
                    </>
                  )}
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

const browserZone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
};
export function PolicyEditor({
  workspaceId,
  service,
  disabled,
}: {
  workspaceId: string;
  service: Service;
  disabled?: boolean;
}) {
  const data = useBackups(workspaceId);
  if (data.isPending) return <Loading label="Loading policy…" />;
  const target = serviceTarget(data.data?.targets || [], service);
  return (
    <PolicyForm
      key={JSON.stringify(target?.policy || null)}
      workspaceId={workspaceId}
      service={service}
      targets={data.data?.targets || []}
      destinations={(data.data?.destinations || []).filter((d) => d.enabled)}
      policy={target?.policy || null}
      disabled={disabled}
    />
  );
}
function PolicyForm({
  workspaceId,
  service,
  targets,
  destinations,
  policy,
  disabled,
}: {
  workspaceId: string;
  service: Service;
  targets: BackupTarget[];
  destinations: BackupDestination[];
  policy: BackupPolicy | null;
  disabled?: boolean;
}) {
  const ui = useUI(),
    initial = {
      destination_id: policy?.destination_id || destinations[0]?.id || "",
      enabled: policy ? policy.enabled : true,
      schedule: policy ? policy.schedule : "0 3 * * *",
      timezone: policy?.timezone || browserZone(),
      keep_count: String(policy?.keep_count ?? 7),
      keep_days: String(policy?.keep_days ?? 30),
      consistency: service.node_id
        ? "stopped"
        : policy?.consistency || "paused",
      verify_mode: policy?.verify_mode || "full",
    },
    [p, setP] = useState(initial),
    [custom, setCustom] = useState(
      !presets.some((x) => x.value === initial.schedule),
    ),
    [saving, setSaving] = useState(false);
  const set = (patch: Partial<typeof p>) => setP({ ...p, ...patch });
  const count = Number(p.keep_count),
    days = Number(p.keep_days),
    valid =
      !!p.destination_id &&
      Number.isInteger(count) &&
      count >= 1 &&
      count <= 1000 &&
      Number.isInteger(days) &&
      days >= 1 &&
      days <= 3650,
    dirty = !policy || JSON.stringify(p) !== JSON.stringify(initial);
  if (!destinations.length)
    return (
      <section className="panel service-panel backup-schedule">
        <div className="service-section-head">
          <h2>Policy</h2>
          <Icon name="history" />
        </div>
        <p>
          Add a destination on the{" "}
          <Link to={`/workspace/${workspaceId}/backups`}>Backups</Link> page
          before scheduling backups.
        </p>
      </section>
    );
  return (
    <section className="panel service-panel backup-schedule">
      <div className="service-section-head">
        <h2>Policy</h2>
        <button
          type="button"
          className="service-switch"
          role="switch"
          aria-label="Scheduled backups"
          aria-checked={p.enabled}
          disabled={disabled}
          onClick={() => set({ enabled: !p.enabled })}
        >
          <span />
        </button>
      </div>
      <p>
        {p.enabled
          ? "Backups run on schedule, are verified, and older scheduled copies are rotated out. Pinned copies are always kept."
          : "Scheduling is paused. Manual backups still use this destination."}
      </p>
      <fieldset className="backup-fields" disabled={disabled}>
        <DestinationPicker
          destinations={destinations}
          value={p.destination_id}
          onChange={(v) => set({ destination_id: v })}
        />
        <ServicePicker
          label="Schedule"
          value={custom ? "custom" : p.schedule}
          disabled={disabled}
          options={[...presets, { value: "custom", label: "Custom cron…" }]}
          onChange={(v) => {
            if (v === "custom") setCustom(true);
            else {
              setCustom(false);
              set({ schedule: v });
            }
          }}
        />
        {custom && (
          <label className="backup-keep">
            <span className="service-field-label">Cron expression</span>
            <input
              value={p.schedule}
              placeholder="30 2 * * 1-5"
              aria-label="Cron expression"
              onChange={(e) => set({ schedule: e.target.value })}
            />
          </label>
        )}
        <div className="backup-time">
          <label className="backup-keep">
            <span className="service-field-label">Timezone</span>
            <input
              value={p.timezone}
              aria-label="Timezone"
              onChange={(e) => set({ timezone: e.target.value })}
            />
          </label>
          <label className="backup-keep">
            <span className="service-field-label">Keep</span>
            <input
              type="number"
              min={1}
              max={1000}
              value={p.keep_count}
              aria-label="Scheduled copies to keep"
              onChange={(e) => set({ keep_count: e.target.value })}
            />
          </label>
          <label className="backup-keep">
            <span className="service-field-label">Days</span>
            <input
              type="number"
              min={1}
              max={3650}
              value={p.keep_days}
              aria-label="Days to keep scheduled copies"
              onChange={(e) => set({ keep_days: e.target.value })}
            />
          </label>
        </div>
        <div className="backup-frequency" role="group" aria-label="Consistency">
          {(
            [
              ["paused", "Pause while copying"],
              ["stopped", "Stop while copying"],
            ] as const
          )
            .filter(([v]) => !service.node_id || v === "stopped")
            .map(([v, label]) => (
              <button
                type="button"
                key={v}
                aria-pressed={p.consistency === v}
                onClick={() => set({ consistency: v })}
              >
                {label}
              </button>
            ))}
        </div>
        <span className="small muted backup-local">
          {p.consistency === "stopped"
            ? "A running service is stopped for a crash-consistent copy and started again afterwards."
            : "The container is frozen briefly so the volume does not change mid-copy."}{" "}
          Copies older than {Number.isFinite(days) ? days : "—"} days are
          removed once more than {Number.isFinite(count) ? count : "—"} exist.
        </span>
      </fieldset>
      <div className="backup-schedule-foot">
        <span className="small muted">
          {policy?.enabled && policy.next_due
            ? `Next: ${when(policy.next_due)}`
            : "No backup scheduled"}
        </span>
        <button
          className="primary"
          disabled={!dirty || !valid || saving || disabled}
          onClick={() =>
            ui.run(async () => {
              setSaving(true);
              try {
                const t = await ensureTarget(workspaceId, targets, service);
                await request(
                  `workspaces/${workspaceId}/backup-targets/${t.id}/policy`,
                  {
                    ...p,
                    schedule: p.schedule.trim(),
                    keep_count: count,
                    keep_days: days,
                  },
                  "PUT",
                );
                ui.notify(p.enabled ? "Backup policy saved" : "Backups paused");
              } finally {
                setSaving(false);
              }
            })
          }
        >
          Save policy
        </button>
      </div>
    </section>
  );
}
function DestinationPicker({
  destinations,
  value,
  onChange,
}: {
  destinations: BackupDestination[];
  value: string;
  onChange: (v: string) => void;
}) {
  return (
    <ServicePicker
      label="Destination"
      value={value}
      options={destinations.map((d) => ({
        value: d.id,
        label: `${d.name} · ${d.kind === "s3" ? "S3" : "Local"}`,
      }))}
      onChange={onChange}
    />
  );
}
