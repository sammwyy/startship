import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useDashboard } from "../layouts/DashboardLayout";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { queries } from "../services/queries";
import { text } from "../lib/project";
import { Heading } from "../components/Heading";
import { Icon } from "../components/Icon";
import { ObservabilitySettings } from "../components/ObservabilitySettings";
import { AsyncForm, ErrorMessage, Field, Loading } from "../components/ui";
import { useLiveFeed, useLiveSubscription } from "../providers/LiveProvider";
import type { Project } from "../services/types";
import { NotificationSettings } from "./workspace/NotificationSettings";
import { GitOpsSettings } from "./workspace/GitOpsSettings";
import "./WorkspaceSettingsView.css";

const sections = [
  { id: "general", label: "General", icon: "settings" },
  { id: "observability", label: "Observability", icon: "activity" },
  { id: "status-page", label: "Status page", icon: "uptime" },
  { id: "notifications", label: "Notifications", icon: "bell" },
  { id: "gitops", label: "GitOps", icon: "branch" },
] as const;

type Section = (typeof sections)[number]["id"];

interface StatusSettings {
  enabled: boolean;
  slug: string;
  title: string;
  projects: string[];
}

export function StatusPageForm({
  id,
  settings,
  projects,
  onSaved,
}: {
  id: string;
  settings: StatusSettings;
  projects: Project[];
  onSaved: () => void;
}) {
  return (
    <AsyncForm
      className="panel panel-pad workspace-settings status-settings"
      onSubmit={async (form) => {
        await request(
          `workspaces/${id}/status-page`,
          {
            enabled: form.has("enabled"),
            slug: text(form, "slug"),
            title: text(form, "title"),
            projects: form.getAll("projects"),
          },
          "PATCH",
        );
        onSaved();
      }}
    >
      <div>
        <h2>Status page</h2>
        <p>
          Publish a read-only page with uptime and incidents for selected
          projects.
        </p>
      </div>
      <label className="status-option">
        <input
          type="checkbox"
          name="enabled"
          defaultChecked={settings.enabled}
        />
        Publish status page
      </label>
      <div className="status-settings-fields">
        <Field
          label="Page title"
          name="title"
          defaultValue={settings.title}
          maxLength={120}
        />
        <Field
          label="Address slug"
          name="slug"
          defaultValue={settings.slug}
          placeholder="my-workspace"
          pattern="[A-Za-z0-9]([A-Za-z0-9\-]{0,61}[A-Za-z0-9])?"
          maxLength={63}
        />
      </div>
      <fieldset className="status-picker">
        <legend>Projects to publish</legend>
        {projects.length === 0 ? (
          <p>No projects in this workspace.</p>
        ) : (
          projects.map((project) => (
            <label className="status-option" key={project.id}>
              <input
                type="checkbox"
                name="projects"
                value={project.id}
                defaultChecked={settings.projects.includes(project.id)}
              />
              <span>{project.name}</span>
              <small>
                {project.uptime_monitoring ? "Monitoring on" : "Monitoring off"}
              </small>
            </label>
          ))
        )}
      </fieldset>
      <div className="row">
        <button className="primary">Save status page</button>
        {settings.enabled && (
          <a
            className="button"
            href={`/status/${settings.slug}`}
            target="_blank"
            rel="noreferrer"
          >
            Open status page
          </a>
        )}
      </div>
    </AsyncForm>
  );
}

function StatusPageSettings({ id }: { id: string }) {
  const ui = useUI();
  const feed = useLiveFeed<StatusSettings>({
    topic: "status_page",
    workspace_id: id,
  });
  const projects = useQuery(queries.projects(id));
  const liveError = useLiveSubscription({
    topic: "workspace",
    workspace_id: id,
  });
  if (feed.error || projects.error || liveError)
    return <ErrorMessage error={feed.error || projects.error || liveError} />;
  if (!feed.data || !projects.data) return <Loading />;
  return (
    <StatusPageForm
      key={id + JSON.stringify(feed.data)}
      id={id}
      settings={feed.data}
      projects={projects.data}
      onSaved={() => ui.notify("Status page saved")}
    />
  );
}

export function WorkspaceSettingsView() {
  const id = useParams().workspaceId!;
  return <WorkspaceSettings key={id} id={id} />;
}

function WorkspaceSettings({ id }: { id: string }) {
  const { workspace } = useDashboard(),
    { can } = useSession(),
    ui = useUI(),
    client = useQueryClient();
  const [search] = useSearchParams();
  const manage = can("workspace.manage", workspace);
  const available = sections.filter(({ id: section }) =>
    section === "general"
      ? true
      : section === "observability"
        ? can("observability.manage", workspace)
        : manage,
  );
  const active =
    available.find(({ id: section }) => section === search.get("section")) ??
    available[0];
  const [visited, setVisited] = useState<Section[]>([active.id]);
  const navigation = useRef<HTMLElement>(null);
  useEffect(() => {
    setVisited((previous) =>
      previous.includes(active.id) ? previous : [...previous, active.id],
    );
    const nav = navigation.current;
    const selected = nav?.querySelector<HTMLElement>('[aria-current="page"]');
    if (!nav || !selected) return;
    const bounds = nav.getBoundingClientRect();
    const item = selected.getBoundingClientRect();
    if (item.left < bounds.left) nav.scrollLeft += item.left - bounds.left;
    else if (item.right > bounds.right)
      nav.scrollLeft += item.right - bounds.right;
  }, [active.id]);

  function sectionLink(section: Section) {
    const next = new URLSearchParams(search);
    if (section === "general") next.delete("section");
    else next.set("section", section);
    return { search: next.toString() };
  }

  return (
    <>
      <Heading
        kicker="Workspace"
        title="Workspace settings"
        subtitle={`Manage settings for ${workspace?.name || "this workspace"}.`}
      />
      <div className="workspace-settings-layout">
        <nav
          ref={navigation}
          className="workspace-settings-nav"
          aria-label="Workspace settings sections"
        >
          {available.map((section) => (
            <Link
              key={section.id}
              to={sectionLink(section.id)}
              aria-current={active.id === section.id ? "page" : undefined}
            >
              <Icon name={section.icon} />
              {section.label}
            </Link>
          ))}
        </nav>
        <div className="workspace-settings-content">
          {available
            .filter(
              (section) =>
                section.id === active.id || visited.includes(section.id),
            )
            .map((section) => (
              <section
                key={section.id}
                className="workspace-settings-section"
                aria-label={`${section.label} settings`}
                hidden={section.id !== active.id}
              >
                {section.id === "general" && (
                  <AsyncForm
                    key={workspace?.id + (workspace?.name || "")}
                    className="panel panel-pad workspace-settings workspace-details"
                    disabled={!manage}
                    onSubmit={async (form) => {
                      await request(
                        `workspaces/${id}`,
                        { name: text(form, "name") },
                        "PATCH",
                      );
                      await client.invalidateQueries(queries.workspaces());
                      ui.notify("Workspace saved");
                    }}
                  >
                    <div>
                      <h2>Workspace details</h2>
                      <p className="small muted">
                        The name shown in the workspace switcher and across your
                        projects.
                      </p>
                    </div>
                    <Field
                      label="Workspace name"
                      name="name"
                      defaultValue={workspace?.name}
                      required
                    />
                    <div className="workspace-details-actions">
                      <button className="primary">Save changes</button>
                    </div>
                  </AsyncForm>
                )}
                {section.id === "general" && !manage && (
                  <p className="small muted">
                    Only workspace managers can change these details.
                  </p>
                )}
                {section.id === "observability" && (
                  <ObservabilitySettings workspace={id} />
                )}
                {section.id === "status-page" && <StatusPageSettings id={id} />}
                {section.id === "notifications" && (
                  <NotificationSettings id={id} />
                )}
                {section.id === "gitops" && (
                  <GitOpsSettings
                    id={id}
                    github={can("integrations.view", workspace)}
                  />
                )}
              </section>
            ))}
        </div>
      </div>
    </>
  );
}
