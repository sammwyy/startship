import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { AsyncForm, ErrorMessage, Field } from "../components/ui";
import { text } from "../lib/project";
import { request } from "../services/api";
import {
  dashboardPort,
  dashboardURL,
  OnboardingReconnect,
} from "./OnboardingReconnect";
import type {
  ACMESettings,
  DashboardConfig,
  DashboardSettings,
  RouterSettings,
} from "../services/types";

const exposures = {
  keep: "Keep current listeners (all interfaces by default)",
  vpn: "VPN interface",
  tunnel: "Cloudflare Tunnel",
  proxy: "Reverse proxy",
  domain: "HTTPS admin domain",
  loopback: "Loopback only",
};
type Exposure = keyof typeof exposures;
const interfaceLabels = {
  tailscale: "Tailscale",
  wireguard: "WireGuard",
  vpn: "VPN",
  public: "Public IP",
  lan: "LAN",
  loopback: "Loopback",
};
type InterfaceKind = keyof typeof interfaceLabels;
export interface NetworkInfo {
  network: {
    interfaces:
      | {
          name: string;
          kind: InterfaceKind;
          addresses: string[];
        }[]
      | null;
    cloudflared_cli: boolean;
    cloudflared_running: boolean;
  };
  recommendation: { exposure: Exposure; interface: string; reason: string };
  suggested_public_url: string;
  default_port: string;
}

export function OnboardingNetwork({
  initial,
  mode,
  onNext,
}: {
  initial?: NetworkInfo;
  mode: "solo" | "team";
  onNext: (reconnect?: string) => void;
}) {
  const detection = useQuery({
    queryKey: ["onboarding-network", mode],
    queryFn: () => request<NetworkInfo>(`system/network-detect?mode=${mode}`),
    enabled: !initial || mode === "team",
    retry: false,
  });
  const info = detection.data ?? initial;
  const interfaces = info?.network.interfaces ?? [];
  const vpn = interfaces.filter(({ kind }) =>
    ["vpn", "tailscale", "wireguard"].includes(kind),
  );
  const [exposure, setExposure] = useState<Exposure>("keep");
  const [url, setURL] = useState<string>();
  const publicURL = url ?? info?.suggested_public_url ?? "";
  const recommendation = info?.recommendation;
  const [vpnName, setVPNName] = useState<string>();
  const selectedVPN =
    vpn.find(({ name }) => name === (vpnName ?? recommendation?.interface)) ??
    vpn[0];

  return (
    <AsyncForm
      onSubmit={async (form) => {
        const current = await request<DashboardConfig>("system/dashboard");
        const body: DashboardSettings = {
          public_url:
            url === undefined && !publicURL
              ? (current.public_url ?? "")
              : publicURL.trim(),
        };
        let reconnect: string | undefined;
        if (exposure !== "keep") {
          const port = dashboardPort(
            current.dashboard_listen,
            info?.default_port,
          );
          body.dashboard_listen = [`127.0.0.1:${port}`];
          body.dashboard_domain = "";
          body.trusted_proxies = [];
          if (exposure === "vpn") {
            const name = text(form, "vpn");
            const iface = vpn.find((item) => item.name === name);
            if (!iface?.addresses.length)
              throw new Error("Select a VPN interface.");
            body.dashboard_listen.unshift(`${iface.name}:${port}`);
            reconnect = dashboardURL(iface.addresses[0], port);
          }
          if (exposure === "tunnel" || exposure === "proxy") {
            body.trusted_proxies = ["127.0.0.1/32", "::1/128"];
          }
          if (exposure === "domain") {
            body.dashboard_domain = text(form, "domain")
              .trim()
              .toLowerCase()
              .replace(/\.$/, "");
            if (
              body.dashboard_domain.length > 253 ||
              !body.dashboard_domain.includes(".") ||
              /^\d+(?:\.\d+){3}$/.test(body.dashboard_domain) ||
              body.dashboard_domain
                .split(".")
                .some(
                  (label) =>
                    !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label),
                )
            )
              throw new Error("Enter a hostname such as admin.example.com.");
            const email = text(form, "acme_email").trim();
            const router = await request<RouterSettings>("system/router");
            if (!router.enabled)
              await request(
                "system/router",
                {
                  enabled: true,
                  http_listen: router.http_listen,
                  https_listen: router.https_listen,
                },
                "PUT",
              );
            if (email) {
              const currentACME = await request<ACMESettings>("system/acme");
              await request("system/acme", { ...currentACME, email }, "PUT");
            }
            reconnect = `https://${body.dashboard_domain}`;
          }
        }
        await request("system/dashboard", body, "PUT");
        onNext(reconnect);
      }}
    >
      <p>
        Choose how you’ll reach the dashboard. Changing listeners can disconnect
        this tab, so make sure your new route is ready first.
      </p>
      {detection.isFetching && (
        <p role="status">Detecting network interfaces…</p>
      )}
      <ErrorMessage error={!info ? detection.error : undefined} />
      {info && (
        <div className="onboarding-detection">
          <h2>Detected on this server</h2>
          {interfaces.length > 0 ||
          info.network.cloudflared_cli ||
          info.network.cloudflared_running ? (
            <ul>
              {interfaces.map((iface) => (
                <li key={iface.name}>
                  <strong>{interfaceLabels[iface.kind]}</strong> {iface.name}{" "}
                  <span>{iface.addresses.join(", ")}</span>
                </li>
              ))}
              {(info.network.cloudflared_cli ||
                info.network.cloudflared_running) && (
                <li>
                  <strong>Cloudflare Tunnel</strong>{" "}
                  {info.network.cloudflared_running ? "Running" : "Installed"}
                </li>
              )}
            </ul>
          ) : (
            <p>No network interfaces detected.</p>
          )}
          {recommendation && (
            <p>
              <strong>
                Recommended: {exposures[recommendation.exposure]}.
              </strong>{" "}
              {recommendation.reason}
            </p>
          )}
        </div>
      )}
      <label className="field field-lg">
        <span>Dashboard exposure</span>
        <select
          value={exposure}
          onChange={(e) => setExposure(e.target.value as Exposure)}
        >
          {Object.entries(exposures).map(([key, label]) => (
            <option
              key={key}
              value={key}
              disabled={key === "vpn" && !vpn.length}
            >
              {label}
            </option>
          ))}
        </select>
      </label>
      {exposure === "vpn" && (
        <label className="field field-lg">
          <span>VPN interface</span>
          <select
            name="vpn"
            value={selectedVPN?.name ?? ""}
            onChange={(e) => setVPNName(e.target.value)}
            required
          >
            {vpn.map((iface) => (
              <option key={iface.name}>{iface.name}</option>
            ))}
          </select>
        </label>
      )}
      {exposure === "tunnel" && (
        <p>
          Point your Cloudflare Tunnel at the server’s loopback dashboard
          listener and protect it with Cloudflare Access.
        </p>
      )}
      {exposure === "proxy" && (
        <p>
          Point a reverse proxy on this server at the loopback dashboard
          listener.
        </p>
      )}
      {(exposure === "vpn" || exposure === "loopback") && (
        <OnboardingReconnect
          exposure={exposure}
          addresses={selectedVPN?.addresses ?? []}
          defaultPort={info?.default_port}
        />
      )}
      {exposure === "domain" && (
        <>
          <p>
            Point your domain’s DNS at this server and allow incoming HTTP and
            HTTPS for automatic certificates.
          </p>
          <Field
            className="field-lg"
            label="HTTPS admin domain"
            name="domain"
            placeholder="admin.example.com"
            required
          />
          <Field
            className="field-lg"
            label="ACME email (optional)"
            name="acme_email"
            type="email"
            autoComplete="email"
          />
        </>
      )}
      <Field
        className="field-lg"
        label="Public Webhook URL (optional)"
        type="url"
        placeholder="https://hooks.example.com"
        value={publicURL}
        onChange={(e) => setURL(e.target.value)}
      />
      <button className="primary button-brand button-lg" type="submit">
        Apply network settings
      </button>
      <button className="ghost" type="button" onClick={() => onNext()}>
        Skip and keep current settings
      </button>
    </AsyncForm>
  );
}
