import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Icon } from "../../components/Icon";
import { ErrorMessage } from "../../components/ui";
import { useLiveSubscription } from "../../providers/LiveProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { DeploymentEnvironment } from "../../services/types";
import {
  RoutingRuleEditor,
  type RoutingRule,
  type RuleKind,
} from "./RoutingRuleEditor";
import { RoutingRuleTester } from "./RoutingRuleTester";
import "./RoutingRulesPanel.css";

interface RulesView {
  rules: RoutingRule[];
  version: string;
  can_manage: boolean;
}

const sections = [
  {
    kind: "redirect",
    label: "Redirects",
    singular: "redirect",
    help: "Send visitors to a new URL. The first matching redirect or rewrite wins.",
  },
  {
    kind: "rewrite",
    label: "Rewrites",
    singular: "rewrite",
    help: "Change the path sent to your app without changing the URL visitors see.",
  },
  {
    kind: "header",
    label: "Response Headers",
    singular: "response header",
    help: "Set, append, or remove headers on responses. Matches use the original request path.",
  },
] as const;

const header = (name: string, value: string, path = "/"): RoutingRule => ({
  kind: "header",
  match: "prefix",
  path,
  action: "set",
  name,
  value,
});
const presets = {
  "Security Headers": [
    header("X-Content-Type-Options", "nosniff"),
    header("Referrer-Policy", "strict-origin-when-cross-origin"),
  ],
  "Immutable Assets": [
    header("Cache-Control", "public, max-age=31536000, immutable", "/assets"),
  ],
  "No-Index": [header("X-Robots-Tag", "noindex")],
};

function ruleDescription(rule: RoutingRule) {
  if (rule.kind === "redirect") return `${rule.status} → ${rule.target}`;
  if (rule.kind === "rewrite") return `→ ${rule.target}`;
  return `${rule.action} ${rule.name}${rule.action !== "remove" ? `: ${rule.value ?? ""}` : ""}`;
}

export function RoutingRulesPanel({
  projectId,
  environment,
}: {
  projectId: string;
  environment: DeploymentEnvironment;
}) {
  const endpoint = `projects/${projectId}/environments/${environment.id}/routing-rules`;
  const queryKey = [endpoint];
  const { data, error, isPending } = useQuery({
    queryKey,
    queryFn: ({ signal }) =>
      request<RulesView>(endpoint, undefined, "GET", signal),
  });
  const liveError = useLiveSubscription({
    topic: "routing_rules",
    project_id: projectId,
    environment_id: environment.id,
  });
  const client = useQueryClient();
  const ui = useUI();
  const [kind, setKind] = useState<RuleKind>("redirect");
  const [editor, setEditor] = useState<{ index?: number; version: string }>();
  const [saving, setSaving] = useState(false);
  const section = sections.find((section) => section.kind === kind)!;
  if (!data)
    return isPending ? (
      <p className="note">Loading routing rules…</p>
    ) : (
      <ErrorMessage error={error ?? liveError} />
    );
  const { rules, version, can_manage } = data;
  const visible = rules
    .map((rule, index) => ({ rule, index }))
    .filter(({ rule }) => rule.kind === kind);
  const stale = editor && editor.version !== version;

  async function save(next: RoutingRule[]) {
    setSaving(true);
    try {
      const saved = await request<RulesView>(
        endpoint,
        { rules: next, version },
        "PUT",
      );
      client.setQueryData(queryKey, saved);
      ui.notify("Routing rules saved");
    } finally {
      setSaving(false);
    }
  }

  function move(index: number, offset: number) {
    const copy = [...rules];
    [copy[index], copy[index + offset]] = [copy[index + offset], copy[index]];
    ui.run(() => save(copy));
  }

  return (
    <div className="routing-layout">
      <section className="routing-config" aria-label="Routing rule editor">
        <div
          className="settings-navigation routing-types"
          aria-label="Rule types"
        >
          {sections.map((item) => (
            <button
              type="button"
              key={item.kind}
              aria-pressed={item.kind === kind}
              onClick={() => {
                setEditor(undefined);
                setKind(item.kind);
              }}
            >
              {item.label}
            </button>
          ))}
        </div>
        <ErrorMessage error={error ?? liveError} />
        <div className="routing-intro">
          <div>
            <h2>{section.label}</h2>
            <p className="muted">{section.help}</p>
          </div>
          {can_manage && !editor && (
            <button
              type="button"
              disabled={saving}
              onClick={() => setEditor({ version })}
            >
              <Icon name="plus" /> Add {section.singular}
            </button>
          )}
        </div>
        {kind === "header" && can_manage && !editor && (
          <div className="routing-presets" aria-label="Header presets">
            <span className="muted">Presets</span>
            {Object.entries(presets).map(([name, additions]) => {
              const missing = additions.filter(
                (entry) =>
                  !rules.some(
                    (rule) =>
                      rule.kind === "header" &&
                      rule.path === entry.path &&
                      rule.match === entry.match &&
                      rule.action === entry.action &&
                      rule.name?.toLowerCase() === entry.name?.toLowerCase() &&
                      rule.value === entry.value,
                  ),
              );
              return (
                <button
                  key={name}
                  type="button"
                  title={
                    name === "Immutable Assets"
                      ? "Apply to /assets and its subpaths"
                      : undefined
                  }
                  disabled={saving || missing.length === 0}
                  onClick={() => ui.run(() => save([...rules, ...missing]))}
                >
                  {name}
                </button>
              );
            })}
          </div>
        )}
        {editor &&
          can_manage &&
          (stale ? (
            <div className="panel routing-empty">
              <p role="alert">
                Rules changed while you were editing. Reopen the editor to use
                the latest rules.
              </p>
              <button onClick={() => setEditor(undefined)}>Close editor</button>
            </div>
          ) : (
            <RoutingRuleEditor
              key={editor.index ?? "new"}
              kind={kind}
              rule={
                editor.index === undefined ? undefined : rules[editor.index]
              }
              onCancel={() => setEditor(undefined)}
              onSave={async (next) => {
                const copy = [...rules];
                if (editor.index === undefined) copy.push(next);
                else copy[editor.index] = next;
                await save(copy);
                setEditor(undefined);
              }}
            />
          ))}
        {visible.length ? (
          <ul className="panel routing-list" aria-label={section.label}>
            {visible.map(({ rule, index }) => (
              <li key={index}>
                <div className="routing-rule-text">
                  <strong>
                    <code>{rule.path}</code>
                  </strong>
                  <p className="muted">
                    {rule.match} · <code>{ruleDescription(rule)}</code>
                  </p>
                </div>
                {can_manage && !editor && (
                  <div className="routing-actions">
                    <button
                      title="Move earlier in evaluation"
                      aria-label={`Move ${rule.path} earlier`}
                      disabled={saving || index === 0}
                      onClick={() => move(index, -1)}
                    >
                      ↑
                    </button>
                    <button
                      title="Move later in evaluation"
                      aria-label={`Move ${rule.path} later`}
                      disabled={saving || index === rules.length - 1}
                      onClick={() => move(index, 1)}
                    >
                      ↓
                    </button>
                    <button
                      aria-label={`Edit ${rule.path}`}
                      disabled={saving}
                      onClick={() => setEditor({ index, version })}
                    >
                      Edit
                    </button>
                    <button
                      aria-label={`Remove ${rule.path}`}
                      disabled={saving}
                      onClick={() =>
                        ui.run(() =>
                          save(
                            rules.filter((_, position) => position !== index),
                          ),
                        )
                      }
                    >
                      Remove
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        ) : (
          !editor && (
            <p className="panel routing-empty muted">
              No {section.label.toLowerCase()} configured for {environment.name}
              .
            </p>
          )
        )}
      </section>
      <RoutingRuleTester key={version} endpoint={endpoint} />
    </div>
  );
}
