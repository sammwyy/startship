import { useState } from "react";
import type { DeploymentEnvironment } from "../../services/types";
import { AsyncForm, Field } from "../../components/ui";
import { ServicePicker } from "../../components/ServiceUI";
import { text } from "../../lib/project";

export function EnvironmentTargetForm({
  environment,
  editable = true,
  onSave,
  onArchive,
}: {
  environment?: DeploymentEnvironment;
  editable?: boolean;
  onSave: (settings: object) => Promise<void>;
  onArchive?: () => void;
}) {
  const [ref, changeRef] = useState(environment?.ref_kind || "default");
  return (
    <AsyncForm
      className="panel panel-pad project-form"
      disabled={!editable}
      onSubmit={async (form) =>
        onSave({
          version: environment?.version,
          name: text(form, "name"),
          ref_kind: ref,
          source_ref: text(form, "source_ref"),
          auto_deploy: ref !== "tag" && form.has("auto"),
          state: form.has("enabled") ? "enabled" : "disabled",
          limits: {
            memory_mb: Number(text(form, "memory")),
            cpus: Number(text(form, "cpus")),
          },
        })
      }
    >
      <h2>{environment ? "Target settings" : "New environment"}</h2>
      <Field
        name="name"
        label="Environment name"
        placeholder="Development or Staging"
        defaultValue={environment?.name}
        required
      />
      <ServicePicker
        label="Source ref"
        value={ref}
        onChange={(value) => changeRef(value as typeof ref)}
        options={[
          { value: "default", label: "Project default branch" },
          { value: "branch", label: "Branch" },
          { value: "tag", label: "Tag" },
        ]}
      />
      {ref !== "default" && (
        <Field
          name="source_ref"
          label={ref === "branch" ? "Branch name" : "Tag name"}
          defaultValue={environment?.source_ref}
          required
        />
      )}
      <label className="inline-check">
        <input
          name="auto"
          type="checkbox"
          disabled={ref === "tag"}
          defaultChecked={environment?.auto_deploy}
        />{" "}
        Deploy on matching pushes
      </label>
      <label className="inline-check">
        <input
          name="enabled"
          type="checkbox"
          defaultChecked={environment?.state !== "disabled"}
        />{" "}
        Accept new deployments
      </label>
      <Field
        name="memory"
        label="Memory limit per container (MiB)"
        type="number"
        min="0"
        defaultValue={environment?.limits.memory_mb}
        placeholder="Default"
      />
      <Field
        name="cpus"
        label="CPU limit per container"
        type="number"
        min="0"
        step="0.01"
        defaultValue={environment?.limits.cpus}
        placeholder="Default"
      />
      <div className="deployment-actions">
        {onArchive && (
          <button type="button" onClick={onArchive}>
            Archive environment
          </button>
        )}
        <button className="primary">
          {environment ? "Save target settings" : "Create environment"}
        </button>
      </div>
    </AsyncForm>
  );
}
