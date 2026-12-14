import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ErrorMessage } from "../../components/ui";
import { ApiError, request } from "../../services/api";

const fields = {
  "deploy.artifact": "Artifact path",
  "deploy.static": "Serve as static files",
  "deploy.command": "Start command",
};

interface PipelineChange {
  field: keyof typeof fields;
  current: string | boolean;
  proposed: string | boolean;
}

interface Diagnosis {
  explanation: string;
  evidence: string[];
  confidence: "high" | "inconclusive";
  changes?: PipelineChange[];
  can_apply: boolean;
}

function settingValue(value: PipelineChange["current"]) {
  return typeof value === "boolean"
    ? value
      ? "On"
      : "Off"
    : value || "Not set";
}

export function DeploymentDiagnosis({ release }: { release: string }) {
  const path = `releases/${release}/diagnosis`;
  const diagnosis = useQuery({
    queryKey: [path],
    queryFn: ({ signal }) => request<Diagnosis>(path, undefined, "GET", signal),
    retry: false,
  });
  const [preview, setPreview] = useState<Diagnosis>();
  const [pending, setPending] = useState(false);
  const [applied, setApplied] = useState<Diagnosis>();
  const [applyError, setApplyError] = useState<unknown>(null);
  const stale = applyError instanceof ApiError && applyError.status === 409;
  const report = applied || preview || diagnosis.data;

  async function apply() {
    if (!preview?.changes || !preview.can_apply || pending || stale) return;
    setPending(true);
    setApplyError(null);
    try {
      await request(path, { changes: preview.changes });
      setApplied(preview);
      setPreview(undefined);
    } catch (error) {
      setApplyError(error);
    } finally {
      setPending(false);
    }
  }

  function closePreview() {
    setPreview(undefined);
    setApplyError(null);
    if (stale) void diagnosis.refetch();
  }

  return (
    <section
      className="panel panel-pad deployment-diagnosis"
      aria-label="Failure diagnosis"
    >
      <div className="diagnosis-heading">
        <h3>Failure diagnosis</h3>
        {report && (
          <span className="badge">
            {report.confidence === "high" ? "High confidence" : "Inconclusive"}
          </span>
        )}
      </div>
      {!report && diagnosis.isPending && (
        <p className="small muted">Reading deployment evidence…</p>
      )}
      {!report && <ErrorMessage error={diagnosis.error} />}
      {report && (
        <>
          <p>{report.explanation}</p>
          {report.evidence.length > 0 && (
            <div className="diagnosis-evidence">
              <strong className="small">Log evidence</strong>
              <pre>{report.evidence.join("\n")}</pre>
            </div>
          )}
          {applied ? (
            <p role="status" className="small">
              Pipeline settings updated. No deployment was started.
            </p>
          ) : preview?.changes ? (
            <div className="diagnosis-preview">
              <table role="table">
                <caption>Project pipeline changes</caption>
                <thead>
                  <tr>
                    <th scope="col">Setting</th>
                    <th scope="col">Change</th>
                  </tr>
                </thead>
                <tbody role="rowgroup">
                  {preview.changes.map(({ field, current, proposed }) => (
                    <tr key={field} role="row">
                      <th scope="row" role="rowheader">
                        {fields[field]}
                      </th>
                      <td
                        role="cell"
                        aria-label={`Current: ${settingValue(current)}. Proposed: ${settingValue(proposed)}.`}
                      >
                        <div className="diagnosis-change">
                          <span className="diagnosis-change-current">
                            <span
                              className="diagnosis-value-label"
                              aria-hidden="true"
                            >
                              Current
                            </span>
                            <del>
                              <code>{settingValue(current)}</code>
                            </del>
                          </span>
                          <span className="diagnosis-change-next">
                            <span
                              className="diagnosis-change-arrow"
                              aria-hidden="true"
                            >
                              →
                            </span>
                            <span
                              className="diagnosis-value-label"
                              aria-hidden="true"
                            >
                              Proposed
                            </span>
                            <strong>
                              <code>{settingValue(proposed)}</code>
                            </strong>
                          </span>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <p className="small muted">
                Only these settings will change. Applying does not retry this
                deployment.
              </p>
              {!preview.can_apply && (
                <p className="small muted">
                  You do not have permission to edit this pipeline.
                </p>
              )}
              <ErrorMessage error={applyError} />
              <div className="diagnosis-actions">
                <button onClick={closePreview} disabled={pending}>
                  {stale ? "Close and refresh" : "Cancel"}
                </button>
                {preview.can_apply && (
                  <button
                    className="primary"
                    disabled={pending || stale}
                    onClick={() => void apply()}
                  >
                    {pending ? "Applying…" : "Apply fix"}
                  </button>
                )}
              </div>
            </div>
          ) : report.changes ? (
            <div className="diagnosis-actions">
              <button
                disabled={diagnosis.isFetching}
                onClick={() => setPreview(report)}
              >
                Preview fix
              </button>
            </div>
          ) : (
            <p className="small muted">
              No correction proposed. Review the build logs for more context.
            </p>
          )}
        </>
      )}
    </section>
  );
}
