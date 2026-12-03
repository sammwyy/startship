import { useState } from "react";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { sourceRequest } from "../../lib/project";
import { SourceFields } from "../../components/SourceFields";
import { ProjectHeading } from "../../components/ProjectHeading";
import { AsyncForm, Field } from "../../components/ui";

export function SourceView() {
  const { project, refresh } = useProject(),
    { can } = useSession(),
    ui = useUI(),
    [reveal, setReveal] = useState(false),
    [saved, setSaved] = useState(0);
  return (
    <>
      <ProjectHeading title="Source" />
      <div className="integration-layout">
        <section className="panel panel-pad source-settings">
          <h2>Project source</h2>
          <p className="small muted">
            Changes take effect on the next deployment.
          </p>
          <AsyncForm
            key={`${project.id}:${saved}`}
            disabled={!can("project.source", project)}
            onSubmit={async (form) => {
              await request(
                `projects/${project.id}`,
                sourceRequest(form),
                "PATCH",
              );
              await refresh();
              setSaved((value) => value + 1);
              setReveal(false);
              ui.notify("Project source saved");
            }}
          >
            <SourceFields project={project} />
            <button type="submit" className="primary">
              Save source
            </button>
          </AsyncForm>
        </section>
        {project.source_archive ? (
          <section className="panel panel-pad">
            <h2>Deployments</h2>
            <p className="small muted">
              ZIP sources don’t use webhooks. After uploading an update, deploy
              it from the Deployments page.
            </p>
          </section>
        ) : (
          <section className="panel panel-pad">
            <h2>GitHub webhook</h2>
            <p className="small muted">
              {project.github
                ? "The GitHub App delivers signed events automatically. A manually configured webhook is not needed for this source."
                : "A signed push queues a project deployment when automatic deployment is enabled and its webhook filters match."}
            </p>
            {!project.github && (
              <>
                <Field
                  label="Payload URL"
                  readOnly
                  value={
                    project.webhook_secret
                      ? `${location.origin}/api/webhooks/github/${project.id}`
                      : ""
                  }
                />
                <Field
                  label="Webhook secret"
                  readOnly
                  type={reveal ? "text" : "password"}
                  value={project.webhook_secret || "Connect a source first"}
                />
                <button onClick={() => setReveal(!reveal)}>
                  {reveal ? "Hide secret" : "Show secret"}
                </button>
                <p className="small muted">
                  Content type: application/json · Event: push
                </p>
              </>
            )}
          </section>
        )}
      </div>
    </>
  );
}
