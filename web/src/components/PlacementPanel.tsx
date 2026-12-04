import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLiveFeed } from "../providers/LiveProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { ServicePicker } from "./ServiceUI";
import { ErrorMessage, Loading } from "./ui";

interface PlacementPolicy {
  revision: number;
  preferred_node_id: string;
}

export interface PlacementOption {
  id: string;
  name: string;
  state: string;
  kind: string;
  services?: boolean;
}

export function PlacementPanel({
  path,
  workspace,
  editable,
}: {
  path: string;
  workspace: string;
  editable: boolean;
}) {
  const ui = useUI();
  const [selected, setSelected] = useState<string>();
  const policy = useQuery({
    queryKey: [path, "placement"],
    queryFn: () => request<PlacementPolicy>(`${path}/placement`),
  });
  const initial = useQuery({
    queryKey: ["placement-options", workspace],
    queryFn: () =>
      request<PlacementOption[]>(`workspaces/${workspace}/placement-options`),
  });
  const live = useLiveFeed<PlacementOption[]>({
    topic: "placements",
    workspace_id: workspace,
  });
  const nodes = live.data || initial.data || [];
  const saved = policy.data?.preferred_node_id || "";
  const revision = policy.data?.revision;
  const options = [
    { value: "", label: "Default (local host)" },
    ...nodes.map((node) => ({
      value: node.id,
      label:
        node.state === "ready" ? node.name : `${node.name} (${node.state})`,
    })),
  ];
  if (saved && !options.some((option) => option.value === saved))
    options.push({ value: saved, label: "Unavailable agent" });
  const value = selected ?? saved;
  const error = policy.error || initial.error || live.error;
  return (
    <section
      className="panel panel-pad environment-placement"
      aria-label="Deployment placement"
    >
      <div className="section-head">
        <div>
          <h2>Deployment placement</h2>
          <p className="small muted">
            Applies on the next deployment. Agent placement supports a single
            Dockerfile container without local dependencies.
          </p>
        </div>
      </div>
      {error && <ErrorMessage error={error} />}
      {policy.isPending ? (
        <Loading />
      ) : (
        revision !== undefined && (
          <form
            onSubmit={(event) => {
              event.preventDefault();
              ui.run(async () => {
                await request(
                  `${path}/placement`,
                  {
                    revision,
                    preferred_node_id: value,
                  },
                  "PUT",
                );
                await policy.refetch();
                setSelected(undefined);
                ui.notify("Placement saved");
              });
            }}
          >
            <ServicePicker
              label="Execution node"
              value={value}
              options={options}
              onChange={setSelected}
              disabled={!editable}
            />
            {editable && (
              <div className="deployment-actions">
                <button
                  className="primary"
                  type="submit"
                  disabled={value === saved}
                >
                  Save placement
                </button>
              </div>
            )}
          </form>
        )
      )}
    </section>
  );
}
