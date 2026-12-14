import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { environmentData, sourceRequest, text } from "../lib/project";
import { normalizeDomainName } from "../lib/domains";
import { request } from "../services/api";
import { useCertificates } from "../services/certificates";
import { queries } from "../services/queries";
import type {
  DeploymentEnvironment,
  PipelineTemplate,
  Project,
} from "../services/types";
import { Icon } from "./Icon";
import { CertificatePicker } from "./CertificatePicker";
import { PipelineTemplateModal } from "./PipelineTemplateModal";
import { ServicePicker } from "./ServiceUI";
import { SourceFields, type SourcePreviewState } from "./SourceFields";
import { TemplateIcon } from "./TemplateIcon";
import "./ProjectOnboarding.css";

const steps = ["Source", "Domains", "Environment", "Review"];
const descriptions = [
  "Connect your code and choose how Startship should build it.",
  "Give your project a public address, or add one later.",
  "Set the variables your project needs before its first deployment.",
  "Check your configuration before creating the project.",
];
const auto: PipelineTemplate = {
  id: "auto",
  name: "Auto-detect",
  category: "Automatic",
  icon: "auto",
  description: "Detect the pipeline from your source on each deployment.",
  pipeline: { build: {}, test: { expect_exit_code: 0 }, deploy: {} },
};
type Domain = {
  id: number;
  host: string;
  https: boolean;
  root: string;
  certificate: string;
};
type Variable = { id: number; key: string; value: string; kind: string };
const errorText = (error: unknown) =>
  error instanceof Error ? error.message : String(error);
const hostname =
  /^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
const variableName = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function ProjectOnboarding({
  workspaceId,
  canDeploy,
  canDomains,
  canCertificates,
  admin,
  canVariables,
  canSecrets,
  onClose,
  onCreated,
}: {
  workspaceId: string;
  canDeploy: boolean;
  canDomains: boolean;
  canCertificates: boolean;
  admin?: boolean;
  canVariables: boolean;
  canSecrets: boolean;
  onClose: () => void;
  onCreated: (project: Project, deployed: boolean) => void;
}) {
  const id = useId(),
    dialog = useRef<HTMLDialogElement>(null),
    body = useRef<HTMLDivElement>(null),
    heading = useRef<HTMLHeadingElement>(null);
  const nextId = useRef(0);
  const [step, setStep] = useState(0),
    [source, setSource] = useState<FormData>();
  const [name, setName] = useState(""),
    [sourceLabel, setSourceLabel] = useState("");
  const [preview, setPreview] = useState<SourcePreviewState>({
    status: "idle",
  });
  const [template, setTemplate] = useState(auto),
    [picker, setPicker] = useState(false);
  const [root, setRoot] = useState(".");
  const [buildImage, setBuildImage] = useState("alpine:3.23"),
    [build, setBuild] = useState("");
  const [command, setCommand] = useState(""),
    [port, setPort] = useState("3000");
  const [staticServing, setStaticServing] = useState(false),
    [artifact, setArtifact] = useState("dist");
  const [domains, setDomains] = useState<Domain[]>([]),
    [variables, setVariables] = useState<Variable[]>([]);
  const certificates = useCertificates(
    workspaceId,
    canCertificates && step === 1,
  );
  const workspaceDomains = useQuery({
    ...queries.workspaceDomains(workspaceId),
    enabled: canCertificates && step === 1,
  });
  const [bulk, setBulk] = useState(false),
    [pasted, setPasted] = useState("");
  const [deploy, setDeploy] = useState(canDeploy),
    [busy, setBusy] = useState(false);
  const [error, setError] = useState(""),
    [created, setCreated] = useState<Project>();
  const completed = useRef(new Set<string>());
  const templates = useQuery({
    ...queries.pipelineTemplates(),
  });
  const detected = preview.status === "ready" ? preview.pipelines : [];
  const automatic = template.id === "auto";
  const detectedPipeline =
    automatic && detected.length === 1 ? detected[0] : undefined;
  const detectedTemplate = templates.data?.find(
    (option) => option.id === detectedPipeline?.template,
  );
  const pipelineDescription = detectedPipeline?.check_static_output
    ? "Static output will be checked after build."
    : detectedTemplate?.description ||
      (detected.length > 1 && automatic
        ? detected
            .map(
              ({ name, root_dir }) =>
                `${name} · ${root_dir === "." ? "Repository root" : root_dir}`,
            )
            .join(", ")
        : template.description);
  const firstKind = canVariables ? "runtime" : "secret";
  const domainRows = domains.filter(({ host }) => host.trim());
  const envRows = variables.filter(({ key, value }) => key.trim() || value);
  useEffect(() => {
    const el = dialog.current!;
    if (!el.open) el.showModal();
  }, []);
  useEffect(() => {
    if (body.current) body.current.scrollTop = 0;
    heading.current?.focus({ preventScroll: true });
  }, [step]);

  function move(to: number) {
    setError("");
    setStep(to);
  }
  function addDomain() {
    setDomains((rows) => [
      ...rows,
      {
        id: nextId.current++,
        host: "",
        https: true,
        certificate: "",
        root: detected[0]?.root_dir || root,
      },
    ]);
  }
  function addVariable() {
    setVariables((rows) => [
      ...rows,
      { id: nextId.current++, key: "", value: "", kind: firstKind },
    ]);
  }
  function importVariables() {
    try {
      const imported = Object.entries(
        environmentData(pasted.replace(/\r\n/g, "\n")),
      );
      setVariables((rows) => [
        ...rows.filter(
          (row) =>
            !imported.some(
              ([key]) => key === row.key.trim() && row.kind === firstKind,
            ),
        ),
        ...imported.map(([key, value]) => ({
          id: nextId.current++,
          key,
          value,
          kind: firstKind,
        })),
      ]);
      setPasted("");
      setBulk(false);
      setError("");
    } catch (err) {
      setError(errorText(err));
    }
  }
  async function create() {
    let project = created;
    let action = "create the project";
    setBusy(true);
    try {
      if (!project) {
        if (!source) return;
        const pipeline =
          template.id === "custom"
            ? {
                build: {
                  image: buildImage.trim(),
                  commands: build
                    .split("\n")
                    .map((line) => line.trim())
                    .filter(Boolean),
                },
                test: { expect_exit_code: 0 },
                deploy: staticServing
                  ? { static: true, artifact: artifact.trim() }
                  : { command: command.trim(), port: Number(port) },
              }
            : undefined;
        project = await request<Project>(
          "projects",
          sourceRequest(source, {
            workspace_id: workspaceId,
            name,
            build_type: template.id,
            root_dir: template.id === "auto" ? "." : root.trim(),
            ...(pipeline && { pipeline }),
          }),
        );
        setCreated(project);
      }
      const path = `projects/${project.id}`;
      for (const domain of domainRows) {
        const host = normalizeDomainName(domain.host);
        const key = `domain:${domain.id}`;
        if (completed.current.has(key)) continue;
        action = `connect ${host}`;
        await request("routes", {
          project_id: project.id,
          host,
          path_prefix: "/",
          force_https: domain.https,
          ...(domain.certificate && { certificate_id: domain.certificate }),
          root_dir: template.id === "auto" ? domain.root : root.trim(),
        });
        completed.current.add(key);
      }
      if (envRows.length && !completed.current.has("environment")) {
        action = "load the production environment";
        const environments = await request<DeploymentEnvironment[]>(
          `${path}/environments`,
        );
        const environment = environments.find((entry) => entry.production);
        if (!environment)
          throw new Error("Production environment unavailable.");
        const target = `${path}/environments/${environment.id}`;
        const plain = envRows.filter(({ kind }) => kind !== "secret");
        if (plain.length && !completed.current.has("variables")) {
          action = "save environment variables";
          const inputs = await request<{
            version: number;
            build: Record<string, string>;
            runtime: Record<string, string>;
          }>(`${target}/inputs`);
          const values = (kind: string) =>
            Object.fromEntries(
              plain
                .filter((row) => row.kind === kind)
                .map(({ key, value }) => [key.trim(), value]),
            );
          await request(
            `${target}/inputs`,
            {
              ...inputs,
              build: { ...inputs.build, ...values("build") },
              runtime: { ...inputs.runtime, ...values("runtime") },
            },
            "PUT",
          );
          completed.current.add("variables");
        }
        for (const row of envRows.filter(({ kind }) => kind === "secret")) {
          if (completed.current.has(`secret:${row.id}`)) continue;
          action = `save secret ${row.key.trim()}`;
          await request(
            `${target}/secrets/${encodeURIComponent(row.key.trim())}`,
            { value: row.value },
            "PUT",
          );
          completed.current.add(`secret:${row.id}`);
        }
        completed.current.add("environment");
      }
      if (deploy) {
        action = "queue the first deployment";
        await request(`${path}/deploy`, {});
      }
      onCreated(project, deploy);
    } catch (err) {
      setError(
        `${project ? "Project created, but setup paused. " : ""}Could not ${action}: ${errorText(err)}${project ? " You can retry or open the project to finish setup." : ""}`,
      );
    } finally {
      setBusy(false);
    }
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    try {
      if (step === 0) {
        const form = new FormData(event.currentTarget);
        const url = text(form, "git_url").trim();
        const label = url
          ? new URL(url).pathname
              .split("/")
              .filter(Boolean)
              .pop()
              ?.replace(/\.git$/, "")
          : text(form, "github_repository")
            ? (JSON.parse(text(form, "github_repository"))[2] as string)
            : (form.get("archive") as File | null)?.name;
        const title = text(form, "name").trim() || (url ? label : "");
        if (!title) throw new Error("Enter a project name.");
        sourceRequest(form);
        if (
          template.id !== "auto" &&
          (!root.trim() ||
            root.trim().startsWith("/") ||
            root.split("/").includes(".."))
        )
          throw new Error("Enter a repository-relative root directory.");
        if (
          template.id === "custom" &&
          (!buildImage.trim() ||
            (staticServing ? !artifact.trim() : !command.trim()))
        )
          throw new Error("Complete the custom build and deployment fields.");
        setName(title);
        setSourceLabel(label || "");
        setSource(form);
      } else if (step === 1) {
        const hosts = domainRows.map(({ host }) => normalizeDomainName(host));
        if (hosts.some((host) => !hostname.test(host)))
          throw new Error(
            "Enter a hostname such as app.example.com, without a URL or port.",
          );
        if (new Set(hosts).size !== hosts.length)
          throw new Error("Enter each hostname only once.");
      } else if (step === 2) {
        if (pasted.trim())
          throw new Error(
            "Import or clear the pasted variables before continuing.",
          );
        const keys = new Set<string>();
        for (const row of envRows) {
          const key = row.key.trim(),
            unique = `${row.kind}:${key}`;
          if (!variableName.test(key) || (row.kind === "secret" && !row.value))
            throw new Error(
              "Use a valid variable name and give each runtime secret a value.",
            );
          if (keys.has(unique))
            throw new Error(
              `${key} appears more than once for the same scope.`,
            );
          keys.add(unique);
        }
      } else {
        void create();
        return;
      }
      move(step + 1);
    } catch (err) {
      setError(errorText(err));
    }
  }
  return (
    <dialog
      ref={dialog}
      className="project-onboarding"
      aria-labelledby={id}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) created ? onCreated(created, false) : onClose();
      }}
    >
      <header className="onboarding-head">
        <h2 id={id}>New project</h2>
        <button
          type="button"
          className="icon-button"
          aria-label="Close onboarding"
          disabled={busy}
          onClick={() => (created ? onCreated(created, false) : onClose())}
        >
          <Icon name="close" />
        </button>
        <ol aria-label="Onboarding progress">
          {steps.map((label, i) => (
            <li
              key={label}
              aria-current={step === i ? "step" : undefined}
              data-done={i < step}
            >
              {i < step && <Icon name="check" />}
              {label}
            </li>
          ))}
        </ol>
      </header>
      <form onSubmit={submit}>
        <div className="onboarding-body" ref={body}>
          <div className="onboarding-intro">
            <h3 ref={heading} tabIndex={-1}>
              {steps[step]}
            </h3>
            <p>{descriptions[step]}</p>
          </div>
          <fieldset hidden={step !== 0} disabled={step !== 0}>
            <label>
              Project name{" "}
              <input
                name="name"
                value={name}
                onChange={(event) => setName(event.target.value)}
                placeholder="My website"
              />
            </label>
            <SourceFields
              workspaceId={workspaceId}
              preserveDraft
              previewPipeline
              onPreview={setPreview}
              advanced={
                automatic ? null : (
                  <label>
                    Root directory
                    <input
                      value={root}
                      onChange={(event) => setRoot(event.target.value)}
                    />
                  </label>
                )
              }
            />
            <div className="onboarding-pipeline">
              <TemplateIcon slug={detectedTemplate?.icon || template.icon} />
              <div className="onboarding-pipeline-copy" role="status">
                <div className="onboarding-pipeline-title">
                  <strong>
                    {detectedPipeline?.name ||
                      (automatic && detected.length > 1
                        ? "Multiple pipelines"
                        : template.name)}
                  </strong>
                  <span className="onboarding-pipeline-badge">
                    {automatic
                      ? detected.length
                        ? "Detected"
                        : "Automatic"
                      : "Selected"}
                  </span>
                </div>
                <p>
                  {automatic && preview.status === "loading"
                    ? "Detecting pipeline…"
                    : automatic && preview.status === "error"
                      ? `Could not preview the pipeline: ${preview.message}`
                      : pipelineDescription}
                </p>
                {detectedPipeline && (
                  <p>
                    {detectedPipeline.root_dir === "."
                      ? "Auto-detect is enabled"
                      : `${detectedPipeline.root_dir} · Auto-detect is enabled`}
                  </p>
                )}
              </div>
              <button type="button" onClick={() => setPicker(true)}>
                Change pipeline
              </button>
            </div>
            {picker && !templates.data && (
              <p className="onboarding-picker-status" role="status">
                {templates.error
                  ? errorText(templates.error)
                  : "Loading pipeline templates…"}
                <button type="button" onClick={() => setPicker(false)}>
                  Close
                </button>
              </p>
            )}
            {template.id === "custom" && (
              <>
                <label>
                  Build image{" "}
                  <input
                    value={buildImage}
                    onChange={(event) => setBuildImage(event.target.value)}
                    required
                  />
                </label>
                <label>
                  Build commands{" "}
                  <textarea
                    rows={3}
                    value={build}
                    onChange={(event) => setBuild(event.target.value)}
                    placeholder="One command per line"
                  />
                </label>
                <label className="inline-check">
                  <input
                    type="checkbox"
                    checked={staticServing}
                    onChange={(event) => setStaticServing(event.target.checked)}
                  />{" "}
                  Serve static files
                </label>
                {staticServing ? (
                  <label>
                    Artifact path{" "}
                    <input
                      value={artifact}
                      onChange={(event) => setArtifact(event.target.value)}
                      required
                    />
                  </label>
                ) : (
                  <div className="onboarding-row">
                    <label>
                      Start command{" "}
                      <input
                        value={command}
                        onChange={(event) => setCommand(event.target.value)}
                        required
                      />
                    </label>
                    <label>
                      Port{" "}
                      <input
                        type="number"
                        min="1"
                        max="65535"
                        value={port}
                        onChange={(event) => setPort(event.target.value)}
                        required
                      />
                    </label>
                  </div>
                )}
              </>
            )}
          </fieldset>
          {step === 1 &&
            (canDomains ? (
              <>
                {domains.map((domain, i) => (
                  <div className="onboarding-item" key={domain.id}>
                    <div className="onboarding-row">
                      <label>
                        Hostname{" "}
                        <input
                          value={domain.host}
                          placeholder="app.example.com"
                          onChange={(event) =>
                            setDomains((rows) =>
                              rows.map((row) =>
                                row.id === domain.id
                                  ? {
                                      ...row,
                                      host: event.target.value,
                                      certificate: "",
                                    }
                                  : row,
                              ),
                            )
                          }
                        />
                      </label>
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Remove domain ${i + 1}`}
                        onClick={() =>
                          setDomains((rows) =>
                            rows.filter(({ id }) => id !== domain.id),
                          )
                        }
                      >
                        <Icon name="close" />
                      </button>
                    </div>
                    {template.id === "auto" && detected.length > 1 && (
                      <ServicePicker
                        label="Container root"
                        value={domain.root}
                        options={detected.map(({ root_dir }) => ({
                          value: root_dir,
                          label:
                            root_dir === "." ? "Repository root" : root_dir,
                        }))}
                        onChange={(root) =>
                          setDomains((rows) =>
                            rows.map((row) =>
                              row.id === domain.id ? { ...row, root } : row,
                            ),
                          )
                        }
                      />
                    )}
                    <label className="onboarding-toggle">
                      <input
                        type="checkbox"
                        role="switch"
                        className="switch"
                        checked={domain.https}
                        onChange={(event) =>
                          setDomains((rows) =>
                            rows.map((row) =>
                              row.id === domain.id
                                ? { ...row, https: event.target.checked }
                                : row,
                            ),
                          )
                        }
                      />{" "}
                      Force HTTPS
                    </label>
                    {canCertificates && (
                      <CertificatePicker
                        host={normalizeDomainName(domain.host)}
                        workspaceId={workspaceId}
                        admin={admin}
                        domains={workspaceDomains.data?.domains || []}
                        certificates={certificates.data?.certificates || []}
                        available={!!certificates.data && !certificates.error}
                        fitTrigger
                        value={domain.certificate}
                        onChange={(certificate) =>
                          setDomains((rows) =>
                            rows.map((row) =>
                              row.id === domain.id
                                ? { ...row, certificate }
                                : row,
                            ),
                          )
                        }
                      />
                    )}
                  </div>
                ))}
                <button
                  type="button"
                  className="onboarding-add"
                  onClick={addDomain}
                >
                  <Icon name="plus" /> Add domain
                </button>
                <aside className="onboarding-note">
                  <Icon name="globe" />
                  <div>
                    <strong>Point DNS to Startship</strong>
                    <p>
                      Add an A or AAAA record for each hostname pointing to your
                      server’s public IP. For a Let’s Encrypt certificate, make
                      sure ports 80 and 443 are reachable. If your workspace
                      requires domain verification, verify the hostname there
                      first.
                    </p>
                  </div>
                </aside>
              </>
            ) : (
              <p className="onboarding-note">
                You don’t have permission to configure domains in this
                workspace.
              </p>
            ))}
          {step === 2 &&
            (canVariables || canSecrets ? (
              <>
                {variables.map((row, i) => (
                  <div className="onboarding-item" key={row.id}>
                    <div className="onboarding-row onboarding-variable-row">
                      <label>
                        Key{" "}
                        <input
                          value={row.key}
                          placeholder="API_URL"
                          spellCheck={false}
                          onChange={(event) =>
                            setVariables((rows) =>
                              rows.map((v) =>
                                v.id === row.id
                                  ? { ...v, key: event.target.value }
                                  : v,
                              ),
                            )
                          }
                        />
                      </label>
                      <label>
                        Value{" "}
                        <input
                          type="password"
                          autoComplete="off"
                          ref={(input) => {
                            if (input && input.value !== row.value) {
                              input.value = row.value;
                            }
                          }}
                          onChange={(event) =>
                            setVariables((rows) =>
                              rows.map((v) =>
                                v.id === row.id
                                  ? { ...v, value: event.target.value }
                                  : v,
                              ),
                            )
                          }
                        />
                      </label>
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Remove variable ${i + 1}`}
                        onClick={() =>
                          setVariables((rows) =>
                            rows.filter((v) => v.id !== row.id),
                          )
                        }
                      >
                        <Icon name="close" />
                      </button>
                    </div>
                    <ServicePicker
                      label="Scope"
                      value={row.kind}
                      options={[
                        ...(canVariables
                          ? [
                              { value: "runtime", label: "Runtime variable" },
                              { value: "build", label: "Build variable" },
                            ]
                          : []),
                        ...(canSecrets
                          ? [{ value: "secret", label: "Runtime secret" }]
                          : []),
                      ]}
                      onChange={(kind) =>
                        setVariables((rows) =>
                          rows.map((v) =>
                            v.id === row.id ? { ...v, kind } : v,
                          ),
                        )
                      }
                    />
                  </div>
                ))}
                <div className="onboarding-actions">
                  <button type="button" onClick={addVariable}>
                    <Icon name="plus" /> Add variable
                  </button>
                  <button
                    type="button"
                    aria-expanded={bulk}
                    onClick={() => setBulk(!bulk)}
                  >
                    Paste .env
                  </button>
                </div>
                {bulk && (
                  <div className="onboarding-item">
                    <label>
                      Paste variables{" "}
                      <textarea
                        rows={4}
                        spellCheck={false}
                        value={pasted}
                        placeholder="KEY=value"
                        onChange={(event) => setPasted(event.target.value)}
                      />
                    </label>
                    <button type="button" onClick={importVariables}>
                      Import variables
                    </button>
                  </div>
                )}
                <p className="onboarding-hint">
                  Values are hidden in this form. Choose Runtime secret for
                  credentials that should be encrypted at rest.
                </p>
              </>
            ) : (
              <p className="onboarding-note">
                You don’t have permission to configure variables or secrets in
                this workspace.
              </p>
            ))}
          {step === 3 && (
            <>
              <dl className="onboarding-review">
                <dt>Project</dt>
                <dd>{name}</dd>
                <dt>Source</dt>
                <dd>
                  {sourceLabel || "Connected source"}
                  {source && text(source, "branch") && (
                    <> · {text(source, "branch")}</>
                  )}
                </dd>
                <dt>Pipeline</dt>
                <dd>
                  {template.name}
                  {template.id === "auto" && detected.length > 0 && (
                    <> · {detected.map(({ name }) => name).join(", ")}</>
                  )}
                </dd>
                <dt>Domains</dt>
                <dd>
                  {domainRows.length
                    ? domainRows
                        .map(
                          ({ host, https }) =>
                            `${normalizeDomainName(host)}${https ? " (HTTPS)" : ""}`,
                        )
                        .join(", ")
                    : "None"}
                </dd>
                <dt>Environment</dt>
                <dd>
                  {envRows.length
                    ? envRows.map(({ key }) => key.trim()).join(", ")
                    : "No variables"}
                </dd>
              </dl>
              {canDeploy && (
                <label className="onboarding-toggle">
                  <input
                    type="checkbox"
                    role="switch"
                    className="switch"
                    checked={deploy}
                    disabled={busy}
                    onChange={(event) => setDeploy(event.target.checked)}
                  />{" "}
                  Deploy after creating
                </label>
              )}
            </>
          )}
          {error && (
            <p role="alert" className="onboarding-error">
              {error}
            </p>
          )}
        </div>
        <footer className="onboarding-footer">
          <button
            type="button"
            disabled={busy}
            onClick={() =>
              created
                ? onCreated(created, false)
                : step
                  ? move(step - 1)
                  : onClose()
            }
          >
            {created ? "Open project" : step ? "Back" : "Cancel"}
          </button>
          <button className="primary" disabled={busy}>
            {busy
              ? "Setting up project…"
              : created
                ? "Retry setup"
                : step === 3
                  ? "Create project"
                  : "Continue"}
          </button>
        </footer>
      </form>
      {picker && templates.data && (
        <PipelineTemplateModal
          templates={[auto, ...templates.data]}
          current={template.id}
          detected={detected.map(({ template }) => template || "")}
          onSelect={(choice) => {
            setTemplate(choice);
            setRoot(
              detected.find(({ template }) => template === choice.id)
                ?.root_dir || ".",
            );
            setPicker(false);
          }}
          onClose={() => setPicker(false)}
        />
      )}
    </dialog>
  );
}
