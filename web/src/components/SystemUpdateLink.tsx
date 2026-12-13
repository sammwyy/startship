import { useQuery } from "@tanstack/react-query";
import { Link, useMatch } from "react-router-dom";
import { queries } from "../services/queries";
import { Icon } from "./Icon";

export function SystemUpdateLink() {
  const { data } = useQuery(queries.updates());
  const active = useMatch("/system/*");
  return (
    <Link
      to="/system/overview"
      className="sidebar-selector"
      aria-current={active ? "location" : undefined}
      title={data?.update_available ? "Update available" : "System settings"}
      aria-label={
        data?.update_available ? "System: update available" : "System"
      }
    >
      <Icon name="server" />
      <span className="selector-name">
        {data?.update_available ? "System: update available" : "System"}
      </span>
    </Link>
  );
}
