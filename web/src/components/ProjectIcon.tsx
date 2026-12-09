import { useState, type ReactNode } from "react";
import type { Project } from "../services/types";
import { Icon } from "./Icon";

function Favicon({ src, fallback }: { src: string; fallback: ReactNode }) {
  const [failed, setFailed] = useState(false);
  return failed ? (
    fallback
  ) : (
    <img src={src} alt="" loading="lazy" onError={() => setFailed(true)} />
  );
}

export function ProjectIcon({
  project,
  className = "",
  fallback = "grid",
}: {
  project: Pick<
    Project,
    "id" | "project_icon" | "active_deployment" | "sleeping"
  >;
  className?: string;
  fallback?: string;
}) {
  const icon = project.project_icon;
  const version = `${icon?.revision}:${project.active_deployment ?? ""}`;
  const placeholder = <Icon name={fallback} />;
  return (
    <span className={`project-icon ${className}`} aria-hidden="true">
      {icon?.type === "symbol" ? (
        <span className="project-icon-symbol">{icon.symbol}</span>
      ) : icon?.type === "favicon" ? (
        <Favicon
          key={`${version}:${!!project.sleeping}`}
          src={`/api/projects/${encodeURIComponent(project.id)}/icon?v=${encodeURIComponent(version)}`}
          fallback={placeholder}
        />
      ) : (
        placeholder
      )}
    </span>
  );
}
