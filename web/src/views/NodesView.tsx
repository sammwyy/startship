import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { useLiveFeed } from "../providers/LiveProvider";
import { ErrorMessage, Field, Loading } from "../components/ui";
import { AgentListenerForm } from "../components/AgentListenerForm";
import { request } from "../services/api";
import { queries } from "../services/queries";

interface Node {
  id: string;
  name: string;
  kind: string;
  state: string;
  version?: string;
  protocol?: number;
  last_seen_at?: number;
  capabilities: { architecture?: string; docker?: boolean };
  capacity: { cpus?: number; memory_bytes?: number; disk_free_bytes?: number };
  workspaces?: string[];
}

interface Inventory {
  nodes: Node[];
  next?: string;
  enrollment_enabled: boolean;
}

interface Invitation {
  command: string;
  invitation: string;
  expires_at: number;
}

export function NodesView() {
  const { can } = useSession();
  const manage = can("nodes.manage");
  const ui = useUI();
  const live = useLiveFeed<Inventory>(
    can("nodes.view") ? { topic: "nodes" } : null,
  );
  const initial = useQuery({
    queryKey: ["system/nodes"],
    queryFn: () => request<Inventory>("system/nodes"),
    enabled: can("nodes.view"),
  });
  const teams = useQuery({ ...queries.workspaces(), enabled: manage });
  const [edit, setEdit] = useState<Node | "new" | "manual" | null>(null);
  const [listener, setListener] = useState(false);
  const [invitation, setInvitation] = useState<Invitation | null>(null);
  const [enrollment, setEnrollment] = useState("");
  const [extra, setExtra] = useState<Inventory | null>(null);
  const page = live.data || initial.data;
  if (!can("nodes.view")) return <p className="note">You cannot view nodes.</p>;
  if (!page)
    return initial.error ? <ErrorMessage error={initial.error} /> : <Loading />;
  const cursor = extra ? extra.next : page.next;
  const nodes = [...page.nodes, ...(extra?.nodes || [])];

  async function action(node: Node, operation: string) {
    const messages: Record<string, string> = {
      drain: `Drain ${node.name}? Existing deployments stay online; new deployments cannot use it.`,
      revoke: `Revoke ${node.name}? Edge access is stopped, but workloads are not deleted from the host.`,
      delete: `Delete the unused enrollment for ${node.name}?`,
    };
    if (!window.confirm(messages[operation])) return;
    await request(
      `system/nodes/${node.id}${operation === "delete" ? "" : `/${operation}`}`,
      undefined,
      operation === "delete" ? "DELETE" : "POST",
    );
    if (live.status !== "connected") await initial.refetch();
  }

  return (
    <div className="node-settings">
      <section
        className="panel panel-pad nodes-intro"
        aria-labelledby="node-inventory-title"
      >
        <div className="section-head">
          <div>
            <h2 id="node-inventory-title">Execution nodes</h2>
            <p className="small muted">
              Local deployments need no agent. Assign an agent to a workspace to
              make it available for placement.
            </p>
          </div>
          {manage && (
            <div className="row">
              <button onClick={() => setListener(!listener)}>
                Agent listener
              </button>
              {page.enrollment_enabled && (
                <>
                  <button
                    onClick={() => {
                      setInvitation(null);
                      setEnrollment("");
                      setEdit("manual");
                    }}
                  >
                    Enroll agent
                  </button>
                  <button
                    className="button primary"
                    onClick={() => {
                      setInvitation(null);
                      setEnrollment("");
                      setEdit("new");
                    }}
                  >
                    Add node
                  </button>
                </>
              )}
            </div>
          )}
        </div>
        {!page.enrollment_enabled && (
          <p className="small muted">
            Agent enrollment is disabled on this control plane.
          </p>
        )}
        {live.status === "disconnected" && (
          <p className="note">
            Live updates are disconnected. Node status may be stale.
          </p>
        )}
        {live.error && <ErrorMessage error={live.error} />}
      </section>
      {listener && (
        <AgentListenerForm
          onSaved={() => {
            if (live.status !== "connected") void initial.refetch();
          }}
        />
      )}
      {edit && (
        <section className="panel panel-pad" aria-labelledby="node-edit-title">
          <h2 id="node-edit-title">
            {edit === "new"
              ? "Add node"
              : edit === "manual"
                ? "Enroll an agent"
                : `Edit ${edit.name}`}
          </h2>
          <form
            key={typeof edit === "string" ? edit : edit.id}
            onSubmit={(event) => {
              event.preventDefault();
              const form = new FormData(event.currentTarget);
              ui.run(async () => {
                const data = {
                  name: String(form.get("name")),
                  workspaces: form.getAll("workspace").map(String),
                };
                if (edit === "new") {
                  setInvitation(
                    await request<Invitation>("system/nodes/invitations", data),
                  );
                } else if (edit === "manual") {
                  const bundle = await request<unknown>(
                    "system/nodes/enrollments",
                    data,
                  );
                  setEnrollment(JSON.stringify(bundle, null, 2));
                } else {
                  await request(`system/nodes/${edit.id}`, data, "PATCH");
                }
                setEdit(null);
                if (live.status !== "connected") await initial.refetch();
              });
            }}
          >
            <Field
              label="Node name"
              name="name"
              required
              maxLength={80}
              defaultValue={typeof edit === "string" ? "" : edit.name}
            />
            <fieldset>
              <legend>Allowed workspaces</legend>
              {teams.data?.map((workspace) => (
                <label key={workspace.id} className="check-row">
                  <input
                    type="checkbox"
                    name="workspace"
                    value={workspace.id}
                    defaultChecked={
                      typeof edit !== "string" &&
                      edit.workspaces?.includes(workspace.id)
                    }
                  />
                  {workspace.name}
                </label>
              ))}
            </fieldset>
            <div className="section-head">
              <button type="button" onClick={() => setEdit(null)}>
                Cancel
              </button>
              <button className="button primary" type="submit">
                {edit === "new"
                  ? "Create invitation"
                  : edit === "manual"
                    ? "Create enrollment"
                    : "Save node"}
              </button>
            </div>
          </form>
        </section>
      )}
      {invitation && (
        <section
          className="panel panel-pad"
          aria-labelledby="agent-invitation-title"
        >
          <div className="section-head">
            <h2 id="agent-invitation-title">Join from the worker</h2>
            <button onClick={() => setInvitation(null)}>Dismiss</button>
          </div>
          <p className="small muted">
            Run this command in a root shell on the worker, then paste the
            invitation into its hidden prompt, not into the shell. The
            invitation works once and expires at{" "}
            {new Date(invitation.expires_at * 1000).toLocaleTimeString()}.
          </p>
          <textarea
            aria-label="Worker command"
            readOnly
            value={invitation.command}
            rows={3}
          />
          <div className="row">
            <button
              onClick={() =>
                ui.run(async () => {
                  await navigator.clipboard.writeText(invitation.command);
                  ui.notify("Worker command copied");
                })
              }
            >
              Copy command
            </button>
            <button
              onClick={() =>
                ui.run(async () => {
                  await navigator.clipboard.writeText(invitation.invitation);
                  ui.notify("Invitation copied");
                })
              }
            >
              Copy invitation
            </button>
          </div>
        </section>
      )}
      {enrollment && (
        <section
          className="panel panel-pad"
          aria-labelledby="agent-credential-title"
        >
          <div className="section-head">
            <h2 id="agent-credential-title">One-time enrollment</h2>
            <button onClick={() => setEnrollment("")}>Dismiss</button>
          </div>
          <p className="small muted">
            Save this JSON to a private file on the agent host. It expires in 15
            minutes and cannot be shown again.
          </p>
          <pre>
            <code>
              chmod 600 enroll.json{"\n"}startship-agent --enroll enroll.json
            </code>
          </pre>
          <textarea
            aria-label="Enrollment JSON"
            readOnly
            value={enrollment}
            rows={4}
          />
          <button
            onClick={() =>
              ui.run(async () => {
                await navigator.clipboard.writeText(enrollment);
                ui.notify("Enrollment copied");
              })
            }
          >
            Copy enrollment
          </button>
        </section>
      )}
      <div className="panel table-panel">
        <table className="domain-table">
          <thead>
            <tr>
              <th>Node</th>
              <th>Status</th>
              <th>Capacity</th>
              <th>Version</th>
              <th>Last seen</th>
              {manage && <th>Actions</th>}
            </tr>
          </thead>
          <tbody>
            {nodes.map((node) => (
              <tr key={node.id}>
                <td>
                  <strong>{node.name}</strong>
                  <br />
                  <span className="small muted">
                    {node.kind === "local"
                      ? "Implicit local executor"
                      : `${node.capabilities.architecture || "Remote"} agent`}
                  </span>
                </td>
                <td>{node.state[0].toUpperCase() + node.state.slice(1)}</td>
                <td>
                  {node.capacity.cpus
                    ? `${node.capacity.cpus} CPU${node.capacity.memory_bytes ? ` · ${(node.capacity.memory_bytes / 2 ** 30).toFixed(1)} GiB` : ""}`
                    : "—"}
                </td>
                <td>
                  {node.version || "—"}
                  {node.protocol && (
                    <>
                      <br />
                      <span className="small muted">
                        Protocol {node.protocol}
                      </span>
                    </>
                  )}
                </td>
                <td>
                  {node.last_seen_at
                    ? new Date(node.last_seen_at * 1000).toLocaleString()
                    : "—"}
                </td>
                {manage && (
                  <td>
                    {node.kind === "agent" && node.state !== "revoked" && (
                      <>
                        <button onClick={() => setEdit(node)}>Edit</button>{" "}
                        {node.state === "planned" ? (
                          <button
                            onClick={() => ui.run(() => action(node, "delete"))}
                          >
                            Delete
                          </button>
                        ) : (
                          <>
                            {node.state !== "draining" && (
                              <button
                                onClick={() =>
                                  ui.run(() => action(node, "drain"))
                                }
                              >
                                Drain
                              </button>
                            )}{" "}
                            <button
                              onClick={() =>
                                ui.run(() => action(node, "revoke"))
                              }
                            >
                              Revoke
                            </button>
                          </>
                        )}
                      </>
                    )}
                  </td>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {cursor && (
        <button
          onClick={() =>
            ui.run(async () => {
              const next = await request<Inventory>(
                `system/nodes?after=${encodeURIComponent(cursor)}`,
              );
              setExtra({
                ...next,
                nodes: [...(extra?.nodes || []), ...next.nodes],
              });
            })
          }
        >
          Load more nodes
        </button>
      )}
    </div>
  );
}
