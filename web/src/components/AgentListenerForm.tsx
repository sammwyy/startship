import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { ServicePicker } from "./ServiceUI";
import { ErrorMessage, Field, Loading } from "./ui";

interface Settings {
  enabled: boolean;
  addr: string;
  url: string;
  tailscale_only: boolean;
}

interface Listener extends Settings {
  active: boolean;
  tailscale: { ip?: string; dns?: string };
}

export function AgentListenerForm({ onSaved }: { onSaved: () => void }) {
  const ui = useUI();
  const [draft, setDraft] = useState<Settings | null>(null);
  const listener = useQuery({
    queryKey: ["system/nodes/listener"],
    queryFn: () => request<Listener>("system/nodes/listener"),
  });
  if (!listener.data)
    return listener.error ? (
      <ErrorMessage error={listener.error} />
    ) : (
      <Loading />
    );
  const current = listener.data;
  const { ip, dns } = current.tailscale;
  const value =
    draft ??
    (current.addr || current.url || current.enabled
      ? current
      : { enabled: false, addr: ":8443", url: "", tailscale_only: true });
  const port = value.addr.split(":").at(-1) || "8443";
  const choices = [dns, ip].filter((host): host is string => Boolean(host));
  const update = (patch: Partial<Settings>) => setDraft({ ...value, ...patch });

  return (
    <section className="panel panel-pad" aria-labelledby="agent-listener-title">
      <div className="section-head">
        <h2 id="agent-listener-title">Agent listener</h2>
        <span className="small muted">
          {current.active ? "Listening" : "Not listening"}
        </span>
      </div>
      <form
        onSubmit={(event) => {
          event.preventDefault();
          ui.run(async () => {
            const { enabled, addr, url, tailscale_only } = value;
            await request(
              "system/nodes/listener",
              { enabled, addr, url, tailscale_only },
              "PUT",
            );
            await listener.refetch();
            setDraft(null);
            onSaved();
            ui.notify("Agent listener saved");
          });
        }}
      >
        <label className="check-row">
          <input
            type="checkbox"
            checked={value.enabled}
            onChange={(event) =>
              update({
                enabled: event.target.checked,
                url:
                  value.url ||
                  (value.tailscale_only && choices[0]
                    ? `https://${choices[0]}:${port}`
                    : ""),
              })
            }
          />
          Enable agent listener
        </label>
        <ServicePicker
          label="Agent network"
          value={value.tailscale_only ? "tailnet" : "public"}
          options={[
            { value: "tailnet", label: "Tailscale only" },
            { value: "public", label: "Public URL" },
          ]}
          onChange={(mode) =>
            update({
              tailscale_only: mode === "tailnet",
              addr: ":8443",
              url:
                mode === "tailnet" && choices[0]
                  ? `https://${choices[0]}:8443`
                  : "",
            })
          }
        />
        {value.tailscale_only ? (
          <>
            <Field
              label="Listener port"
              value={port}
              type="number"
              min={1}
              max={65535}
              required={value.enabled}
              onChange={(event) => {
                const next = event.target.value;
                const host =
                  choices.find(
                    (item) => value.url === `https://${item}:${port}`,
                  ) ?? choices[0];
                update({
                  addr: `:${next}`,
                  url: host ? `https://${host}:${next}` : "",
                });
              }}
            />
            {ip ? (
              <ServicePicker
                label="Advertised endpoint"
                value={value.url}
                options={choices.map((host) => ({
                  value: `https://${host}:${port}`,
                  label: host,
                }))}
                onChange={(url) => update({ url })}
              />
            ) : (
              <p className="note">
                Tailscale was not detected. Start Tailscale on this host, then
                reopen these settings. No public endpoint will be used.
              </p>
            )}
          </>
        ) : (
          <>
            <Field
              label="Bind address"
              value={value.addr}
              onChange={(event) => update({ addr: event.target.value })}
              required={value.enabled}
            />
            <Field
              label="Advertised HTTPS URL"
              type="url"
              value={value.url}
              onChange={(event) => update({ url: event.target.value })}
              required={value.enabled}
            />
          </>
        )}
        <div className="section-head">
          <button
            className="button primary"
            type="submit"
            disabled={value.enabled && value.tailscale_only && !ip}
          >
            Save listener
          </button>
        </div>
      </form>
    </section>
  );
}
