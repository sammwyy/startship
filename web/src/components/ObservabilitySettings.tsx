import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { request } from "../services/api";
import { useUI } from "../providers/UIProvider";
import { AsyncForm, ErrorMessage, Field, Loading } from "./ui";

interface ExportSettings {
  enabled: boolean;
  endpoint: string;
  workspaces: string[];
  include_node: boolean;
  include_logs: boolean;
  has_credential: boolean;
}
interface Retention {
  minute_days: number;
  hour_days: number;
  log_days: number;
  log_bytes: number;
}
interface Policy extends Retention {
  version: number;
  effective: Retention;
  export?: ExportSettings;
}
interface Probe {
  id: string;
  state: "pending" | "completed" | "failed";
}

export function ObservabilitySettings({ workspace }: { workspace?: string }) {
  const ui = useUI();
  const client = useQueryClient();
  const path = workspace
    ? `workspaces/${workspace}/observability`
    : "system/observability";
  const query = useQuery({
    queryKey: [path],
    queryFn: () => request<Policy>(path),
  });
  const [probe, setProbe] = useState<Probe>();
  const [probeError, setProbeError] = useState<unknown>();
  const [checking, setChecking] = useState(false);
  const p = query.data;
  async function testExport() {
    setChecking(true);
    setProbeError(undefined);
    try {
      setProbe(
        await (probe?.state === "pending"
          ? request<Probe>(`${path}/export/test/${probe.id}`)
          : request<Probe>(`${path}/export/test`, {})),
      );
    } catch (error) {
      setProbeError(error);
    } finally {
      setChecking(false);
    }
  }
  return (
    <section className="panel panel-pad" aria-label="Observability settings">
      <div className="section-head">
        <div>
          <h2>Observability</h2>
          <p className="small muted">
            {workspace
              ? "Set history retention for this workspace, within platform limits."
              : "Set history retention limits for workspaces and this host."}
          </p>
        </div>
      </div>
      <ErrorMessage error={query.error} />
      {!p && query.isPending && (
        <Loading label="Loading observability settings…" />
      )}
      {p && (
        <AsyncForm
          key={`${path}:${p.version}`}
          onSubmit={async (form) => {
            const body: Retention & {
              version: number;
              export?: Omit<ExportSettings, "has_credential">;
              export_credential?: string;
            } = {
              version: p.version,
              minute_days: Number(form.get("minute_days")),
              hour_days: Number(form.get("hour_days")),
              log_days: Number(form.get("log_days")),
              log_bytes: Number(form.get("log_bytes")),
            };
            if (!workspace) {
              body.export = {
                enabled: form.has("enabled"),
                endpoint: String(form.get("endpoint") ?? "").trim(),
                workspaces: String(form.get("workspaces") ?? "")
                  .split(",")
                  .map((id) => id.trim())
                  .filter(Boolean),
                include_node: form.has("include_node"),
                include_logs: form.has("include_logs"),
              };
              const token = String(form.get("export_credential") ?? "");
              if (form.has("clear_credential")) body.export_credential = "";
              else if (token) body.export_credential = token;
            }
            client.setQueryData(
              [path],
              await request<Policy>(path, body, "PUT"),
            );
            ui.notify("Observability policy saved");
          }}
        >
          <div className="form-grid">
            <Field
              label="Minute retention (days)"
              name="minute_days"
              type="number"
              min={0}
              max={7}
              defaultValue={p.minute_days}
              required
            />
            <Field
              label="Hourly retention (days)"
              name="hour_days"
              type="number"
              min={0}
              max={30}
              defaultValue={p.hour_days}
              required
            />
            <Field
              label="Runtime log retention (days)"
              name="log_days"
              type="number"
              min={0}
              max={7}
              defaultValue={p.log_days}
              required
            />
            <Field
              label="Runtime log limit (bytes)"
              name="log_bytes"
              type="number"
              min={0}
              max={16777216}
              defaultValue={p.log_bytes}
              required
            />
          </div>
          <p className="small muted">
            Use 0 to disable a retention tier. Retained runtime output may still
            contain sensitive information written by applications.
          </p>
          {workspace && (
            <p className="small muted">
              Effective retention: {p.effective.minute_days} days minute,{" "}
              {p.effective.hour_days} days hourly, {p.effective.log_days} days
              runtime logs (up to {p.effective.log_bytes.toLocaleString()}{" "}
              bytes).
            </p>
          )}
          {!workspace && (
            <fieldset>
              <legend>OTLP export</legend>
              <p className="small muted">
                Opt in to HTTPS export. Only the listed workspaces and optional
                local node are included.
              </p>
              <div className="form-grid">
                <Field
                  label="Collector base URL"
                  name="endpoint"
                  type="url"
                  placeholder="https://collector.example"
                  defaultValue={p.export?.endpoint}
                />
                <Field
                  label="Allowed workspace IDs (comma separated)"
                  name="workspaces"
                  defaultValue={p.export?.workspaces.join(", ")}
                />
                <Field
                  label="Collector bearer token"
                  name="export_credential"
                  type="password"
                  autoComplete="new-password"
                  placeholder={
                    p.export?.has_credential
                      ? "Stored · leave blank to keep"
                      : "No token stored"
                  }
                />
              </div>
              <div className="row">
                <label>
                  <input
                    type="checkbox"
                    name="enabled"
                    defaultChecked={p.export?.enabled}
                  />{" "}
                  Enable export
                </label>
                <label>
                  <input
                    type="checkbox"
                    name="include_node"
                    defaultChecked={p.export?.include_node}
                  />{" "}
                  Include host metrics
                </label>
                <label>
                  <input
                    type="checkbox"
                    name="include_logs"
                    defaultChecked={p.export?.include_logs}
                  />{" "}
                  Include retained logs
                </label>
                {p.export?.has_credential && (
                  <label>
                    <input type="checkbox" name="clear_credential" /> Remove
                    stored token
                  </label>
                )}
              </div>
            </fieldset>
          )}
          <button className="primary">Save observability policy</button>
        </AsyncForm>
      )}
      {!workspace && p?.export?.has_credential && (
        <div className="row">
          <button
            className="button"
            disabled={checking}
            onClick={() => void testExport()}
          >
            {probe?.state === "pending"
              ? "Check test result"
              : "Test collector"}
          </button>
          {probe && (
            <span className="small muted" role="status">
              {probe.state === "pending"
                ? "Test requested"
                : probe.state === "completed"
                  ? "Collector accepted the probe"
                  : "Collector probe failed"}
            </span>
          )}
          <ErrorMessage error={probeError} />
        </div>
      )}
    </section>
  );
}
