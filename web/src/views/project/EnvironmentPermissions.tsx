import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { request } from "../../services/api";
import { queries } from "../../services/queries";
import { AsyncForm, ErrorMessage, Field } from "../../components/ui";
import { ServicePicker } from "../../components/ServiceUI";
import { text } from "../../lib/project";

interface DenyRule {
  subject_type: "user" | "role";
  subject_id: string;
  permission: string;
}

interface EnvironmentAccess {
  version: number;
  denies: DenyRule[];
}

export function EnvironmentPermissions({
  path,
  environmentVersion,
  onSave,
}: {
  path: string;
  environmentVersion: number;
  onSave: () => Promise<void>;
}) {
  const endpoint = `${path}/access`;
  const policy = useQuery({
    queryKey: [endpoint, environmentVersion],
    queryFn: () => request<EnvironmentAccess>(endpoint),
  });
  const permissions = useQuery(queries.permissions());
  const [draft, setDraft] = useState<EnvironmentAccess>();
  const current = draft ?? policy.data;
  const [type, setType] = useState<DenyRule["subject_type"]>("user");
  const [permission, setPermission] = useState("project.view");
  return (
    <section className="panel panel-pad project-form">
      <h2>Environment permissions</h2>
      <p>
        These rules restrict existing project access. They cannot grant access.
      </p>
      <ErrorMessage error={policy.error || permissions.error} />
      {current && (
        <>
          {current.denies.map((rule, index) => (
            <div key={JSON.stringify(rule)}>
              {rule.subject_type}: {rule.subject_id} · {rule.permission}{" "}
              <button
                onClick={() =>
                  setDraft({
                    ...current,
                    denies: current.denies.filter((_, i) => i !== index),
                  })
                }
              >
                Remove restriction
              </button>
            </div>
          ))}
          <AsyncForm
            onSubmit={async (form) => {
              const rule = {
                subject_type: type,
                subject_id: text(form, "subject_id").trim(),
                permission,
              };
              if (!rule.subject_id) throw new Error("Enter a subject ID.");
              if (
                current.denies.some(
                  (item) =>
                    item.subject_type === rule.subject_type &&
                    item.subject_id === rule.subject_id &&
                    item.permission === rule.permission,
                )
              )
                throw new Error("This restriction already exists.");
              setDraft({ ...current, denies: [...current.denies, rule] });
            }}
          >
            <ServicePicker
              label="Subject type"
              value={type}
              onChange={(value) => setType(value === "role" ? "role" : "user")}
              options={[
                { value: "user", label: "User" },
                { value: "role", label: "Role" },
              ]}
            />
            <Field
              name="subject_id"
              label="Assigned user or role ID"
              required
            />
            <ServicePicker
              label="Permission to deny"
              value={permission}
              onChange={setPermission}
              options={(permissions.data?.permissions ?? [])
                .filter((item) => item.scope === "project")
                .map((item) => ({ value: item.key, label: item.label }))}
            />
            <button disabled={!permissions.data}>Add restriction</button>
          </AsyncForm>
          {draft && (
            <AsyncForm
              onSubmit={async () => {
                await request(endpoint, draft, "PUT");
                await onSave();
                setDraft(undefined);
              }}
            >
              <button className="primary">Save restrictions</button>
              <button type="button" onClick={() => setDraft(undefined)}>
                Discard changes
              </button>
            </AsyncForm>
          )}
        </>
      )}
    </section>
  );
}
