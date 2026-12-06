import { useState } from "react";
import { AsyncForm, Field } from "../../components/ui";
import { request } from "../../services/api";
import type {
  DeploymentEnvironment,
  MaintenanceResponse,
} from "../../services/types";
import "./MaintenanceCard.css";

const DEFAULT_HEADLINE = "Scheduled maintenance";
const DEFAULT_MESSAGE =
  "We are performing scheduled maintenance and will be back shortly.";

function formatRetryWindow(seconds: number): string {
  const effective = seconds > 0 ? seconds : 300;
  if (effective < 60) return `${effective}s`;
  if (effective < 3600) {
    const mins = Math.floor(effective / 60);
    return mins === 1 ? "1 minute" : `${mins} minutes`;
  }
  const hours = Math.floor(effective / 3600);
  return hours === 1 ? "1 hour" : `${hours} hours`;
}

function parseBypassList(raw: string): string[] {
  return raw
    .split(/[\n,]+/)
    .map((entry) => entry.trim())
    .filter(Boolean);
}

function generateBypassToken(): string {
  const bytes = new Uint8Array(16);
  if (typeof crypto !== "undefined" && crypto.getRandomValues) {
    crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < bytes.length; i++) {
      bytes[i] = Math.floor(Math.random() * 256);
    }
  }
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

export function MaintenanceCard({
  path,
  environment,
  host,
  editable,
  onSave,
}: {
  path: string;
  environment: DeploymentEnvironment;
  host?: string;
  editable: boolean;
  onSave: (message: string) => Promise<void>;
}) {
  const current = environment.maintenance;
  const [enabled, setEnabled] = useState(Boolean(current?.enabled));
  const [headline, setHeadline] = useState(current?.headline ?? "");
  const [message, setMessage] = useState(current?.message ?? "");
  const [retryAfter, setRetryAfter] = useState(
    current?.retry_after_seconds ? String(current.retry_after_seconds) : "",
  );
  const [eta, setEta] = useState(current?.eta ?? "");
  const [bypassCidrs, setBypassCidrs] = useState(
    (current?.bypass_cidrs ?? []).join(", "),
  );
  const [bypassToken, setBypassToken] = useState(current?.bypass_token ?? "");
  const [pauseCron, setPauseCron] = useState(Boolean(current?.pause_cron));
  const [stopContainers, setStopContainers] = useState(
    Boolean(current?.stop_containers),
  );
  const [runtimeError, setRuntimeError] = useState("");
  const [previewTheme, setPreviewTheme] = useState<"dark" | "light">("dark");
  const [toggling, setToggling] = useState(false);

  const retrySeconds = Number.parseInt(retryAfter, 10) || 0;
  const previewHeadline = headline.trim() || DEFAULT_HEADLINE;
  const previewMessage = message.trim() || DEFAULT_MESSAGE;

  async function save(nextEnabled: boolean, notice: string) {
    setRuntimeError("");
    const result = await request<MaintenanceResponse | undefined>(
      `${path}/maintenance`,
      {
        version: environment.version,
        enabled: nextEnabled,
        headline: headline.trim(),
        message: message.trim(),
        retry_after_seconds: retrySeconds,
        eta: eta.trim(),
        bypass_cidrs: parseBypassList(bypassCidrs),
        bypass_token: bypassToken.trim(),
        pause_cron: environment.production && pauseCron,
        stop_containers: stopContainers,
      },
      "PUT",
    );
    await onSave(notice);
    if (result?.runtime_error) {
      setRuntimeError(result.runtime_error);
    }
  }

  const activeLabel = [
    "Active · 503",
    current?.pause_cron && "cron paused",
    current?.stop_containers && "containers stopped",
  ]
    .filter(Boolean)
    .join(" · ");

  return (
    <section className="panel panel-pad maintenance-card">
      <div className="maintenance-head">
        <div className="maintenance-head-left">
          <h2>Maintenance mode</h2>
          <span
            className={`maintenance-pill${current?.enabled ? " active" : ""}`}
          >
            {current?.enabled ? activeLabel : "Inactive"}
          </span>
        </div>
        {editable && (
          <button
            type="button"
            className={current?.enabled ? undefined : "primary"}
            disabled={toggling}
            onClick={async () => {
              const next = !current?.enabled;
              setToggling(true);
              try {
                setEnabled(next);
                await save(
                  next,
                  next
                    ? `Maintenance mode enabled for ${environment.name}`
                    : `Maintenance mode disabled for ${environment.name}`,
                );
              } finally {
                setToggling(false);
              }
            }}
          >
            {current?.enabled ? "Turn off" : "Turn on"}
          </button>
        )}
      </div>

      <div className="maintenance-grid">
        <AsyncForm
          className="maintenance-controls"
          disabled={!editable}
          onSubmit={async () => {
            await save(enabled, "Maintenance settings saved");
          }}
        >
          <label className="inline-check">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(event) => setEnabled(event.target.checked)}
            />{" "}
            Serve HTTP 503 maintenance page on this environment&apos;s routes
          </label>
          <Field
            name="headline"
            label="Headline"
            placeholder={DEFAULT_HEADLINE}
            maxLength={120}
            value={headline}
            onChange={(event) => setHeadline(event.target.value)}
          />
          <label>
            Message
            <textarea
              name="message"
              rows={3}
              maxLength={1000}
              placeholder={DEFAULT_MESSAGE}
              value={message}
              onChange={(event) => setMessage(event.target.value)}
            />
          </label>
          <div className="maintenance-row">
            <Field
              name="retry_after_seconds"
              label="Retry-After (seconds)"
              type="number"
              min="0"
              max="604800"
              placeholder="300"
              value={retryAfter}
              onChange={(event) => setRetryAfter(event.target.value)}
            />
            <Field
              name="eta"
              label="Estimated return (optional)"
              placeholder="15 minutes or 2026-12-05T15:00:00Z"
              maxLength={120}
              value={eta}
              onChange={(event) => setEta(event.target.value)}
            />
          </div>
          <div className="maintenance-bypass">
            <span className="maintenance-bypass-title">Background work</span>
            <label className="inline-check">
              <input
                type="checkbox"
                checked={environment.production && pauseCron}
                disabled={!environment.production}
                onChange={(event) => setPauseCron(event.target.checked)}
              />{" "}
              Pause scheduled jobs
            </label>
            <label className="inline-check">
              <input
                type="checkbox"
                checked={stopContainers}
                onChange={(event) => setStopContainers(event.target.checked)}
              />{" "}
              Stop deployment containers
            </label>
            <p className="maintenance-hint">
              {environment.production
                ? "Scheduled jobs skip their runs and containers are stopped, so workers and cron writes halt during migrations."
                : "Containers are stopped, so workers halt during migrations. Scheduled jobs run against Production and are paused there."}{" "}
              Both resume automatically when maintenance mode is turned off. A
              deploy during maintenance still starts its containers briefly for
              health checks before they are stopped.
            </p>
            {runtimeError && (
              <p className="maintenance-hint maintenance-error" role="alert">
                Settings saved, but some containers could not be reconciled:{" "}
                {runtimeError}
              </p>
            )}
          </div>
          <div className="maintenance-bypass">
            <span className="maintenance-bypass-title">Admin bypass</span>
            <Field
              name="bypass_cidrs"
              label="Allowlisted IPs or CIDRs"
              placeholder="203.0.113.5, 10.0.0.0/24"
              value={bypassCidrs}
              onChange={(event) => setBypassCidrs(event.target.value)}
            />
            <label>
              Bypass token
              <div className="maintenance-token-row">
                <input
                  name="bypass_token"
                  type="text"
                  autoComplete="off"
                  spellCheck={false}
                  maxLength={128}
                  placeholder={
                    current?.bypass_token_configured && !bypassToken
                      ? "Configured"
                      : "Optional shared secret"
                  }
                  value={bypassToken}
                  onChange={(event) => setBypassToken(event.target.value)}
                />
                {editable && (
                  <button
                    type="button"
                    onClick={() => setBypassToken(generateBypassToken())}
                  >
                    Generate
                  </button>
                )}
              </div>
            </label>
            <p className="maintenance-hint">
              Pass <code>X-Startship-Maintenance-Bypass</code> header or{" "}
              <code>?startship_bypass=TOKEN</code> to reach the live app during
              maintenance.
            </p>
          </div>
          {editable && (
            <div className="maintenance-actions">
              <button className="primary">Save maintenance settings</button>
            </div>
          )}
        </AsyncForm>

        <div className="maintenance-preview-col">
          <div className="maintenance-preview-bar">
            <span className="maintenance-preview-label">Live 503 preview</span>
            <div
              className="maintenance-preview-modes"
              role="group"
              aria-label="Preview theme"
            >
              <button
                type="button"
                aria-pressed={previewTheme === "dark"}
                onClick={() => setPreviewTheme("dark")}
              >
                Dark
              </button>
              <button
                type="button"
                aria-pressed={previewTheme === "light"}
                onClick={() => setPreviewTheme("light")}
              >
                Light
              </button>
            </div>
          </div>

          <div
            className="maintenance-preview-stage"
            data-preview-theme={previewTheme}
          >
            <div className="maintenance-preview-card">
              <div className="maintenance-preview-top">
                <span className="maintenance-preview-brand">
                  <svg
                    viewBox="0 0 512 512"
                    aria-hidden="true"
                    focusable="false"
                  >
                    <path
                      fill="currentColor"
                      fillRule="evenodd"
                      d="M200.01 95.16Q208.99 74.17 220.69 72.53Q232.39 70.88 246.81 88.58L285.07 135.53Q296.95 150.1 315.67 151.8L375.99 157.26Q398.73 159.32 403.91 169.94Q409.09 180.56 396.71 199.75L363.88 250.64Q354.52 265.16 357.28 281.8Q329.04 305.5 293 328.02Q217.8 375.01 152.86 389.25Q151.16 383.2 150.69 374.83L147.34 314.36Q146.3 295.59 132.15 283.21L86.56 243.34Q69.38 228.31 71.43 216.67Q73.48 205.03 94.76 196.79L151.24 174.91Q168.77 168.12 176.17 150.84ZM489.44 122.94C520.09 171.99 440.43 277.06 311.5 357.63C182.57 438.19 53.22 463.73 22.56 414.67C1.83 381.49 31.57 322.67 92.9 263.15L112.84 280.6C72.4 323.07 53.69 363.13 68.11 386.21C91.69 423.95 194.92 401.97 298.69 337.13C402.46 272.28 467.47 189.13 443.89 151.4C430.14 129.4 389.31 127.69 337.09 142.95L316.64 141.1Q303.6 139.92 294.94 130.52C387.49 91.34 466.38 86.04 489.44 122.94ZM301.4 236.72C299.02 219.83 289.66 207.18 280.48 208.47C271.3 209.76 265.78 224.5 268.15 241.39C270.53 258.28 279.89 270.93 289.07 269.64C298.25 268.35 303.77 253.61 301.4 236.72ZM222.94 247.75C220.57 230.85 211.2 218.21 202.03 219.5C192.85 220.79 187.33 235.53 189.7 252.42C192.08 269.31 201.44 281.95 210.62 280.66C219.8 279.37 225.32 264.64 222.94 247.75ZM368.56 331.76 371.31 343.83Q376.37 366.08 367.87 374.29Q359.37 382.5 337.31 376.66L311.99 369.96Q314.59 368.36 317.19 366.74Q344.63 349.59 368.56 331.76Z"
                    />
                  </svg>
                  <span>Startship</span>
                </span>
                <span className="maintenance-preview-badge">
                  503 · MAINTENANCE
                </span>
              </div>
              <h3>{previewHeadline}</h3>
              <p className="maintenance-preview-message">{previewMessage}</p>
              <div className="maintenance-preview-meta">
                {host && (
                  <div className="maintenance-preview-meta-item">
                    <span className="maintenance-preview-meta-label">Host</span>
                    <span className="maintenance-preview-meta-value">
                      {host}
                    </span>
                  </div>
                )}
                <div className="maintenance-preview-meta-item">
                  <span className="maintenance-preview-meta-label">
                    Environment
                  </span>
                  <span className="maintenance-preview-meta-value">
                    {environment.name}
                  </span>
                </div>
                {eta.trim() && (
                  <div className="maintenance-preview-meta-item">
                    <span className="maintenance-preview-meta-label">
                      Estimated return
                    </span>
                    <span className="maintenance-preview-meta-value">
                      {eta.trim()}
                    </span>
                  </div>
                )}
                <div className="maintenance-preview-meta-item">
                  <span className="maintenance-preview-meta-label">
                    Retry window
                  </span>
                  <span className="maintenance-preview-meta-value">
                    {formatRetryWindow(retrySeconds)}
                  </span>
                </div>
              </div>
              <div className="maintenance-preview-foot">
                <span className="maintenance-preview-cta">Try again</span>
                <span className="maintenance-preview-ray">
                  Request ID a1b2c3d4
                </span>
              </div>
            </div>
          </div>

          <p className="maintenance-hint">
            Upstream 502, 503, and 504 proxy failures also serve matching
            Startship-branded pages (JSON when{" "}
            <code>Accept: application/json</code>).
          </p>
        </div>
      </div>
    </section>
  );
}
