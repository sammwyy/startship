import { useState } from "react";
import type { Workspace } from "../services/types";
import { Icon } from "./Icon";

export function WorkspaceAvatar({
  workspace,
  className = "workspace-initial",
  fallback = "initial",
  ariaHidden,
}: {
  workspace?: Pick<Workspace, "name" | "avatar_url">;
  className?: string;
  fallback?: "initial" | "icon";
  ariaHidden?: boolean;
}) {
  const [failedUrl, setFailedUrl] = useState<string | null>(null);
  const avatarUrl = workspace?.avatar_url;
  const showImage = !!avatarUrl && failedUrl !== avatarUrl;
  return (
    <span
      className={showImage ? `${className} has-avatar` : className}
      aria-hidden={ariaHidden}
    >
      {showImage ? (
        <img
          className="workspace-avatar-img"
          src={avatarUrl}
          alt={ariaHidden ? "" : `${workspace?.name || "Workspace"} avatar`}
          loading="lazy"
          referrerPolicy="no-referrer"
          onError={() => setFailedUrl(avatarUrl)}
        />
      ) : fallback === "initial" && workspace?.name ? (
        workspace.name[0]?.toUpperCase() || <Icon name="layers" />
      ) : (
        <Icon name="layers" />
      )}
    </span>
  );
}
