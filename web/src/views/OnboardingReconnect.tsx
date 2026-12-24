import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ErrorMessage } from "../components/ui";
import { queries } from "../services/queries";

export function dashboardPort(listen: string[], fallback?: string) {
  return listen[0]?.split(":").at(-1) || fallback || "9000";
}

export function dashboardURL(address: string, port: string) {
  return `http://${address.includes(":") ? `[${address}]` : address}:${port}`;
}

function tabImpact(port: string, vpnAddresses: string[]) {
  const { hostname, host, protocol } = window.location;
  const name = hostname.replace(/^\[|\]$/g, "");
  const tabPort =
    window.location.port || (protocol === "https:" ? "443" : "80");
  if (name === "localhost" || name === "127.0.0.1")
    return `This tab uses the local address ${host}. 127.0.0.1:${port} stays a listener, but a tunnel or forward to any other server address will stop working.`;
  if (tabPort === port && vpnAddresses.includes(name))
    return `This tab uses ${host}, which remains a listener address on the selected VPN interface.`;
  if (/^\d+(\.\d+){3}$/.test(name) || name.includes(":"))
    return `Expect this tab to disconnect: ${host} is not one of the new listener addresses.`;
  return `This tab may disconnect. This preview can’t tell whether ${host} leads to one of the new listeners.`;
}

function Instructions({ value }: { value: string }) {
  const block = useRef<HTMLPreElement>(null);
  const [status, setStatus] = useState("");
  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setStatus("Copied.");
    } catch {
      window.getSelection()?.selectAllChildren(block.current!);
      setStatus(
        "Couldn’t copy automatically. The text is selected; copy it manually.",
      );
    }
  }
  return (
    <>
      <pre ref={block}>{value}</pre>
      <button type="button" onClick={copy}>
        Copy instructions
      </button>
      <p role="status">{status}</p>
    </>
  );
}

export function OnboardingReconnect({
  exposure,
  addresses,
  defaultPort,
}: {
  exposure: "vpn" | "loopback";
  addresses: string[];
  defaultPort?: string;
}) {
  const current = useQuery(queries.dashboard());
  let content = <p role="status">Reading the current dashboard port…</p>;
  if (current.data) {
    const port = dashboardPort(current.data.dashboard_listen, defaultPort);
    const address = addresses[0]?.startsWith("fe80:")
      ? undefined
      : addresses[0];
    const tunnel = `ssh -L ${port}:127.0.0.1:${port} USER@THIS_SERVER`;
    const local = `http://localhost:${port}`;
    const instructions =
      exposure === "loopback"
        ? `${tunnel}\nThen open ${local}`
        : [
            address &&
              `From a device on the VPN, open ${dashboardURL(address, port)}`,
            `SSH fallback: ${tunnel}\nThen open ${local}`,
          ]
            .filter(Boolean)
            .join("\n\n");
    content = (
      <>
        <p>{tabImpact(port, exposure === "vpn" ? addresses : [])}</p>
        {exposure === "loopback" && (
          <p>
            Only clients on this server can connect directly. From your own
            computer, use SSH port forwarding.
          </p>
        )}
        {exposure === "vpn" && !address && (
          <p>This interface has no address that can be opened in a browser.</p>
        )}
        <Instructions key={instructions} value={instructions} />
        <p>
          Save these before applying. SSH needs your own login in place of
          USER@THIS_SERVER. Startship hasn’t tested either route from your
          device. You’ll need to sign in again at a new address.
        </p>
      </>
    );
  } else if (current.error) {
    content = (
      <>
        <ErrorMessage error={current.error} />
        <p>
          The next address can’t be shown because the current dashboard port
          couldn’t be read.
        </p>
      </>
    );
  }
  return (
    <section
      className="onboarding-note onboarding-reconnect"
      aria-labelledby="onboarding-reconnect-title"
    >
      <h2 id="onboarding-reconnect-title">Reconnecting after you apply</h2>
      {content}
    </section>
  );
}
