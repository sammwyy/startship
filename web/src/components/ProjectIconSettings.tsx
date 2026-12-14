import { useState } from "react";
import type { Container, Project } from "../services/types";
import { request } from "../services/api";
import { useUI } from "../providers/UIProvider";
import { ProjectIcon } from "./ProjectIcon";
import { ServicePicker } from "./ServiceUI";
import { AsyncForm, Field } from "./ui";
import { text } from "../lib/project";

export function ProjectIconSettings({
  project,
  containers,
  editable,
  refresh,
}: {
  project: Project;
  containers: Container[];
  editable: boolean;
  refresh: () => Promise<void>;
}) {
  const ui = useUI();
  const icon = project.project_icon;
  const [type, setType] = useState(icon?.type ?? "default");
  const [source, setSource] = useState(
    icon?.type === "favicon" ? (icon.source ?? "") : "",
  );
  const [refreshing, setRefreshing] = useState(false);
  const sources = containers
    .filter((c) => c.port > 0 && !c.pipeline?.deploy.static)
    .map((c) => ({ value: c.id, label: `${c.name} · Port ${c.port}` }));
  if (source && !sources.some((option) => option.value === source)) {
    sources.push({ value: source, label: "Saved container (unavailable)" });
  }
  const path = `projects/${project.id}/icon`;
  return (
    <AsyncForm
      className="panel panel-pad project-form overview-settings-form project-icon-settings"
      disabled={!editable || refreshing}
      onSubmit={async (form) => {
        await request(
          path,
          {
            type,
            ...(type === "symbol" && { symbol: text(form, "symbol") }),
            ...(type === "favicon" && { source }),
          },
          "PUT",
        );
        await refresh();
        ui.notify("Project icon saved");
      }}
    >
      <div className="section-head">
        <div>
          <h2>Project icon</h2>
          <p className="small">Shown wherever this project is listed.</p>
        </div>
        <ProjectIcon project={project} className="card-icon" />
      </div>
      <div className="split overview-settings-fields">
        <ServicePicker
          label="Icon type"
          value={type}
          onChange={setType}
          disabled={!editable || refreshing}
          options={[
            { value: "default", label: "Default" },
            { value: "symbol", label: "Custom symbol" },
            { value: "favicon", label: "HTTP favicon" },
          ]}
        />
        {type === "symbol" && (
          <Field
            name="symbol"
            label="Icon symbol"
            defaultValue={icon?.type === "symbol" ? icon.symbol : ""}
            placeholder="Emoji or short text"
            maxLength={16}
            required
          />
        )}
        {type === "favicon" && (
          <ServicePicker
            label="Favicon source"
            value={source}
            onChange={setSource}
            disabled={!editable || refreshing}
            options={[{ value: "", label: "First HTTP container" }, ...sources]}
          />
        )}
      </div>
      {type === "favicon" && (
        <p className="small muted">
          Fetches an icon from a running production container. If none is
          available, the default icon is shown.
        </p>
      )}
      {editable && (
        <div className="project-icon-actions">
          {type === "favicon" &&
            icon?.type === "favicon" &&
            source === (icon.source ?? "") && (
              <button
                type="button"
                disabled={refreshing}
                onClick={() =>
                  ui.run(async () => {
                    setRefreshing(true);
                    try {
                      await request(path, {}, "POST");
                      await refresh();
                      ui.notify("Favicon refreshed");
                    } finally {
                      setRefreshing(false);
                    }
                  })
                }
              >
                {refreshing ? "Refreshing…" : "Refresh favicon"}
              </button>
            )}
          <button className="primary">Save icon</button>
        </div>
      )}
    </AsyncForm>
  );
}
