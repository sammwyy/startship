import { ProjectHeading } from "../../components/ProjectHeading";
import { ProjectSettingsForm } from "../../components/ProjectSettingsForm";

export function ProjectSettingsView() {
  return (
    <>
      <ProjectHeading title="Project settings" />
      <div className="settings-stack">
        <ProjectSettingsForm />
      </div>
    </>
  );
}
