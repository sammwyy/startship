import { useQuery } from "@tanstack/react-query";
import { Link, useMatch } from "react-router-dom";
import { queries } from "../services/queries";
import { Icon } from "./Icon";

export function SystemUpdateLink({ iconOnly = false }: { iconOnly?: boolean }) {
  const { data } = useQuery(queries.updates());
  const active = useMatch("/system/*");
  return (
    <Link
      to="/system/overview"
      className={iconOnly ? "icon-button sidebar-system-shortcut" : undefined}
      aria-current={iconOnly && active ? "location" : undefined}
      title={iconOnly ? "System settings" : undefined}
      aria-label="System settings"
      aria-description={data?.update_available ? "Update available" : undefined}
    >
      <Icon name="server" />
      {!iconOnly && (
        <span>
          System settings{data?.update_available ? " · Update available" : ""}
        </span>
      )}
    </Link>
  );
}
