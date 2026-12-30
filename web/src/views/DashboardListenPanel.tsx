import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ListenAddressPicker } from "../components/ListenAddressPicker";
import { ErrorMessage, Field, Loading } from "../components/ui";
import { useLiveStatus, useLiveSubscription } from "../providers/LiveProvider";
import { useSession } from "../providers/SessionProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import type { DashboardConfig, DashboardSettings } from "../services/types";

function httpsStatusLabel(status?: string): string {
  switch (status) {
    case "active":
      return "Active";
    case "pending":
      return "Pending ACME issuance";
    case "failed":
      return "Certificate issuance failed";
    case "acme_unconfigured":
      return "ACME email not configured";
    case "router_disabled":
      return "Router disabled";
    default:
      return "Not configured";
  }
}

function usesPlainHTTP(value: string): boolean {
  const address = value.trim();
  if (/^http:\/\//i.test(address)) return true;
  if (address.includes("://")) return false;
  return (
    /^\d{1,3}(\.\d{1,3}){3}(?::\d+)?\/?$/.test(address) ||
    (address.match(/:/g)?.length ?? 0) > 1
  );
}

export function DashboardListenPanel() {
  const { user } = useSession();
  const connection = useLiveStatus();
  const admin = !!user?.platform_admin;
  const client = useQueryClient();
  const query = queries.dashboard();
  const status = useQuery(query);
  const interfacesQuery = useQuery(queries.interfaces());
  useLiveSubscription({ topic: "system_dashboard" });
  const [draft, setDraft] = useState<string>();
  const [domainDraft, setDomainDraft] = useState<string>();
  const [proxiesDraft, setProxiesDraft] = useState<string>();
  const [publicURLDraft, setPublicURLDraft] = useState<string>();
  const save = useMutation({
    mutationFn: (body: DashboardSettings) =>
      request<DashboardConfig>("system/dashboard", body, "PUT"),
    onSuccess: (data) => {
      void client.cancelQueries({ queryKey: query.queryKey, exact: true });
      client.setQueryData(query.queryKey, data);
      setDraft(undefined);
      setDomainDraft(undefined);
      setProxiesDraft(undefined);
      setPublicURLDraft(undefined);
      if (
        (data.public_url ?? "") !== savedPublicURL ||
        (!data.public_url && (data.dashboard_domain ?? "") !== savedDomain)
      )
        void client.invalidateQueries({
          queryKey: queries.githubApp().queryKey,
        });
    },
  });
  const cfg = status.data;
  const sync = save.data?.github_webhook_sync;
  const value =
    (admin ? draft : undefined) ?? cfg?.dashboard_listen.join(", ") ?? "";
  const addresses = value
    .split(",")
    .map((entry) => entry.trim())
    .filter(Boolean);
  const listenChanged =
    !!cfg && addresses.join(",") !== cfg.dashboard_listen.join(",");

  const savedDomain = cfg?.dashboard_domain ?? "";
  const domainValue = (admin ? domainDraft : undefined) ?? savedDomain;
  const nextDomain = domainValue.trim();
  const domainChanged = !!cfg && nextDomain !== savedDomain;

  const savedProxies = cfg?.trusted_proxies ?? [];
  const proxiesValue =
    (admin ? proxiesDraft : undefined) ?? savedProxies.join(", ");
  const nextProxies = proxiesValue
    .split(",")
    .map((entry) => entry.trim())
    .filter(Boolean);
  const proxiesChanged =
    !!cfg && nextProxies.join(",") !== savedProxies.join(",");

  const savedPublicURL = cfg?.public_url ?? "";
  const publicURL = (admin ? publicURLDraft : undefined) ?? savedPublicURL;
  const publicURLUsesHTTP = usesPlainHTTP(publicURL);
  const publicURLChanged = !!cfg && publicURL.trim() !== savedPublicURL;
  const changed =
    listenChanged || domainChanged || proxiesChanged || publicURLChanged;
  const interfaces = interfacesQuery.data?.interfaces ?? [];

  return (
    <section
      className="panel panel-pad"
      aria-labelledby="dashboard-listen-title"
    >
      <div className="section-head">
        <div>
          <h2 id="dashboard-listen-title">Dashboard</h2>
          <p className="small muted">
            Admin panel and API listen interface, HTTPS admin domain, and
            trusted reverse proxies.
          </p>
        </div>
        <p className="small muted">
          Dashboard connection:{" "}
          {connection === "connected"
            ? "Connected"
            : connection === "disconnected"
              ? "Disconnected"
              : "Connecting…"}
        </p>
      </div>
      {status.isPending && <Loading />}
      <ErrorMessage error={status.error} />
      {cfg && (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            if (admin && changed && !save.isPending) {
              const body: DashboardSettings = {};
              if (listenChanged) body.dashboard_listen = addresses;
              if (domainChanged) body.dashboard_domain = nextDomain;
              if (proxiesChanged) body.trusted_proxies = nextProxies;
              if (publicURLChanged) body.public_url = publicURL.trim();
              save.mutate(body);
            }
          }}
        >
          <div className="router-listen">
            <ListenAddressPicker
              id="dashboard-listen"
              label="Dashboard listen addresses"
              defaultPort="9000"
              value={value}
              interfaces={interfaces}
              readOnly={!admin}
              disabled={save.isPending}
              onChange={(next) => {
                setDraft(next);
                if (save.isError) save.reset();
              }}
            />
          </div>
          {admin && listenChanged && (
            <p className="note router-warning">
              Saving closes the previous dashboard listener. Make sure the new
              interface and port are reachable from your browser.
            </p>
          )}
          <div className="field-grid">
            <div>
              <Field
                label="HTTPS admin domain"
                aria-label="HTTPS admin domain"
                placeholder="panel.example.com"
                value={domainValue}
                readOnly={!admin}
                disabled={save.isPending}
                onChange={(event) => {
                  setDomainDraft(event.target.value);
                  if (save.isError) save.reset();
                }}
              />
              <p className="small muted">
                Optional hostname served over automatic ACME HTTPS via the
                router (HTTP-01).
              </p>
            </div>
            <div>
              <Field
                label="Trusted proxy CIDRs"
                aria-label="Trusted proxy CIDRs"
                placeholder="127.0.0.1/32, 10.0.0.0/8"
                value={proxiesValue}
                readOnly={!admin}
                disabled={save.isPending}
                onChange={(event) => {
                  setProxiesDraft(event.target.value);
                  if (save.isError) save.reset();
                }}
              />
              <p className="small muted">
                Comma-separated CIDRs allowed to forward X-Forwarded-Proto and
                client IPs.
              </p>
            </div>
          </div>
          {cfg.https?.configured && (
            <dl className="kv">
              <dt>Admin HTTPS</dt>
              <dd>
                {httpsStatusLabel(cfg.https.status)}
                {cfg.https.issuer ? ` · ${cfg.https.issuer}` : ""}
                {cfg.https.not_after ? ` · expires ${cfg.https.not_after}` : ""}
              </dd>
              {cfg.https.last_error && (
                <>
                  <dt>Last ACME error</dt>
                  <dd>{cfg.https.last_error}</dd>
                </>
              )}
            </dl>
          )}
          <Field
            label="Public webhook URL"
            aria-describedby={
              publicURLUsesHTTP
                ? "public-webhook-help public-webhook-http-warning"
                : "public-webhook-help"
            }
            placeholder="https://hooks.example.com or 203.0.113.10"
            value={publicURL}
            readOnly={!admin}
            disabled={save.isPending}
            onChange={(event) => {
              setPublicURLDraft(event.target.value);
              if (save.isError) save.reset();
            }}
          />
          <p className="small muted" id="public-webhook-help">
            Optional. The router serves GitHub webhooks on this host, never the
            dashboard or internal API. Startship uses it for GitHub App
            webhooks. Update any manually configured project webhooks using the
            Payload URL on the project’s Source page. HTTPS domains use the
            router’s ACME settings.
          </p>
          {publicURLUsesHTTP && (
            <p className="note router-warning" id="public-webhook-http-warning">
              HTTP sends GitHub webhook payloads unencrypted. GitHub signs the
              payload, but the signature does not encrypt it. Use an HTTPS
              domain for encrypted delivery.
            </p>
          )}
          {admin && !savedPublicURL && cfg.suggested_public_url && (
            <>
              <button
                type="button"
                disabled={save.isPending}
                onClick={() => setPublicURLDraft(cfg.suggested_public_url)}
              >
                Use detected address: {cfg.suggested_public_url}
              </button>
              <p className="small muted">
                Startship has not checked whether this address is reachable from
                the internet.
              </p>
            </>
          )}
          <ErrorMessage error={save.error} />
          {sync?.synced ? (
            <p className="note" role="status">
              GitHub App webhook synced to <code>{sync.webhook_url}</code>.
            </p>
          ) : sync?.error ? (
            <p className="note router-warning" role="alert">
              Dashboard settings saved, but the GitHub App webhook could not be
              synced: {sync.error}. Retry in{" "}
              <Link to="/system/github">GitHub App settings</Link>.
            </p>
          ) : null}
          {admin ? (
            <div className="form-actions">
              <button className="primary" disabled={!changed || save.isPending}>
                {save.isPending ? "Saving…" : "Save"}
              </button>
            </div>
          ) : (
            <p className="small muted">
              Only Platform Admins can change the dashboard settings.
            </p>
          )}
        </form>
      )}
    </section>
  );
}
