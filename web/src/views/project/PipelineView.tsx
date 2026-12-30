import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import { useProject } from "../../layouts/ProjectLayout";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import { queries } from "../../services/queries";
import type {
  DetectedPipeline,
  Pipeline,
  PipelineTemplate,
  ProjectStrategy,
} from "../../services/types";
import { ProjectHeading } from "../../components/ProjectHeading";
import { AsyncForm, ErrorMessage, Field, Loading } from "../../components/ui";
import { Icon } from "../../components/Icon";
import { TemplateIcon } from "../../components/TemplateIcon";
import { PipelineTemplateModal } from "../../components/PipelineTemplateModal";
import { ServicePicker } from "../../components/ServiceUI";
import { DeploymentHooksEditor } from "./DeploymentLifecycle";

const emptyPipeline = (): Pipeline => ({
  build: { image: "alpine:3.23" },
  test: { expect_exit_code: 0 },
  deploy: { port: 0 },
});
const autoTemplate: PipelineTemplate = {
  id: "auto",
  name: "Auto-detect",
  description:
    "Detect the right pipeline for each container, on every deployment.",
  icon: "auto",
  category: "Automatic",
  pipeline: emptyPipeline(),
};
const lines = (value: string) => value.split("\n");
const tabs = ["build", "test", "deploy", "health"] as const;
const tabNames = ["Build", "Test", "Deploy", "Health check"];
const engines = [
  {
    id: "docker",
    name: "Dockerfile",
    icon: "docker",
    hint: "Dockerfile or commands.",
  },
  {
    id: "nixpacks",
    name: "Nixpacks",
    icon: "nixos",
    hint: "Nix app detection.",
  },
  {
    id: "buildpacks",
    name: "Buildpacks",
    icon: "box",
    hint: "Paketo app detection.",
  },
] as const;
type ValidatableField =
  HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement;
function stageValues(p: Pipeline, tab: (typeof tabs)[number], auto: boolean) {
  const { build, test, deploy } = clean(p);
  switch (tab) {
    case "build":
      return [
        build.engine || "docker",
        ...(!auto && (!build.engine || build.engine === "docker")
          ? [build.image || "", build.dockerfile || "", build.commands || []]
          : []),
      ];
    case "test":
      return [
        test.image || "",
        test.commands || [],
        test.expect_exit_code || 0,
        test.expect_output || "",
      ];
    case "deploy":
      return auto
        ? [deploy.port || 0]
        : [
            deploy.image || "",
            deploy.artifact || "",
            !!deploy.static,
            deploy.command || "",
            deploy.port || 0,
          ];
    case "health":
      return [
        !!deploy.health_disabled,
        deploy.health_path || "",
        deploy.expect_status || 0,
        deploy.health_timeout || 0,
      ];
  }
}
const clean = (p: Pipeline): Pipeline => ({
  ...p,
  build: { ...p.build, commands: p.build.commands?.filter((s) => s.trim()) },
  test: {
    ...p.test,
    commands: p.test.commands?.filter((s) => s.trim()),
    expect_output: p.test.expect_output || "",
  },
  deploy: p.deploy.static
    ? {
        static: true,
        artifact: p.deploy.artifact,
        image: "",
        command: "",
        port: 0,
        health_path: "",
        expect_status: 0,
      }
    : p.deploy,
});

export function PipelineView() {
  const { project, strategy } = useProject();
  const { data, error, isPending } = useQuery({
    ...queries.pipelineTemplates(),
    enabled: strategy?.kind !== "compose",
  });
  return (
    <>
      <ProjectHeading title="Pipeline" />
      <div className="settings-stack">
        {strategy && (
          <StrategyEditor
            key={`${project.id}:${strategy.version}`}
            strategy={strategy}
          />
        )}
        {strategy?.kind === "compose" ? null : isPending ? (
          <Loading layout="cards" label="Loading pipeline templates…" />
        ) : error ? (
          <ErrorMessage error={error} />
        ) : (
          <PipelineEditor key={project.id} templates={data!} />
        )}
        <DeploymentHooksEditor />
      </div>
    </>
  );
}

function StrategyEditor({ strategy }: { strategy: ProjectStrategy }) {
  const { project, environment, refresh } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const { data: version } = useQuery(queries.version());
  const composeUnavailable = version?.compose?.available === false;
  const [kind, setKind] = useState(strategy.kind);
  const [validating, setValidating] = useState(false);
  const [diagnostic, setDiagnostic] = useState<unknown>();
  const [graph, setGraph] = useState<{
    services: string[];
    networks: string[];
    volumes: string[];
  }>();
  const path = `projects/${project.id}/strategy`;
  const textValue = (form: FormData, name: string) =>
    String(form.get(name) || "").trim();
  const config = (form: FormData): ProjectStrategy["config"] => ({
    directory: textValue(form, "directory"),
    file: textValue(form, "file"),
    profiles: textValue(form, "profiles")
      .split(",")
      .map((part) => part.trim())
      .filter(Boolean),
    ingress_service: textValue(form, "ingress_service"),
    ingress_port: Number(textValue(form, "ingress_port")),
  });
  return (
    <AsyncForm
      className="panel panel-pad project-form"
      fieldsClassName={
        kind === "standard" ? "form-fields-inline-actions" : "settings-stack"
      }
      disabled={!can("project.settings", project)}
      onSubmit={async (form) => {
        await request(
          path,
          { version: strategy.version, kind, config: config(form) },
          "PUT",
        );
        await refresh();
        ui.notify("Deployment strategy saved");
      }}
    >
      <h2>Deployment strategy</h2>
      <ServicePicker
        label="Strategy"
        value={kind}
        onChange={(value) => {
          setKind(value as ProjectStrategy["kind"]);
          setGraph(undefined);
          setDiagnostic(undefined);
        }}
        options={[
          { value: "standard", label: "Standard pipeline" },
          { value: "compose", label: "Docker Compose" },
        ]}
      />
      {kind === "compose" && (
        <>
          {composeUnavailable && (
            <p className="note">
              Docker Compose is unavailable. Install the Docker Compose CLI
              plugin on the deployment host.
            </p>
          )}
          <p className="small muted">
            Compose runs the enabled services together. Named volumes are
            preserved across in-place deployments and rollbacks. Publish HTTP
            via a Startship domain, not Compose host ports.
          </p>
          <Field
            name="directory"
            label="Project directory"
            defaultValue={strategy.config.directory}
            placeholder="Repository root"
          />
          <Field
            name="file"
            label="Compose file"
            defaultValue={strategy.config.file}
            placeholder="Detect compose.yaml or docker-compose.yml"
          />
          <Field
            name="profiles"
            label="Profiles (comma-separated)"
            defaultValue={strategy.config.profiles?.join(", ")}
          />
          <Field
            name="ingress_service"
            label="Ingress service"
            defaultValue={strategy.config.ingress_service}
            placeholder="Optional service name"
          />
          <Field
            name="ingress_port"
            label="Ingress container port"
            type="number"
            min="1"
            max="65535"
            defaultValue={strategy.config.ingress_port}
          />
          <ErrorMessage error={diagnostic} />
          {graph && (
            <div aria-live="polite">
              <strong>Compose configuration is valid</strong>
              <p>Services: {graph.services.join(", ") || "None"}</p>
              <p>Networks: {graph.networks.join(", ") || "None"}</p>
              <p>Volumes: {graph.volumes.join(", ") || "None"}</p>
            </div>
          )}
        </>
      )}
      <div className="deployment-actions">
        <button className="primary">Save strategy</button>
        {kind === "compose" && (
          <button
            type="button"
            disabled={
              validating ||
              composeUnavailable ||
              environment?.kind === "preview"
            }
            onClick={async (event) => {
              const form = event.currentTarget.form;
              if (!form) return;
              setValidating(true);
              setDiagnostic(undefined);
              setGraph(undefined);
              try {
                setGraph(
                  await request(`${path}/compose/validate`, {
                    config: config(new FormData(form)),
                    environment_id: environment?.id,
                  }),
                );
              } catch (err) {
                setDiagnostic(err);
              } finally {
                setValidating(false);
              }
            }}
          >
            {validating ? "Validating…" : "Validate Compose"}
          </button>
        )}
      </div>
    </AsyncForm>
  );
}
function PipelineEditor({ templates }: { templates: PipelineTemplate[] }) {
  const { data: version } = useQuery({
    ...queries.version(),
    staleTime: Infinity,
  });
  const unavailable = version?.unavailable_engines || {};
  const [params, setParams] = useSearchParams();
  const tab = tabs.find((value) => value === params.get("tab")) || "build";
  const [invalidField, setInvalidField] = useState<ValidatableField>();
  useEffect(() => {
    if (
      !invalidField ||
      invalidField.closest<HTMLElement>('[role="tabpanel"]')?.hidden
    )
      return;
    invalidField.focus();
    invalidField.reportValidity();
    setInvalidField(undefined);
  }, [invalidField, tab]);
  function selectTab(value: string) {
    setParams(
      (previous) => {
        previous.set("tab", value);
        return previous;
      },
      { replace: true },
    );
  }
  const { project, refresh } = useProject(),
    { can } = useSession(),
    ui = useUI();
  const editable = can("project.settings", project);
  const [strategy, setStrategy] = useState(project.build_type || "auto");
  const [pipeline, setPipeline] = useState<Pipeline>(() => {
    const base = structuredClone(
      project.pipeline ||
        templates.find((t) => t.id === project.build_type)?.pipeline ||
        emptyPipeline(),
    );
    if (!project.pipeline) {
      if (project.test_command) base.test.commands = [project.test_command];
      base.deploy.port =
        project.port ||
        (project.build_type === "auto" || !project.build_type
          ? 0
          : base.deploy.port);
    }
    return base;
  });
  const [modal, setModal] = useState(false),
    [detected, setDetected] = useState<DetectedPipeline[]>([]),
    [detecting, setDetecting] = useState(false),
    [hasDetected, setHasDetected] = useState(false),
    [detectError, setDetectError] = useState<unknown>();
  const auto = strategy === "auto",
    engine = pipeline.build.engine || "docker",
    staticServing = !auto && !!pipeline.deploy.static,
    current =
      strategy === "auto"
        ? autoTemplate
        : templates.find((t) => t.id === strategy);
  const detectedPort = detected.find((d) => auto || d.template === strategy)
    ?.pipeline?.deploy.port;
  const portHint = detectedPort || current?.pipeline.deploy.port;
  const defaults =
    detected.find(
      (d) =>
        d.template === strategy && d.root_dir === (project.root_dir || "."),
    )?.pipeline ||
    detected.find((d) => d.template === strategy)?.pipeline ||
    current?.pipeline ||
    emptyPipeline();
  function stage<K extends keyof Pipeline>(
    key: K,
    patch: Partial<Pipeline[K]>,
  ) {
    setPipeline((p) => ({ ...p, [key]: { ...p[key], ...patch } }));
  }
  function apply(template: PipelineTemplate, resolved?: Pipeline) {
    const match =
      detected.find(
        (d) =>
          d.template === template.id &&
          d.root_dir === (project.root_dir || "."),
      ) || detected.find((d) => d.template === template.id);
    setStrategy(template.id);
    setPipeline(
      structuredClone(resolved || match?.pipeline || template.pipeline),
    );
    setModal(false);
  }
  async function detect() {
    setDetecting(true);
    setDetectError(undefined);
    try {
      setDetected(
        await request<DetectedPipeline[]>(
          "detect",
          { project_id: project.id },
          "POST",
        ),
      );
      setHasDetected(true);
    } catch (e) {
      setDetectError(e);
    } finally {
      setDetecting(false);
    }
  }
  return (
    <div
      className="pipeline-page"
      onInvalidCapture={(event) => {
        const field = event.target as ValidatableField;
        const panel = field.closest<HTMLElement>('[role="tabpanel"]');
        const value = panel?.id.replace("pipeline-panel-", "");
        if (!value || !panel?.hidden) return;
        event.preventDefault();
        const firstInvalid = Array.from(field.form?.elements || []).find(
          (control) =>
            (control instanceof HTMLInputElement ||
              control instanceof HTMLTextAreaElement ||
              control instanceof HTMLSelectElement) &&
            control.willValidate &&
            !control.validity.valid,
        );
        if (firstInvalid !== field) return;
        setInvalidField(field);
        selectTab(value);
      }}
    >
      {!editable && (
        <p className="note locked-note">
          You can view this section, but your roles do not let you change it.
        </p>
      )}
      <AsyncForm
        fieldsClassName="settings-stack"
        onSubmit={async () => {
          if (!editable) return;
          await request(
            `projects/${project.id}`,
            { build_type: strategy, pipeline: clean(pipeline) },
            "PATCH",
          );
          await refresh();
          ui.notify("Pipeline saved; changes apply on next deployment");
        }}
      >
        <section className="panel panel-pad pipeline-strategy">
          <fieldset disabled={!editable} className="pipeline-strategy-controls">
            <div className="section-head">
              <h2>Strategy</h2>
              <div className="pipeline-buttons">
                <button type="button" onClick={() => setModal(true)}>
                  Change template
                </button>
                <button type="button" disabled={detecting} onClick={detect}>
                  <Icon name="bolt" />
                  {detecting ? "Detecting…" : "Detect"}
                </button>
              </div>
            </div>
            <div className="pipeline-current">
              <TemplateIcon slug={current?.icon || "custom"} />
              <div>
                <strong>{current?.name || strategy}</strong>
                <p className="small muted">{current?.description}</p>
              </div>
              {auto && (
                <span className="pipeline-recommended">Recommended</span>
              )}
            </div>
            <ErrorMessage error={detectError} />
            {hasDetected && !detected.length && (
              <p className="small muted">
                No supported templates detected in this repository.
              </p>
            )}
            {!!detected.length && (
              <div className="pipeline-detections" aria-live="polite">
                <span className="small muted">Detected in your repository</span>
                {detected.map((d) => {
                  const t = templates.find((t) => t.id === d.template);
                  const { build, deploy } = d.pipeline;
                  const node = (deploy.image || build.image)?.startsWith(
                    "node:",
                  );
                  const runtime = deploy.static
                    ? `Static files · ${deploy.artifact || "."}`
                    : `${node ? "Node server" : "Container"}${deploy.port ? ` · Port ${deploy.port}` : ""}`;
                  return (
                    <div key={d.root_dir}>
                      <TemplateIcon slug={t?.icon || "custom"} />
                      <span>
                        <strong>{t?.name || d.template}</strong>
                        <span className="small muted">{runtime}</span>
                        <code>
                          {!d.root_dir || d.root_dir === "."
                            ? "Repository root"
                            : d.root_dir}
                        </code>
                      </span>
                      {d.check_static_output ? (
                        <span className="small muted">
                          Auto-detect checks for static output after build
                        </span>
                      ) : project.build_type === d.template ? (
                        <div className="pipeline-in-use small muted">
                          <Icon name="check" />
                          In use
                        </div>
                      ) : (
                        <button
                          type="button"
                          onClick={() => t && apply(t, d.pipeline)}
                        >
                          Apply {t?.name || d.template}
                        </button>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </fieldset>
        </section>
        <div className="panel pipeline-editor-tabs">
          <div className="panel-tab-header">
            <div
              role="tablist"
              aria-label="Pipeline stages"
              className="settings-navigation pipeline-tabs"
            >
              {tabs.map((value, index) => {
                const configured =
                  JSON.stringify(stageValues(pipeline, value, auto)) !==
                  JSON.stringify(stageValues(defaults, value, auto));
                return (
                  <button
                    key={value}
                    type="button"
                    role="tab"
                    id={`pipeline-tab-${value}`}
                    aria-controls={`pipeline-panel-${value}`}
                    aria-selected={tab === value}
                    tabIndex={tab === value ? 0 : -1}
                    onClick={() => selectTab(value)}
                    onKeyDown={(event) => {
                      let next = index;
                      if (event.key === "ArrowRight")
                        next = (index + 1) % tabs.length;
                      else if (event.key === "ArrowLeft")
                        next = (index + tabs.length - 1) % tabs.length;
                      else if (event.key === "Home") next = 0;
                      else if (event.key === "End") next = tabs.length - 1;
                      else return;
                      event.preventDefault();
                      selectTab(tabs[next]);
                      document
                        .getElementById(`pipeline-tab-${tabs[next]}`)
                        ?.focus();
                    }}
                  >
                    <span>{index + 1}</span> {tabNames[index]}{" "}
                    {configured && (
                      <span
                        className="pipeline-tab-modified"
                        aria-label="Differs from template defaults"
                        title="Differs from template defaults"
                      >
                        Modified
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>
          <section
            hidden={tab !== "build"}
            role="tabpanel"
            id="pipeline-panel-build"
            aria-labelledby="pipeline-tab-build"
            className="pipeline-stage"
          >
            <fieldset disabled={!editable} className="pipeline-stage-body">
              <fieldset className="pipeline-engine-picker">
                <legend>Engine</legend>
                <div className="pipeline-engine-options">
                  {engines.map((option) => (
                    <label className="pipeline-engine-option" key={option.id}>
                      <input
                        type="radio"
                        name="build-engine"
                        value={option.id}
                        checked={engine === option.id}
                        disabled={!!unavailable[option.id]}
                        aria-labelledby={`engine-name-${option.id}`}
                        aria-describedby={`engine-hint-${option.id}`}
                        onChange={() => stage("build", { engine: option.id })}
                      />
                      <span
                        className="pipeline-engine-name"
                        id={`engine-name-${option.id}`}
                      >
                        <TemplateIcon slug={option.icon} />
                        {option.name}
                      </span>
                      <span
                        className={`small ${unavailable[option.id] ? "danger" : "muted"}`}
                        id={`engine-hint-${option.id}`}
                      >
                        {unavailable[option.id] || option.hint}
                      </span>
                    </label>
                  ))}
                </div>
              </fieldset>
              {engine !== "docker" ? null : auto ? (
                <DetectedNote />
              ) : (
                <>
                  <Field
                    label="Build image"
                    placeholder="node:22-alpine"
                    value={pipeline.build.image || ""}
                    onChange={(e) => stage("build", { image: e.target.value })}
                  />
                  {strategy === "dockerfile" || pipeline.build.dockerfile ? (
                    <Field
                      label="Dockerfile path"
                      value={pipeline.build.dockerfile || ""}
                      required
                      onChange={(e) =>
                        stage("build", { dockerfile: e.target.value })
                      }
                    />
                  ) : (
                    <Field label="Working directory" value="/app" readOnly />
                  )}
                  {!pipeline.build.dockerfile && strategy !== "dockerfile" && (
                    <label>
                      Build commands
                      <textarea
                        rows={9}
                        placeholder="One command per line"
                        value={pipeline.build.commands?.join("\n") || ""}
                        onChange={(e) =>
                          stage("build", { commands: lines(e.target.value) })
                        }
                      />
                    </label>
                  )}
                  <p className="small muted pipeline-build-hint">
                    Runs in /app with your repository copied in.
                  </p>
                </>
              )}
            </fieldset>
          </section>
          <section
            hidden={tab !== "test"}
            role="tabpanel"
            id="pipeline-panel-test"
            aria-labelledby="pipeline-tab-test"
            className="pipeline-stage"
          >
            <fieldset disabled={!editable} className="pipeline-stage-body">
              {engine !== "docker" ? (
                <p className="small muted">
                  Tests run in the built container by default. A separate test
                  image receives the application files.
                </p>
              ) : null}
              {engine === "docker" && pipeline.build.dockerfile && !auto ? (
                <p className="small muted">
                  Tests run in the Dockerfile’s final image.
                </p>
              ) : (
                <Field
                  label="Test image"
                  placeholder="Same as build"
                  value={pipeline.test.image || ""}
                  onChange={(e) => stage("test", { image: e.target.value })}
                />
              )}
              <label>
                Test commands
                <textarea
                  rows={3}
                  placeholder="Optional"
                  value={pipeline.test.commands?.join("\n") || ""}
                  onChange={(e) =>
                    stage("test", { commands: lines(e.target.value) })
                  }
                />
              </label>
              <div className="split">
                <Field
                  label="Exit code"
                  type="number"
                  required
                  value={pipeline.test.expect_exit_code}
                  onChange={(e) =>
                    stage("test", { expect_exit_code: Number(e.target.value) })
                  }
                />
                <Field
                  label="Output contains"
                  placeholder="Optional"
                  value={pipeline.test.expect_output || ""}
                  onChange={(e) =>
                    stage("test", { expect_output: e.target.value })
                  }
                />
              </div>
            </fieldset>
          </section>
          <section
            hidden={tab !== "deploy"}
            role="tabpanel"
            id="pipeline-panel-deploy"
            aria-labelledby="pipeline-tab-deploy"
            className="pipeline-stage"
          >
            <fieldset disabled={!editable} className="pipeline-stage-body">
              {auto ? (
                <DetectedNote />
              ) : engine === "docker" && pipeline.build.dockerfile ? (
                <p className="small muted">
                  Runtime image and start command come from your Dockerfile.
                </p>
              ) : (
                <>
                  <div className="split">
                    <Field
                      label="Runtime image"
                      disabled={staticServing}
                      placeholder="Same as build"
                      value={pipeline.deploy.image || ""}
                      onChange={(e) =>
                        stage("deploy", { image: e.target.value })
                      }
                    />
                    <Field
                      label="Artifact path"
                      placeholder="."
                      value={pipeline.deploy.artifact || ""}
                      onChange={(e) =>
                        stage("deploy", { artifact: e.target.value })
                      }
                    />
                  </div>
                  <label className="inline-check">
                    <input
                      type="checkbox"
                      checked={!!pipeline.deploy.static}
                      onChange={(e) =>
                        stage("deploy", { static: e.target.checked })
                      }
                    />
                    Serve artifact as static files
                  </label>
                  {staticServing && (
                    <p className="small muted">Served directly by Startship</p>
                  )}
                  <Field
                    label="Start command"
                    placeholder="npm start"
                    disabled={pipeline.deploy.static}
                    value={pipeline.deploy.command || ""}
                    onChange={(e) =>
                      stage("deploy", { command: e.target.value })
                    }
                  />
                </>
              )}
              <div className="pipeline-health-grid">
                <Field
                  label={auto ? "Port override" : "HTTP port"}
                  disabled={staticServing}
                  type="number"
                  min={0}
                  max={65535}
                  placeholder={portHint ? String(portHint) : "Auto"}
                  value={pipeline.deploy.port || ""}
                  onChange={(e) =>
                    stage("deploy", { port: Number(e.target.value) })
                  }
                />
              </div>
            </fieldset>
          </section>
          <section
            hidden={tab !== "health"}
            role="tabpanel"
            id="pipeline-panel-health"
            aria-labelledby="pipeline-tab-health"
            className="pipeline-stage"
          >
            <fieldset disabled={!editable} className="pipeline-stage-body">
              <p className="small muted">
                {staticServing
                  ? "Static files are served directly by Startship; container health checks do not apply."
                  : pipeline.deploy.health_disabled
                    ? "Deployment readiness checks are disabled."
                    : pipeline.deploy.health_path
                      ? `HTTP GET ${pipeline.deploy.health_path} — expect ${pipeline.deploy.expect_status || "200 or an HTTPS redirect"}`
                      : `TCP connection on port ${pipeline.deploy.port || portHint || "auto-detected at deployment"}`}
              </p>
              <label className="inline-check">
                <input
                  type="checkbox"
                  disabled={staticServing}
                  checked={!pipeline.deploy.health_disabled}
                  onChange={(e) =>
                    stage("deploy", { health_disabled: !e.target.checked })
                  }
                />
                Check readiness on deployment and wake
              </label>
              <div className="split">
                <Field
                  label="Health check path"
                  disabled={staticServing || pipeline.deploy.health_disabled}
                  placeholder="TCP check"
                  value={pipeline.deploy.health_path || ""}
                  onChange={(e) =>
                    stage("deploy", { health_path: e.target.value })
                  }
                />
                <Field
                  label="HTTP status"
                  disabled={staticServing || pipeline.deploy.health_disabled}
                  type="number"
                  min={100}
                  max={599}
                  placeholder="200"
                  value={pipeline.deploy.expect_status || ""}
                  onChange={(e) =>
                    stage("deploy", {
                      expect_status: Number(e.target.value) || undefined,
                    })
                  }
                />
              </div>
              <Field
                label="Readiness timeout (seconds)"
                type="number"
                min={0}
                max={600}
                disabled={staticServing || pipeline.deploy.health_disabled}
                placeholder="60 (default)"
                value={pipeline.deploy.health_timeout || ""}
                onChange={(e) =>
                  stage("deploy", { health_timeout: Number(e.target.value) })
                }
              />
            </fieldset>
          </section>
        </div>
        <div className="configuration-actions">
          <span>
            One pipeline for every container. Applies on the next deployment.
          </span>
          <button className="primary" disabled={!editable}>
            Save pipeline
          </button>
        </div>
      </AsyncForm>
      {modal && (
        <PipelineTemplateModal
          templates={[autoTemplate, ...templates]}
          current={strategy}
          detected={detected.map((d) => d.template)}
          onSelect={apply}
          onClose={() => setModal(false)}
        />
      )}
    </div>
  );
}
function DetectedNote() {
  return (
    <div className="pipeline-auto-note">
      <Icon name="bolt" />
      <div>
        <strong>Detected per container on each deployment</strong>
        <p className="small muted">
          Startship picks the image and commands from your source.
        </p>
      </div>
    </div>
  );
}
