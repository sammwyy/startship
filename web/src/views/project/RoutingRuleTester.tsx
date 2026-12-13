import { useState } from "react";
import { AsyncForm, Field } from "../../components/ui";
import { request } from "../../services/api";
import type { HeaderAction } from "./RoutingRuleEditor";

interface TestResult {
  redirect?: { status: number; location: string };
  rewrite?: { location: string };
  upstream_path?: string;
  headers: {
    index: number;
    action: HeaderAction;
    name: string;
    value?: string;
  }[];
}

export function RoutingRuleTester({ endpoint }: { endpoint: string }) {
  const [result, setResult] = useState<TestResult>();
  return (
    <section
      className="panel routing-tester"
      aria-labelledby="routing-tester-title"
    >
      <div>
        <h2 id="routing-tester-title">Rule Tester</h2>
        <p className="muted">Test saved rules without contacting your app.</p>
      </div>
      <AsyncForm
        onSubmit={async (data) => {
          setResult(undefined);
          setResult(
            await request<TestResult>(`${endpoint}/test`, {
              path: String(data.get("path")).trim(),
              method: "GET",
            }),
          );
        }}
      >
        <div className="routing-test-input">
          <Field
            label="Request path"
            name="path"
            required
            placeholder="/old-blog/post?a=1"
          />
          <button className="primary">Test path</button>
        </div>
      </AsyncForm>
      <div aria-live="polite">
        {result && (
          <dl className="routing-result">
            {result.redirect ? (
              <>
                <dt>Redirect</dt>
                <dd>
                  <strong>{result.redirect.status}</strong> ·{" "}
                  <code>{result.redirect.location}</code>
                </dd>
              </>
            ) : (
              <>
                <dt>{result.rewrite ? "Rewritten path" : "Upstream path"}</dt>
                <dd>
                  <code>{result.upstream_path}</code>
                </dd>
                <dt>Response headers</dt>
                <dd>
                  {result.headers.length === 0
                    ? "No matching header rules"
                    : result.headers.map((header) => (
                        <div key={header.index}>
                          <strong>{header.action}</strong>{" "}
                          <code>
                            {header.name}
                            {header.action !== "remove" &&
                              `: ${header.value ?? ""}`}
                          </code>
                        </div>
                      ))}
                </dd>
              </>
            )}
          </dl>
        )}
      </div>
    </section>
  );
}
