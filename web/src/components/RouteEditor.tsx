import { useId, useState } from "react";
import { Link } from "react-router-dom";
import type {
  Container,
  Certificate,
  DomainRoute,
  WorkspaceDomain,
} from "../services/types";
import { domainPatterns } from "./HostPicker";
import { normalizeDomainName } from "../lib/domains";
import { AsyncForm, Field } from "./ui";
import { Icon } from "./Icon";
import { certificateCovers, certificateUsable } from "../services/certificates";
import { CertificatePicker } from "./CertificatePicker";
import { ServicePicker } from "./ServiceUI";

export interface RouteInput {
  host: string;
  container_id: string;
  path_prefix: string;
  port: number;
  strip_prefix: boolean;
  certificate_id: string;
  force_https: boolean;
}

export function RouteEditor({
  containers,
  domains,
  route,
  admin,
  certificates = [],
  certificatesAvailable = true,
  workspaceId,
  onSave,
  onCancel,
}: {
  containers: Container[];
  domains: WorkspaceDomain[];
  route?: DomainRoute;
  admin?: boolean;
  certificates?: Certificate[];
  certificatesAvailable?: boolean;
  workspaceId?: string;
  onSave: (data: RouteInput) => Promise<void>;
  onCancel: () => void;
}) {
  const suggestionsId = useId();
  const previous = route?.container_id || route?.app_id;
  const previousAvailable = containers.some((c) => c.id === previous);
  const initial = previousAvailable ? previous! : containers[0]?.id || "";
  const [containerId, setContainerId] = useState(initial);
  const target = containers.find((c) => c.id === containerId);
  const detectedPort = target?.port || 8080;
  const [port, setPort] = useState(String(route?.port || detectedPort));
  const [path, setPath] = useState(route?.path_prefix || "/");
  const [host, setHost] = useState(route?.host || "");
  const normalizedHost = normalizeDomainName(host);
  const [strip, setStrip] = useState(route?.strip_prefix || false);
  const [certificateId, setCertificateId] = useState(
    route?.certificate_id || "",
  );
  const [createdCertificates, setCreatedCertificates] = useState<Certificate[]>(
    [],
  );
  const [forceHTTPS, setForceHTTPS] = useState(route?.force_https || false);
  const allCertificates = [
    ...certificates,
    ...createdCertificates.filter(
      (c) => !certificates.some((x) => x.id === c.id),
    ),
  ];
  const matching = allCertificates.filter((certificate) =>
    certificateCovers(certificate, normalizedHost),
  );
  const secure = matching.some(
    (certificate) =>
      (!certificateId || certificate.id === certificateId) &&
      certificateUsable(certificate),
  );
  const available =
    !!target &&
    !!normalizedHost &&
    (!!domains.length || !!admin || !!route?.host);
  const previewPath = path.startsWith("/") ? path : `/${path}`;
  return (
    <section
      className="panel route-editor"
      aria-labelledby="route-editor-title"
    >
      <div className="route-editor-heading">
        <div>
          <h3 id="route-editor-title">
            {route ? "Edit route" : "Connect a domain"}
          </h3>
          <p className="small muted">
            Enter a hostname. We’ll use the detected container and port.
          </p>
        </div>
        <button
          type="button"
          className="icon-button"
          aria-label="Close route editor"
          onClick={onCancel}
        >
          <Icon name="close" />
        </button>
      </div>
      <AsyncForm
        clearErrorOnChange
        onSubmit={async () => {
          if (!available)
            throw new Error(
              "Choose an available container and workspace domain.",
            );
          await onSave({
            host: normalizedHost,
            container_id: containerId,
            path_prefix: path.startsWith("/") ? path : `/${path}`,
            port: Number(port) === detectedPort ? 0 : Number(port),
            strip_prefix: strip,
            certificate_id: certificateId,
            force_https: forceHTTPS,
          });
        }}
      >
        {previous && !previousAvailable && (
          <p className="note">
            The previous container is unavailable. Choose the new destination
            before saving.
          </p>
        )}
        <div className="route-editor-grid">
          <div className="route-editor-section">
            <div className="route-step">
              <Icon name="globe" />
              <strong>Public address</strong>
            </div>
            <Field
              label="Hostname"
              name="host"
              value={host}
              onChange={(event) => setHost(event.target.value)}
              onBlur={() => setHost(normalizedHost)}
              placeholder={
                domains[0]?.subdomains
                  ? `app.${domains[0].name}`
                  : domains[0]?.name || "app.example.com"
              }
              list={suggestionsId}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              autoFocus
              required
            />
            <datalist id={suggestionsId}>
              {domains
                .filter((domain) => domain.apex)
                .map((domain) => (
                  <option key={domain.id} value={domain.name} />
                ))}
            </datalist>
            <p className="small muted">
              {admin
                ? "Your platform’s domain policies apply."
                : domains.length
                  ? `Available to this project: ${domains.flatMap(domainPatterns).join(", ")}.`
                  : "Ask a workspace domain manager to assign a hostname to this project."}
              {workspaceId && (
                <>
                  {" "}
                  Manage access in{" "}
                  <Link
                    className="text-link"
                    to={`/workspace/${workspaceId}/domains`}
                  >
                    Workspace Domains
                  </Link>
                  .
                </>
              )}
            </p>
            {!!route?.host &&
              !admin &&
              !domains.some(
                (domain) =>
                  (domain.apex && domain.name === normalizedHost) ||
                  (domain.subdomains &&
                    normalizedHost.endsWith(`.${domain.name}`)),
              ) &&
              normalizedHost === route.host && (
                <p className="small muted">
                  This hostname is outside the workspace’s registered domains.
                  You can keep it on this existing route, or enter an available
                  hostname.
                </p>
              )}
          </div>
          <div className="route-editor-section">
            <div className="route-step">
              <Icon name="box" />
              <strong>Forward to</strong>
            </div>
            {containers.length > 1 ? (
              <ServicePicker
                label="Container"
                value={containerId}
                options={containers.map((container) => ({
                  value: container.id,
                  label: container.name,
                }))}
                onChange={(value) => {
                  setContainerId(value);
                  setPort(
                    String(
                      containers.find((container) => container.id === value)
                        ?.port || 8080,
                    ),
                  );
                }}
              />
            ) : (
              <div className="route-auto-target">
                <strong>
                  {target?.name || "Container unavailable"}
                  {target && `:${detectedPort}`}
                </strong>
                <span className="small muted">
                  {target
                    ? "Detected automatically"
                    : "Deploy a container before connecting a domain."}
                </span>
              </div>
            )}
          </div>
        </div>
        <details
          className="route-advanced"
          open={!!route?.certificate_id || !!route?.force_https || undefined}
        >
          <summary>HTTPS and certificates</summary>
          <CertificatePicker
            host={normalizedHost}
            domains={domains}
            admin={admin}
            workspaceId={workspaceId}
            certificates={allCertificates}
            available={certificatesAvailable}
            value={certificateId}
            onChange={setCertificateId}
            onCreated={(certificate) =>
              setCreatedCertificates((prev) =>
                prev.some((c) => c.id === certificate.id)
                  ? prev
                  : [...prev, certificate],
              )
            }
          />
          <label className="inline-check">
            <input
              type="checkbox"
              name="force_https"
              checked={forceHTTPS}
              onChange={(event) => setForceHTTPS(event.target.checked)}
            />
            Force HTTPS
          </label>
          <p className="small muted">
            Redirect HTTP to HTTPS. A usable certificate must be available; ACME
            validation remains reachable over HTTP.
          </p>
        </details>
        <div className="route-preview" aria-live="polite">
          <span>
            <Icon name={secure ? "lock" : "globe"} />
            <span className="muted">
              {secure || forceHTTPS ? "https://" : "http://"}
            </span>
            <strong>
              {normalizedHost || "your-domain.com"}
              {previewPath}
            </strong>
          </span>
          <Icon name="next" />
          <span>
            <Icon name="box" />
            {target?.name || "Choose a container"}
            <strong>:{port || detectedPort}</strong>
          </span>
        </div>
        <details
          className="route-advanced"
          open={
            (!!route &&
              (route.path_prefix !== "/" ||
                !!route.port ||
                !!route.strip_prefix)) ||
            undefined
          }
        >
          <summary>Path and port settings</summary>
          <div className="split">
            <Field
              label="Path"
              name="path_prefix"
              value={path}
              onChange={(event) => setPath(event.target.value)}
              placeholder="/"
              required
            />
            <Field
              label="Container port"
              name="port"
              type="number"
              min={1}
              max={65535}
              required
              value={port}
              onChange={(event) => setPort(event.target.value)}
            />
          </div>
          <p className="small muted">
            Use / for the whole site, or /api for a specific path. Detected
            port: {detectedPort}.
          </p>
          <label className="inline-check">
            <input
              type="checkbox"
              name="strip_prefix"
              checked={strip}
              onChange={(e) => setStrip(e.target.checked)}
            />
            Remove the path prefix before forwarding
          </label>
          <p className="small muted">
            {strip
              ? `A request to ${previewPath.replace(/\/$/, "")}/health reaches the container as /health.`
              : "The container receives the original request path, unchanged."}
          </p>
        </details>
        <div className="route-editor-footer">
          <p className="small muted">
            Point this hostname’s DNS A/AAAA record to your server.
          </p>
          <div className="form-actions">
            <button type="button" onClick={onCancel}>
              Cancel
            </button>
            <button type="submit" className="primary" disabled={!available}>
              {route ? "Save route" : "Connect domain"}
            </button>
          </div>
        </div>
      </AsyncForm>
    </section>
  );
}
