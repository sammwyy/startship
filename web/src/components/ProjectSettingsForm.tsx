import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useProject } from "../layouts/ProjectLayout";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { text } from "../lib/project";
import { AsyncForm, Field } from "./ui";
import { ProjectIconSettings } from "./ProjectIconSettings";

export function ProjectSettingsForm() {
  const { project, containers, productionContainers, refresh } = useProject(),
    { can } = useSession(),
    ui = useUI();
  const editable = can("project.settings", project);
  const filters = project.webhook_filters;
  const currentFilters = {
    branches: filters?.branches ?? [],
    include_paths: filters?.include_paths ?? [],
    exclude_paths: filters?.exclude_paths ?? [],
    skip_markers: filters?.skip_markers ?? ["[skip ci]", "[ci skip]"],
  };
  const staticOnly =
    containers.length > 0 && containers.every((c) => c.pipeline?.deploy.static);
  const [sleepEnabled, setSleepEnabled] = useState(!!project.sleep_after);
  useEffect(() => {
    setSleepEnabled(!!project.sleep_after);
  }, [project.id, project.sleep_after]);
  return (
    <>
      {!editable && (
        <p className="note locked-note">
          You can view this section, but your roles do not let you change it.
        </p>
      )}
      <ProjectIconSettings
        key={`${project.id}:${project.project_icon?.revision ?? ""}`}
        project={project}
        containers={productionContainers}
        editable={editable}
        refresh={refresh}
      />
      <AsyncForm
        key={project.id}
        className="panel panel-pad project-form overview-settings-form"
        disabled={!editable}
        onSubmit={async (form) => {
          const lines = (name: string) =>
            text(form, name)
              .split("\n")
              .map((line) => line.trim())
              .filter(Boolean);
          const updatedFilters = {
            branches: lines("webhook_branches"),
            include_paths: lines("webhook_include"),
            exclude_paths: lines("webhook_exclude"),
            skip_markers: lines("webhook_markers"),
          };
          await request(
            `projects/${project.id}`,
            {
              name: text(form, "name"),
              root_dir: text(form, "root_dir"),
              auto_deploy: form.has("auto_deploy"),
              previews: form.has("previews"),
              preview_namespace: text(form, "preview_namespace"),
              ...(!project.source_archive &&
              JSON.stringify(updatedFilters) !== JSON.stringify(currentFilters)
                ? { webhook_filters: updatedFilters }
                : {}),
              sleep_after:
                !staticOnly && form.has("sleep_enabled")
                  ? Number(text(form, "sleep_after"))
                  : 0,
            },
            "PATCH",
          );
          await refresh();
          ui.notify("Project saved; idle sleep settings apply immediately");
        }}
      >
        <div className="section-head">
          <div>
            <h2>General configuration</h2>
            <p className="small">Shared by every container in this project.</p>
          </div>
        </div>
        <div className="split overview-settings-fields">
          <Field
            label="Project name"
            name="name"
            defaultValue={project.name}
            required
          />
          <Field
            label={project.source_archive ? "Archive root" : "Repository root"}
            name="root_dir"
            defaultValue={project.root_dir || "."}
            required
          />
        </div>
        {!project.source_archive && (
          <div className="webhook-filters">
            <div>
              <h3>Webhook deploy filters</h3>
              <p className="small muted">
                One pattern per line. Use <code>*</code> within a path segment
                and
                <code> ** </code> for any depth. At least one changed file must
                match an include pattern (if set) without matching an exclude
                pattern. Production still deploys only the shared branch.
              </p>
            </div>
            <div className="split overview-settings-fields">
              <label>
                Branches
                <textarea
                  name="webhook_branches"
                  rows={2}
                  placeholder="main&#10;feature/**"
                  defaultValue={currentFilters.branches.join("\n")}
                />
              </label>
              <label>
                Skip markers
                <textarea
                  name="webhook_markers"
                  rows={2}
                  defaultValue={currentFilters.skip_markers.join("\n")}
                />
              </label>
            </div>
            <div className="split overview-settings-fields">
              <label>
                Include paths
                <textarea
                  name="webhook_include"
                  rows={2}
                  placeholder="src/**"
                  defaultValue={currentFilters.include_paths.join("\n")}
                />
              </label>
              <label>
                Exclude paths
                <textarea
                  name="webhook_exclude"
                  rows={2}
                  placeholder="docs/**"
                  defaultValue={currentFilters.exclude_paths.join("\n")}
                />
              </label>
            </div>
          </div>
        )}
        {!project.source_archive && (
          <>
            <label className="inline-check">
              <input
                type="checkbox"
                name="auto_deploy"
                defaultChecked={project.auto_deploy}
              />
              Deploy project on source pushes
            </label>
            <div className="overview-preview-settings idle-sleep-settings">
              <label className="inline-check">
                <input
                  type="checkbox"
                  name="previews"
                  defaultChecked={project.previews}
                  aria-describedby="branch-previews-help"
                />
                Branch previews
              </label>
              <p className="small muted" id="branch-previews-help">
                Previews are removed when deleted or merged, and sleep when
                idle. Public preview routes need a namespace and permission for
                the preview environment.
              </p>
              <Field
                label="Preview namespace"
                name="preview_namespace"
                placeholder="previews.example.com"
                defaultValue={project.preview_namespace}
              />
            </div>
          </>
        )}
        <div className="idle-sleep-settings">
          <div className="idle-sleep-control">
            <label className="inline-check">
              <input
                type="checkbox"
                name="sleep_enabled"
                checked={!staticOnly && sleepEnabled}
                disabled={staticOnly}
                onChange={(event) => setSleepEnabled(event.target.checked)}
                aria-describedby="idle-sleep-help"
              />
              Sleep when idle
            </label>
            {!staticOnly && sleepEnabled && (
              <label className="idle-sleep-minutes">
                <input
                  type="number"
                  name="sleep_after"
                  aria-label="Idle minutes"
                  min={1}
                  max={10080}
                  defaultValue={project.sleep_after || 15}
                  required
                />
                <span className="muted">min</span>
              </label>
            )}
          </div>
          {staticOnly && (
            <p className="small muted">
              Static-only projects have no runtime containers to stop.
            </p>
          )}
          <p className="small muted" id="idle-sleep-help">
            Stops the project's containers after this long without requests; the
            next request wakes them (first request waits for the health check).
          </p>
        </div>
        <p className="small muted">
          Images, commands and health checks live in the{" "}
          <Link to={`/project/${project.id}/pipeline`}>Pipeline section</Link>.
        </p>
        <div className="configuration-actions">
          <span>
            Idle sleep applies immediately. Root changes take effect on the next
            deployment.
          </span>
          <button className="primary">Save changes</button>
        </div>
      </AsyncForm>
    </>
  );
}
