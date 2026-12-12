import { useId, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { ProjectHeading } from "../../components/ProjectHeading";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { DeploymentEnvironment } from "../../services/types";
import { EnvironmentPermissions } from "./EnvironmentPermissions";
import { EnvironmentSettings } from "./EnvironmentSettings";
import { EnvironmentTargetForm } from "./EnvironmentTargetForm";
import { EnvironmentVariables } from "./EnvironmentVariables";
import { EnvironmentResources } from "./ResourceLimits";

const labels = {
  settings: "Settings",
  resources: "Resources",
  variables: "Variables",
  permissions: "Permissions",
};
type Tab = keyof typeof labels;

export function EnvironmentView() {
  const { project, refresh, environment, setEnvironment } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const manage = can("environments.manage", project);
  const [creating, setCreating] = useState(false);
  const [selected, selectTab] = useState<Tab>("settings");
  const [search, setSearch] = useSearchParams();
  const id = useId();
  const base = `projects/${project.id}/environments`;
  const tabs: Tab[] = ["settings", "resources"];
  if (
    can("project.environment", project) ||
    can("environment.secrets.manage", project)
  )
    tabs.push("variables");
  if (can("environment.access.manage", project)) tabs.push("permissions");
  const requested = search.get("tab");
  const activeTab = requested === "variables" ? requested : selected;
  const tab = tabs.includes(activeTab) ? activeTab : "settings";
  function changeTab(value: Tab) {
    selectTab(value);
    if (search.has("tab") || search.has("compare")) {
      const next = new URLSearchParams(search);
      next.delete("tab");
      next.delete("compare");
      setSearch(next, { replace: true });
    }
  }

  async function changed(message: string) {
    await refresh();
    ui.notify(message);
  }

  return (
    <>
      <ProjectHeading
        title="Environment"
        actions={
          manage && (
            <button onClick={() => setCreating(!creating)}>
              {creating ? "Cancel new environment" : "New environment"}
            </button>
          )
        }
      />
      <div className="settings-stack">
        {creating && (
          <EnvironmentTargetForm
            onSave={async (settings) => {
              const target = await request<DeploymentEnvironment>(
                base,
                settings,
              );
              await changed("Environment created");
              setEnvironment(target.id);
              changeTab("settings");
              setCreating(false);
            }}
          />
        )}
        {environment?.kind === "persistent" && (
          <div key={environment.id}>
            {tabs.length > 1 && (
              <div
                role="tablist"
                aria-label="Environment settings"
                className="settings-navigation environment-tabs"
              >
                {tabs.map((value, index) => (
                  <button
                    key={value}
                    type="button"
                    role="tab"
                    id={`${id}-tab-${value}`}
                    aria-controls={`${id}-panel-${value}`}
                    aria-selected={tab === value}
                    tabIndex={tab === value ? 0 : -1}
                    onClick={() => changeTab(value)}
                    onKeyDown={(event) => {
                      let next: number;
                      if (event.key === "ArrowRight")
                        next = (index + 1) % tabs.length;
                      else if (event.key === "ArrowLeft")
                        next = (index + tabs.length - 1) % tabs.length;
                      else if (event.key === "Home") next = 0;
                      else if (event.key === "End") next = tabs.length - 1;
                      else return;
                      event.preventDefault();
                      changeTab(tabs[next]);
                      document
                        .getElementById(`${id}-tab-${tabs[next]}`)
                        ?.focus();
                    }}
                  >
                    {labels[value]}
                  </button>
                ))}
              </div>
            )}
            {tabs.map((value) => {
              const path = `${base}/${environment.id}`;
              return (
                <div
                  key={value}
                  className="settings-stack"
                  role={tabs.length > 1 ? "tabpanel" : undefined}
                  id={`${id}-panel-${value}`}
                  aria-labelledby={
                    tabs.length > 1 ? `${id}-tab-${value}` : undefined
                  }
                  tabIndex={tabs.length > 1 ? 0 : undefined}
                  hidden={tab !== value}
                >
                  {value === "settings" ? (
                    <EnvironmentSettings
                      path={path}
                      environment={environment}
                      onSave={changed}
                    />
                  ) : value === "resources" ? (
                    tab === "resources" && (
                      <EnvironmentResources
                        path={path}
                        projectId={project.id}
                        environmentId={environment.id}
                        editable={manage}
                        onSave={changed}
                      />
                    )
                  ) : value === "variables" ? (
                    <EnvironmentVariables
                      path={path}
                      environment={environment}
                      onSave={changed}
                      active={tab === "variables"}
                    />
                  ) : tab === "permissions" ? (
                    <EnvironmentPermissions
                      path={path}
                      environmentVersion={environment.version}
                      onSave={() => changed("Environment permissions saved")}
                    />
                  ) : null}
                </div>
              );
            })}
          </div>
        )}
        {environment?.kind === "preview" && (
          <p className="note">
            Preview environments do not receive persistent environment settings
            or secrets.
          </p>
        )}
      </div>
    </>
  );
}
