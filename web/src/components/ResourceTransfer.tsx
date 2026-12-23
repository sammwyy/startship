import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { useDashboard } from "../layouts/DashboardLayout";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import { ServiceModal, ServicePicker } from "./ServiceUI";
import { AsyncForm, ErrorMessage, Loading } from "./ui";
import "./resourceTransfer.css";

type Kind = "projects" | "apps" | "services" | "volumes";
type Ref = { kind: Kind; id: string };
type Resource = Ref & { name: string };
type PlannedResource = Resource & { volume_id?: string };
type Linked = PlannedResource & { allowed: boolean };
type Plan = {
  root?: PlannedResource;
  linked: Linked[];
  plan_id: string;
  warnings?: string[];
};
type Result = { resources: Resource[]; notes: string[] };
type Operation = "copy" | "move";
const createPermission: Record<Kind, string> = {
  projects: "projects.create",
  apps: "apps.manage",
  services: "services.manage",
  volumes: "services.manage",
};
const types: Record<Kind, string> = {
  projects: "Project",
  apps: "App",
  services: "Service",
  volumes: "Volume",
};

function key(resource: Ref) {
  return `${resource.kind}/${resource.id}`;
}

export function ResourceTransfer({
  kind,
  id,
  name,
  workspaceId,
}: Resource & { workspaceId: string }) {
  const [open, setOpen] = useState(false);
  const { workspaces = [] } = useDashboard();
  const can = useSession()?.can;
  const destinations = workspaces.filter(
    (workspace) =>
      workspace.id !== workspaceId && can?.(createPermission[kind], workspace),
  );
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Transfer
      </button>
      {open && (
        <TransferDialog
          resource={{ kind, id }}
          name={name}
          destinations={destinations}
          close={() => setOpen(false)}
        />
      )}
    </>
  );
}

function TransferDialog({
  resource,
  name,
  destinations,
  close,
}: {
  resource: Ref;
  name: string;
  destinations: ReturnType<typeof useDashboard>["workspaces"];
  close: () => void;
}) {
  const [operation, setOperation] = useState<Operation>("copy");
  const [destination, setDestination] = useState("");
  const [excluded, setExcluded] = useState<string[]>([]);
  const { can } = useSession();
  const ui = useUI();
  const navigate = useNavigate();
  const hasDestination = destinations.length > 0;
  const plan = useQuery({
    queryKey: ["transfer-plan", resource],
    queryFn: () => request<Plan>("transfers/plan", { resource }, "POST"),
    enabled: hasDestination,
    staleTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  });
  const target = destinations.find((workspace) => workspace.id === destination);
  const data =
    hasDestination && plan.isSuccess && !plan.isFetching
      ? plan.data
      : undefined;
  const loading = hasDestination && (plan.isFetching || plan.isPending);
  const error = hasDestination
    ? plan.error
    : "You need permission to create this type of resource in another workspace.";
  const linked = data?.linked ?? [];
  const eligible = (item: Linked) =>
    item.allowed && (!target || can(createPermission[item.kind], target));
  const chosen = linked.filter(
    (item) => eligible(item) && !excluded.includes(key(item)),
  );
  const selected = data?.root ? [data.root, ...chosen] : chosen;
  const emptyDataServices =
    operation === "copy"
      ? selected.filter(
          (item) =>
            item.kind === "services" &&
            item.volume_id &&
            !chosen.some(
              (volume) =>
                volume.kind === "volumes" && volume.id === item.volume_id,
            ),
        )
      : [];
  const action = operation === "copy" ? "Copy" : "Move";
  return (
    <ServiceModal
      title={`Transfer ${name}`}
      eyebrow="WORKSPACE TRANSFER"
      onClose={close}
      className="resource-transfer"
    >
      {loading ? (
        <Loading />
      ) : error ? (
        <div className="transfer-plan-error">
          <ErrorMessage error={error} />
        </div>
      ) : null}
      {data && (
        <AsyncForm
          className="service-form"
          onSubmit={async (form) => {
            const result = await request<Result>(
              `transfers/${operation}`,
              {
                resource,
                destination_workspace_id: destination,
                plan_id: data.plan_id,
                include: chosen.map(({ kind, id }) => ({ kind, id })),
                ...(operation === "move" && form.has("detach_routes")
                  ? { detach_routes: true }
                  : {}),
              },
              "POST",
            );
            const root = result.resources[0];
            const url =
              root.kind === "projects"
                ? `/project/${root.id}`
                : `/workspace/${destination}/${root.kind}${root.kind === "volumes" ? "" : `/${root.id}`}`;
            ui.notify(
              [
                operation === "copy" ? "Resources copied." : "Resources moved.",
                ...result.notes,
              ].join(" "),
            );
            close();
            navigate(url);
          }}
        >
          <ServicePicker
            label="Operation"
            value={operation}
            options={[
              { value: "copy", label: "Copy configuration and selected data" },
              { value: "move", label: "Move existing resources" },
            ]}
            onChange={(value) => setOperation(value as Operation)}
          />
          <ServicePicker
            label="Destination workspace"
            value={destination}
            options={destinations.map((workspace) => ({
              value: workspace.id,
              label: workspace.name,
            }))}
            onChange={setDestination}
          />
          {operation === "move" && (
            <label className="inline-check">
              <input type="checkbox" name="detach_routes" />
              Detach public routes before moving. Domain ownership and
              assignments stay in the source workspace.
            </label>
          )}
          {linked.length > 0 && (
            <fieldset className="transfer-links">
              <legend>Linked resources</legend>
              <p className="small muted">
                {operation === "copy"
                  ? "Include linked resources to keep their connections in the copy."
                  : "Keep linked resources selected to preserve connections. Some connections can’t be split."}
              </p>
              {linked.map((item, index) => (
                <label className="transfer-link" key={item.id || index}>
                  <input
                    type="checkbox"
                    checked={chosen.includes(item)}
                    disabled={!eligible(item)}
                    onChange={(event) =>
                      setExcluded((current) =>
                        event.target.checked
                          ? current.filter((id) => id !== key(item))
                          : [...current, key(item)],
                      )
                    }
                  />
                  <span>{item.name || "Restricted resource"}</span>
                  <span className="small muted">
                    {types[item.kind]}
                    {!eligible(item) && " · Permission required"}
                  </span>
                </label>
              ))}
            </fieldset>
          )}
          {data.warnings?.map((warning) => (
            <div key={warning} className="service-notice" role="status">
              {warning}
            </div>
          ))}
          {emptyDataServices.map((service) => (
            <div key={service.id} className="service-notice" role="status">
              {service.name} will be copied with an empty data volume unless you
              include its original volume.
            </div>
          ))}
          {operation === "copy" && (
            <p className="small muted">
              Copies don’t bring over deployments, domains or published ports.
              Stop workloads that use any volumes you’re copying.
            </p>
          )}
          <div className="form-actions">
            <button type="button" onClick={close}>
              Cancel
            </button>
            <button type="submit" className="primary" disabled={!target}>
              {action} resources
            </button>
          </div>
        </AsyncForm>
      )}
    </ServiceModal>
  );
}
