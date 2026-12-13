import { useState } from "react";
import { ServicePicker } from "../../components/ServiceUI";
import { AsyncForm, Field } from "../../components/ui";

export type RuleKind = "redirect" | "rewrite" | "header";
export type MatchKind = "exact" | "prefix" | "wildcard";
export type HeaderAction = "set" | "append" | "remove";

export interface RoutingRule {
  kind: RuleKind;
  match: MatchKind;
  path: string;
  target?: string;
  status?: number;
  preserve_query?: boolean;
  action?: HeaderAction;
  name?: string;
  value?: string;
}

export function RoutingRuleEditor({
  kind,
  rule,
  onSave,
  onCancel,
}: {
  kind: RuleKind;
  rule?: RoutingRule;
  onSave: (rule: RoutingRule) => Promise<void>;
  onCancel: () => void;
}) {
  const [match, setMatch] = useState<MatchKind>(rule?.match ?? "exact");
  const [status, setStatus] = useState(String(rule?.status ?? 302));
  const [action, setAction] = useState<HeaderAction>(rule?.action ?? "set");
  const label = kind === "header" ? "response header" : kind;
  return (
    <AsyncForm
      className="panel routing-editor"
      onSubmit={async (data) => {
        const path = String(data.get("path")).trim();
        const base: RoutingRule = { kind, match, path };
        if (kind === "header") {
          base.action = action;
          base.name = String(data.get("name")).trim();
          if (action !== "remove") base.value = String(data.get("value"));
        } else {
          base.target = String(data.get("target")).trim();
          if (kind === "redirect") {
            base.status = Number(status);
            base.preserve_query = data.has("preserve_query");
          }
        }
        await onSave(base);
      }}
    >
      <h3>
        {rule ? "Edit" : "Add"} {label}
      </h3>
      <div className="routing-fields">
        <div>
          <ServicePicker
            label="Match type"
            value={match}
            onChange={(value) => setMatch(value as MatchKind)}
            options={[
              { value: "exact", label: "Exact path" },
              { value: "prefix", label: "Path prefix" },
              { value: "wildcard", label: "Wildcard" },
            ]}
          />
        </div>
        <Field
          label="Match path"
          name="path"
          required
          placeholder={match === "wildcard" ? "/old-blog/*" : "/old-blog"}
          defaultValue={rule?.path}
        />
        {kind === "header" ? (
          <>
            <div>
              <ServicePicker
                label="Header action"
                value={action}
                onChange={(value) => setAction(value as HeaderAction)}
                options={[
                  { value: "set", label: "Set" },
                  { value: "append", label: "Append" },
                  { value: "remove", label: "Remove" },
                ]}
              />
            </div>
            <Field
              label="Header name"
              name="name"
              placeholder="X-Robots-Tag"
              defaultValue={rule?.name}
              required
            />
            {action !== "remove" && (
              <Field
                label="Header value"
                name="value"
                placeholder="noindex"
                defaultValue={rule?.value}
              />
            )}
          </>
        ) : (
          <>
            <Field
              label="Destination"
              name="target"
              required
              placeholder={match === "wildcard" ? "/blog/$1" : "/blog"}
              defaultValue={rule?.target}
            />
            {kind === "redirect" && (
              <div>
                <ServicePicker
                  label="Status code"
                  value={status}
                  onChange={setStatus}
                  options={[
                    { value: "301", label: "301 Moved Permanently" },
                    { value: "302", label: "302 Found" },
                    { value: "307", label: "307 Temporary Redirect" },
                    { value: "308", label: "308 Permanent Redirect" },
                  ]}
                />
              </div>
            )}
          </>
        )}
      </div>
      {kind === "redirect" && (
        <label className="routing-checkbox">
          <input
            type="checkbox"
            name="preserve_query"
            defaultChecked={rule?.preserve_query}
          />
          Preserve request query string
        </label>
      )}
      <div className="routing-actions">
        <button type="button" onClick={onCancel}>
          Cancel
        </button>
        <button className="primary">{rule ? "Save rule" : "Add rule"}</button>
      </div>
    </AsyncForm>
  );
}
