import { useEffect, useState } from "react";
import { request, requestText } from "../services/api";
import { Icon } from "./Icon";
import { ServiceModal, ServicePicker } from "./ServiceUI";
import "./BlueprintDialog.css";

type BlueprintScope = {
  kind: "workspaces" | "projects";
  id: string;
  workspaceId: string;
};
type Preview = {
  changes: {
    kind: string;
    name: string;
    action: "create" | "update" | "unchanged" | "conflict" | "skip";
    reason?: string;
  }[];
  required_secrets: string[];
  can_apply: boolean;
  notes?: string[];
};

export function BlueprintButton(scope: BlueprintScope) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        <Icon name="layers" />
        Blueprint
      </button>
      {open && (
        <BlueprintDialog
          key={scope.id}
          {...scope}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}

function BlueprintDialog({
  kind,
  id,
  workspaceId,
  onClose,
}: BlueprintScope & { onClose: () => void }) {
  const [mode, setMode] = useState<"export" | "import">("export");
  return (
    <ServiceModal
      title="Stack blueprint"
      eyebrow={kind === "projects" ? "PROJECT TOOLS" : "WORKSPACE TOOLS"}
      description="Copy stack configuration between workspaces or Startship servers."
      className="blueprint-dialog"
      onClose={onClose}
    >
      <div className="blueprint-tabs" aria-label="Blueprint mode">
        {(["export", "import"] as const).map((value) => (
          <button
            type="button"
            key={value}
            aria-pressed={mode === value}
            onClick={() => setMode(value)}
          >
            {value === "export" ? "Export" : "Import"}
          </button>
        ))}
      </div>
      {mode === "export" ? (
        <BlueprintExport path={`${kind}/${id}/blueprint`} />
      ) : (
        <BlueprintImport path={`workspaces/${workspaceId}/blueprint`} />
      )}
    </ServiceModal>
  );
}

function message(error: unknown) {
  return error instanceof Error ? error.message : "Something went wrong.";
}

function BlueprintExport({ path }: { path: string }) {
  const [yaml, setYAML] = useState("");
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    void requestText(path, controller.signal).then(setYAML, (err) => {
      if (!controller.signal.aborted) setError(message(err));
    });
    return () => controller.abort();
  }, [path]);
  function save() {
    const url = URL.createObjectURL(
      new Blob([yaml], { type: "application/yaml" }),
    );
    const link = document.createElement("a");
    link.href = url;
    link.download = "startship.yaml";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }
  return (
    <>
      <div className="blueprint-body">
        <div className="blueprint-file-head">
          <span>
            <Icon name="code" /> startship.yaml
          </span>
          <span>Secret values redacted</span>
        </div>
        {error && <p role="alert">{error}</p>}
        <pre className="blueprint-yaml" aria-label="YAML preview">
          {yaml || (error ? "Preview unavailable." : "Preparing blueprint…")}
        </pre>
      </div>
      <div className="service-modal-foot blueprint-footer">
        <span className="small muted" role="status">
          {copied
            ? "Copied to clipboard."
            : "Configuration only. No volume data."}
        </span>
        <div className="blueprint-actions">
          <button
            type="button"
            disabled={!yaml}
            onClick={async () => {
              try {
                await navigator.clipboard.writeText(yaml);
                setCopied(true);
              } catch (err) {
                setError(message(err));
              }
            }}
          >
            <Icon name="copy" /> Copy YAML
          </button>
          <button
            type="button"
            className="primary"
            disabled={!yaml}
            onClick={save}
          >
            <Icon name="download" /> Download YAML
          </button>
        </div>
      </div>
    </>
  );
}

function BlueprintImport({ path }: { path: string }) {
  const [yaml, setYAML] = useState("");
  const [prefix, setPrefix] = useState("");
  const [mode, setMode] = useState("import");
  const [conflict, setConflict] = useState("fail");
  const [preview, setPreview] = useState<Preview>();
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState<"validate" | "apply">();
  const [error, setError] = useState("");
  const [applied, setApplied] = useState(false);

  function reset() {
    setPreview(undefined);
    setSecrets({});
    setApplied(false);
    setError("");
  }

  async function submit(action: "validate" | "apply") {
    setBusy(action);
    setError("");
    if (action === "validate") {
      setApplied(false);
      setPreview(undefined);
    }
    try {
      const result = await request<Preview>(`${path}/${action}`, {
        yaml,
        prefix,
        ...(mode === "sync" ? { mode } : { conflict }),
        secrets,
      });
      setPreview(result);
      if (action === "apply") {
        setApplied(true);
        setSecrets({});
      }
    } catch (err) {
      setError(message(err));
      setPreview(undefined);
    } finally {
      setBusy(undefined);
    }
  }

  const hasConflict = preview?.changes.some(
    (change) => change.action === "conflict",
  );
  const changes = preview?.changes ?? [];
  const diffRows =
    mode === "sync"
      ? [
          ...changes.filter(({ action }) => action !== "unchanged"),
          ...changes.filter(({ action }) => action === "unchanged"),
        ]
      : changes;
  const ready =
    preview &&
    !hasConflict &&
    preview.required_secrets.every((key) => !!secrets[key]);

  return (
    <>
      <div className="blueprint-body blueprint-import">
        <div className="blueprint-file-head">
          <label htmlFor="blueprint-yaml">
            <Icon name="code" /> Blueprint YAML
          </label>
          <label className="button blueprint-upload">
            Upload file
            <input
              type="file"
              aria-label="Upload blueprint YAML"
              accept=".yaml,.yml,application/yaml,text/yaml"
              disabled={!!busy}
              onChange={async (event) => {
                const file = event.currentTarget.files?.[0];
                event.currentTarget.value = "";
                if (!file) return;
                reset();
                try {
                  if (file.size > 1024 * 1024)
                    throw new Error("Choose a YAML file up to 1 MiB.");
                  setYAML(await file.text());
                } catch (err) {
                  setError(message(err));
                }
              }}
            />
          </label>
        </div>
        <textarea
          id="blueprint-yaml"
          className="blueprint-yaml"
          placeholder="Paste startship.yaml here"
          spellCheck={false}
          value={yaml}
          disabled={!!busy}
          onChange={(event) => {
            reset();
            setYAML(event.target.value);
          }}
        />
        <div className="blueprint-options">
          <ServicePicker
            label="Mode"
            value={mode}
            disabled={!!busy}
            options={[
              { value: "import", label: "Create new resources" },
              { value: "sync", label: "Sync existing resources" },
            ]}
            onChange={(value) => {
              reset();
              setMode(value);
            }}
          />
          <label>
            Name prefix
            <input
              value={prefix}
              maxLength={60}
              placeholder="e.g. staging-"
              disabled={!!busy}
              onChange={(event) => {
                reset();
                setPrefix(event.target.value);
              }}
            />
          </label>
          {mode === "import" && (
            <ServicePicker
              label="Name conflicts"
              value={conflict}
              disabled={!!busy}
              options={[
                { value: "fail", label: "Stop on conflict" },
                { value: "skip", label: "Skip conflicting resources" },
                { value: "rename", label: "Rename conflicting resources" },
              ]}
              onChange={(value) => {
                reset();
                setConflict(value);
              }}
            />
          )}
        </div>
        {error && <p role="alert">{error}</p>}
        {preview && (
          <section aria-label="Resource diff" className="blueprint-diff">
            <div className="blueprint-file-head">
              <strong>
                {applied
                  ? mode === "sync"
                    ? "Sync result"
                    : "Import result"
                  : "Dry-run preview"}
              </strong>
              <span>
                {
                  preview.changes.filter(
                    ({ action }) => action === "create" || action === "update",
                  ).length
                }{" "}
                changes
              </span>
            </div>
            <table>
              <thead>
                <tr>
                  <th>Action</th>
                  <th>Resource</th>
                  <th>Name</th>
                </tr>
              </thead>
              <tbody>
                {diffRows.map(({ action, kind, name, reason }, index) => (
                  <tr key={index}>
                    <td>
                      {applied && action === "create"
                        ? "Created"
                        : applied && action === "update"
                          ? "Updated"
                          : action}
                    </td>
                    <td>{kind}</td>
                    <td>
                      {name}
                      {reason && <small>{reason}</small>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {preview.notes?.map((note) => (
              <p className="small muted" key={note}>
                {note}
              </p>
            ))}
          </section>
        )}
        {!applied && !!preview?.required_secrets.length && (
          <fieldset className="blueprint-secrets">
            <legend>Required secrets</legend>
            {preview.required_secrets.map((key) => (
              <label key={key}>
                <code>{key}</code>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={secrets[key] ?? ""}
                  disabled={!!busy}
                  onChange={(event) =>
                    setSecrets({ ...secrets, [key]: event.target.value })
                  }
                />
              </label>
            ))}
          </fieldset>
        )}
      </div>
      <div className="service-modal-foot blueprint-footer">
        <span className="small muted" role="status">
          {applied
            ? "Blueprint applied. No workloads were started."
            : mode === "sync"
              ? "Match by name. Resources not listed are kept."
              : "Resources are created in this workspace."}
        </span>
        <div className="blueprint-actions">
          <button
            type="button"
            disabled={!yaml.trim() || !!busy}
            onClick={() => void submit("validate")}
          >
            {busy === "validate" ? "Validating…" : "Dry run"}
          </button>
          <button
            type="button"
            className="primary"
            disabled={!ready || !!busy || applied}
            onClick={() => void submit("apply")}
          >
            {busy === "apply"
              ? "Applying…"
              : mode === "sync"
                ? "Sync blueprint"
                : "Apply blueprint"}
          </button>
        </div>
      </div>
    </>
  );
}
