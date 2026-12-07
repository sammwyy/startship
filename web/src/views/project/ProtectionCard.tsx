import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ServicePicker } from "../../components/ServiceUI";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { request } from "../../services/api";
import "./ProtectionCard.css";

const modes = [
  { value: "off", label: "Off" },
  { value: "password", label: "Password" },
  { value: "login", label: "Startship Login" },
] as const;

type Policy = {
  mode: (typeof modes)[number]["value"];
  version: string;
  editable: boolean;
  password_configured: boolean;
  bypass_token_configured: boolean;
  public_paths: string[];
};

const modeOptions = [...modes];
const descriptions = {
  off: "Visitors can reach the deployment without unlocking it.",
  password: "Visitors unlock the deployment with a shared password.",
  login: "Visitors must sign in to Startship and have access to this project.",
};

export function ProtectionCard({
  projectId,
  environmentPath,
  environmentName,
  onSave,
}: {
  projectId: string;
  environmentPath: string;
  environmentName: string;
  onSave: (message: string) => Promise<void>;
}) {
  const [scope, setScope] = useState("environment");
  const path =
    scope === "previews"
      ? `projects/${projectId}/previews/protection`
      : `${environmentPath}/protection`;
  const queryKey = ["deployment-protection", projectId, path];
  const client = useQueryClient();
  const policy = useQuery({
    queryKey,
    queryFn: () => request<Policy>(path),
  });
  return (
    <section className="panel panel-pad protection-card">
      <header className="protection-heading">
        <div>
          <h2>Deployment protection</h2>
          <p>Control who can visit the public routes for this deployment.</p>
        </div>
        <ServicePicker
          label="Protection scope"
          value={scope}
          onChange={setScope}
          options={[
            { value: "environment", label: environmentName },
            { value: "previews", label: "All Branch Previews" },
          ]}
        />
      </header>
      <ErrorMessage error={policy.error} />
      {policy.isPending && <p role="status">Loading protection settings…</p>}
      {policy.data?.mode && (
        <ProtectionForm
          key={`${path}:${policy.data.version}`}
          policy={policy.data}
          onSave={async (body) => {
            const next = await request<Policy>(path, body, "PUT");
            client.setQueryData(queryKey, next);
            await onSave("Deployment protection saved");
          }}
        />
      )}
    </section>
  );
}

function ProtectionForm({
  policy,
  onSave,
}: {
  policy: Policy;
  onSave: (body: object) => Promise<void>;
}) {
  const [mode, setMode] = useState(policy.mode);
  const [removeBypass, setRemoveBypass] = useState(false);
  if (!policy.editable) {
    return (
      <div className="protection-row">
        <strong>{modes.find((option) => option.value === mode)?.label}</strong>
        <p>{descriptions[mode]}</p>
      </div>
    );
  }
  return (
    <AsyncForm
      className="protection-form"
      onSubmit={async (form) => {
        const password = String(form.get("password") ?? "");
        const bypass = String(form.get("bypass_token") ?? "");
        await onSave({
          version: policy.version,
          mode,
          ...(mode === "password" && password ? { password } : {}),
          ...(removeBypass
            ? { bypass_token: "" }
            : bypass
              ? { bypass_token: bypass }
              : {}),
          public_paths: String(form.get("public_paths") ?? "")
            .split("\n")
            .map((path) => path.trim())
            .filter(Boolean),
        });
      }}
    >
      <div className="protection-row">
        <div>
          <strong>Visitor access</strong>
          <p>{descriptions[mode]}</p>
        </div>
        <ServicePicker
          label="Protection mode"
          value={mode}
          options={modeOptions}
          onChange={(value) => setMode(value as Policy["mode"])}
        />
      </div>
      {mode === "password" && (
        <div className="protection-row">
          <Field
            label={
              policy.password_configured
                ? "Replace password"
                : "Deployment password"
            }
            name="password"
            type="password"
            autoComplete="new-password"
            minLength={8}
            maxLength={72}
            required={!policy.password_configured}
            placeholder={
              policy.password_configured
                ? "Leave blank to keep the current password"
                : "At least 8 characters"
            }
          />
        </div>
      )}
      <div className="protection-row protection-exceptions">
        <div>
          <Field
            label={
              policy.bypass_token_configured
                ? "Replace bypass token"
                : "Bypass token (optional)"
            }
            name="bypass_token"
            type="password"
            autoComplete="new-password"
            minLength={16}
            maxLength={256}
            disabled={removeBypass}
            placeholder={
              policy.bypass_token_configured
                ? "A bypass token is configured"
                : "Paste a token for CI or webhooks"
            }
          />
          <p>
            Send it in the <code>x-startship-protection-bypass</code> header.
          </p>
          {policy.bypass_token_configured && (
            <label className="protection-checkbox">
              <input
                type="checkbox"
                checked={removeBypass}
                onChange={(event) => setRemoveBypass(event.target.checked)}
              />
              Remove bypass token
            </label>
          )}
        </div>
        <div>
          <label>
            Public paths (optional)
            <textarea
              name="public_paths"
              rows={2}
              defaultValue={policy.public_paths.join("\n")}
              placeholder={"/api/webhooks/*\n/.well-known/*"}
            />
          </label>
          <p>
            One path per line. Use <code>/*</code> for a path prefix.
          </p>
        </div>
      </div>
      <footer>
        <button type="submit" className="primary">
          Save protection
        </button>
      </footer>
    </AsyncForm>
  );
}
