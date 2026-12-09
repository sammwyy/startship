import { useState, type ReactNode } from "react";
import { useProject } from "../layouts/ProjectLayout";
import { projectSummary } from "../lib/project";
import { Heading } from "./Heading";
import { Badge } from "./ui";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { ServicePicker } from "./ServiceUI";
import { ProjectIcon } from "./ProjectIcon";

export function ProjectHeading({
  title,
  actions,
}: {
  title: string;
  actions?: ReactNode;
}) {
  const {
    project,
    containers,
    routes,
    environments,
    environment,
    setEnvironment,
  } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const [waking, setWaking] = useState(false);
  return (
    <Heading
      title={title}
      avatar={<ProjectIcon project={project} className="card-icon" />}
      project={title === project.name ? undefined : project.name}
      kicker={title === project.name ? "Project overview" : undefined}
      subtitle={projectSummary(containers, routes, project.sleeping)}
      actions={
        project.sleeping || actions || environment ? (
          <>
            {environment && (
              <ServicePicker
                compact
                label="Deployment environment"
                value={environment.id}
                options={environments.map(({ id, name }) => ({
                  value: id,
                  label: name,
                }))}
                onChange={setEnvironment}
              />
            )}
            {project.sleeping && (!environment || environment.production) && (
              <>
                <Badge status="sleeping" />
                {can("deploy", project) && (
                  <button
                    disabled={waking}
                    onClick={() =>
                      ui.run(async () => {
                        setWaking(true);
                        try {
                          await request(
                            `projects/${project.id}/wake`,
                            {},
                            "POST",
                          );
                          ui.notify("Project awake");
                        } finally {
                          setWaking(false);
                        }
                      })
                    }
                  >
                    {waking ? "Waking…" : "Wake now"}
                  </button>
                )}
              </>
            )}
            {actions}
          </>
        ) : undefined
      }
    />
  );
}
