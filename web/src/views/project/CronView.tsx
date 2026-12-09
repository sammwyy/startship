import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { Heading } from "../../components/Heading";
import { ProjectIcon } from "../../components/ProjectIcon";
import { Icon } from "../../components/Icon";
import { LogPanel, useCronRunLog } from "../../components/LogPanel";
import { Empty, ErrorMessage, Field, Loading } from "../../components/ui";
import { useProject } from "../../layouts/ProjectLayout";
import { useLiveFeed } from "../../providers/LiveProvider";
import { useSession } from "../../providers/SessionProvider";
import { useUI } from "../../providers/UIProvider";
import { request } from "../../services/api";
import type { CronJob, CronRun, CronSnapshot } from "../../services/types";
import "./CronView.css";

const SCHEDULE_PRESETS = [
  { label: "Every 5 min", value: "*/5 * * * *" },
  { label: "Hourly", value: "0 * * * *" },
  { label: "Daily 03:00", value: "0 3 * * *" },
  { label: "Weekly Sun", value: "0 0 * * 0" },
] as const;

interface JobFormState {
  id?: string;
  name: string;
  schedule: string;
  command: string;
  container_id: string;
  timezone: string;
  timeout_seconds: string;
  enabled: boolean;
}

const emptyForm = (): JobFormState => ({
  name: "",
  schedule: "0 3 * * *",
  command: "",
  container_id: "",
  timezone: "UTC",
  timeout_seconds: "300",
  enabled: true,
});

function formatDuration(ms?: number) {
  if (!ms || ms <= 0) return "-";
  if (ms < 1000) return `${ms}ms`;
  const seconds = ms / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)}s`;
  const mins = Math.floor(seconds / 60);
  const rem = Math.round(seconds % 60);
  return `${mins}m ${rem}s`;
}

function formatRunStatus(status: CronRun["status"]) {
  switch (status) {
    case "running":
      return "Running";
    case "succeeded":
      return "Succeeded";
    case "failed":
      return "Failed";
    case "timed_out":
      return "Timed out";
  }
}

function formatTimestamp(value?: string | null) {
  if (!value) return "-";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString();
}

export function CronView() {
  const { project } = useProject();
  const { can } = useSession();
  const ui = useUI();
  const canEdit = can("project.settings", project);

  const { data, error, status } = useLiveFeed<CronSnapshot>({
    topic: "cron",
    project_id: project.id,
  });

  const [formOpen, setFormOpen] = useState(false);
  const [form, setForm] = useState<JobFormState>(emptyForm);
  const [saving, setSaving] = useState(false);
  const [actionError, setActionError] = useState<unknown>();
  const [busyJobId, setBusyJobId] = useState<string | null>(null);
  const [filterJobId, setFilterJobId] = useState<string>("all");
  const [selectedRunId, setSelectedRunId] = useState<string | undefined>();
  const pendingRunId = useRef<string | undefined>(undefined);

  const jobs = useMemo(() => data?.jobs ?? [], [data?.jobs]);
  const runs = useMemo(() => data?.runs ?? [], [data?.runs]);
  const activeContainers = useMemo(
    () => data?.containers ?? [],
    [data?.containers],
  );
  const canManage = data ? data.can_manage : canEdit;
  const canRun = data ? data.can_run : canEdit;

  const jobsById = useMemo(
    () => new Map(jobs.map((job) => [job.id, job])),
    [jobs],
  );

  const filteredRuns = useMemo(
    () =>
      filterJobId === "all"
        ? runs
        : runs.filter((run) => run.job_id === filterJobId),
    [runs, filterJobId],
  );

  useEffect(() => {
    if (
      pendingRunId.current &&
      runs.some((run) => run.id === pendingRunId.current)
    ) {
      setSelectedRunId(pendingRunId.current);
      pendingRunId.current = undefined;
      return;
    }
    if (selectedRunId && selectedRunId === pendingRunId.current) return;
    if (selectedRunId && runs.some((run) => run.id === selectedRunId)) return;
    if (filteredRuns.length > 0) {
      setSelectedRunId(filteredRuns[0].id);
    } else if (runs.length > 0) {
      setSelectedRunId(runs[0].id);
    } else {
      setSelectedRunId(undefined);
    }
  }, [runs, filteredRuns, selectedRunId]);

  const selectedRun = useMemo(
    () => runs.find((run) => run.id === selectedRunId),
    [runs, selectedRunId],
  );
  const selectedRunJob = selectedRun
    ? jobsById.get(selectedRun.job_id)
    : undefined;

  const runLog = useCronRunLog(project.id, selectedRun?.id);

  const nextScheduledJob = useMemo(() => {
    return jobs
      .filter((job) => job.enabled && job.next_run_at)
      .sort(
        (a, b) =>
          Date.parse(a.next_run_at || "") - Date.parse(b.next_run_at || ""),
      )[0];
  }, [jobs]);

  function openCreateForm() {
    setActionError(undefined);
    setForm(emptyForm());
    setFormOpen(true);
  }

  function openEditForm(job: CronJob) {
    setActionError(undefined);
    setForm({
      id: job.id,
      name: job.name,
      schedule: job.schedule,
      command: job.command,
      container_id: job.container_id || "",
      timezone: job.timezone || "UTC",
      timeout_seconds: String(job.timeout_seconds || 300),
      enabled: job.enabled,
    });
    setFormOpen(true);
  }

  async function submitForm(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    setActionError(undefined);
    const timeout = Number.parseInt(form.timeout_seconds, 10);
    const payload = {
      name: form.name.trim(),
      schedule: form.schedule.trim(),
      command: form.command.trim(),
      container_id: form.container_id,
      timezone: form.timezone.trim() || "UTC",
      timeout_seconds: Number.isFinite(timeout) ? timeout : 300,
      enabled: form.enabled,
    };
    try {
      if (form.id) {
        await request(
          `projects/${project.id}/cron/${form.id}`,
          payload,
          "PATCH",
        );
        ui.notify("Scheduled job updated");
      } else {
        await request(`projects/${project.id}/cron`, payload, "POST");
        ui.notify("Scheduled job created");
      }
      setFormOpen(false);
      setForm(emptyForm());
    } catch (err) {
      setActionError(err);
    } finally {
      setSaving(false);
    }
  }

  async function toggleJob(job: CronJob) {
    setBusyJobId(job.id);
    setActionError(undefined);
    try {
      await request(
        `projects/${project.id}/cron/${job.id}`,
        { enabled: !job.enabled },
        "PATCH",
      );
    } catch (err) {
      setActionError(err);
    } finally {
      setBusyJobId(null);
    }
  }

  async function runNow(job: CronJob) {
    setBusyJobId(job.id);
    setActionError(undefined);
    try {
      const run = await request<CronRun>(
        `projects/${project.id}/cron/${job.id}/run`,
        undefined,
        "POST",
      );
      pendingRunId.current = run.id;
      setSelectedRunId(run.id);
      ui.notify(`Started "${job.name}"`);
    } catch (err) {
      setActionError(err);
    } finally {
      setBusyJobId(null);
    }
  }

  async function deleteJob(job: CronJob) {
    setBusyJobId(job.id);
    setActionError(undefined);
    try {
      await request(
        `projects/${project.id}/cron/${job.id}`,
        undefined,
        "DELETE",
      );
      ui.notify(`Deleted "${job.name}"`);
    } catch (err) {
      setActionError(err);
    } finally {
      setBusyJobId(null);
    }
  }

  return (
    <section className="cron-view">
      <Heading
        kicker="Automation"
        title="Scheduled Jobs"
        project={project.name}
        avatar={<ProjectIcon project={project} className="card-icon" />}
        subtitle="Run one-shot tasks from the active deployed image using this project's network, environment, connections, workspace networks, and volumes."
        actions={
          <button
            type="button"
            className="primary"
            disabled={!canManage}
            onClick={openCreateForm}
          >
            <Icon name="plus" />
            New job
          </button>
        }
      />

      <ErrorMessage error={actionError || error} />

      {!data ? (
        !error && <Loading layout="stats" label="Loading scheduled jobs…" />
      ) : (
        <>
          <div className="cron-kpis panel">
            <div>
              <span>Total jobs</span>
              <strong>{jobs.length}</strong>
            </div>
            <div>
              <span>Enabled</span>
              <strong>{jobs.filter((job) => job.enabled).length}</strong>
            </div>
            <div>
              <span>Recent runs</span>
              <strong>{runs.length}</strong>
            </div>
            <div>
              <span>
                {status === "connected"
                  ? "Next scheduled run · live"
                  : "Next scheduled run · offline"}
              </span>
              <strong>
                {data.paused_by_maintenance
                  ? "Paused"
                  : nextScheduledJob?.next_run_human || "None"}
              </strong>
            </div>
          </div>

          {data.paused_by_maintenance && (
            <div className="cron-notice" role="status">
              Scheduled runs are paused while Production is in maintenance mode.
              They resume automatically when maintenance is turned off; Run now
              still works.
            </div>
          )}

          {!data.has_active_image && (
            <div className="cron-notice" role="status">
              Deploy this project first so scheduled jobs have an active
              container image to run against.
            </div>
          )}

          {formOpen && (
            <section className="panel cron-panel">
              <div className="cron-panel-head">
                <h2>
                  {form.id ? "Edit scheduled job" : "Create scheduled job"}
                </h2>
              </div>
              <form className="cron-form" onSubmit={submitForm}>
                <div className="cron-form-grid">
                  <Field
                    label="Job name"
                    name="name"
                    required
                    placeholder="Nightly cleanup"
                    value={form.name}
                    onChange={(e) => setForm({ ...form, name: e.target.value })}
                  />
                  <Field
                    label="Cron schedule"
                    name="schedule"
                    required
                    placeholder="0 3 * * *"
                    value={form.schedule}
                    onChange={(e) =>
                      setForm({ ...form, schedule: e.target.value })
                    }
                  />
                  <div className="cron-form-full cron-presets">
                    <span>Presets:</span>
                    {SCHEDULE_PRESETS.map((preset) => (
                      <button
                        key={preset.value}
                        type="button"
                        className="cron-preset-btn"
                        onClick={() =>
                          setForm({ ...form, schedule: preset.value })
                        }
                      >
                        {preset.label} ({preset.value})
                      </button>
                    ))}
                  </div>
                  <div className="cron-form-full">
                    <Field
                      label="Command"
                      name="command"
                      required
                      placeholder="node scripts/cleanup.js"
                      value={form.command}
                      onChange={(e) =>
                        setForm({ ...form, command: e.target.value })
                      }
                    />
                  </div>
                  <Field
                    label="Timezone"
                    name="timezone"
                    placeholder="UTC"
                    value={form.timezone}
                    onChange={(e) =>
                      setForm({ ...form, timezone: e.target.value })
                    }
                  />
                  <Field
                    label="Timeout (seconds)"
                    name="timeout_seconds"
                    type="number"
                    min={5}
                    max={86400}
                    value={form.timeout_seconds}
                    onChange={(e) =>
                      setForm({ ...form, timeout_seconds: e.target.value })
                    }
                  />
                  {activeContainers.length > 1 && (
                    <label className="cron-form-full">
                      Target container image
                      <select
                        name="container_id"
                        value={form.container_id}
                        onChange={(e) =>
                          setForm({ ...form, container_id: e.target.value })
                        }
                      >
                        <option value="">Default active container</option>
                        {activeContainers.map((container) => (
                          <option key={container.id} value={container.id}>
                            {container.name} ({container.image})
                          </option>
                        ))}
                      </select>
                    </label>
                  )}
                  <label className="inline-check cron-form-full">
                    <input
                      type="checkbox"
                      checked={form.enabled}
                      onChange={(e) =>
                        setForm({ ...form, enabled: e.target.checked })
                      }
                    />
                    Enable schedule immediately
                  </label>
                </div>
                <div className="cron-form-actions">
                  <button
                    type="button"
                    onClick={() => {
                      setFormOpen(false);
                      setForm(emptyForm());
                    }}
                  >
                    Cancel
                  </button>
                  <button type="submit" className="primary" disabled={saving}>
                    {saving
                      ? "Saving…"
                      : form.id
                        ? "Save changes"
                        : "Create job"}
                  </button>
                </div>
              </form>
            </section>
          )}

          <section className="panel cron-panel">
            <div className="cron-panel-head">
              <h2>Jobs</h2>
            </div>
            {jobs.length === 0 ? (
              <Empty title="No scheduled jobs yet">
                <p>
                  Create a cron task to run recurring scripts inside one-shot
                  containers built from your active deployment.
                </p>
              </Empty>
            ) : (
              <div className="cron-jobs-list">
                {jobs.map((job) => {
                  const busy = busyJobId === job.id;
                  return (
                    <article
                      key={job.id}
                      className={`cron-job-card${job.enabled ? "" : " disabled"}`}
                    >
                      <div className="cron-job-top">
                        <div className="cron-job-title">
                          <div className="cron-job-name-row">
                            <strong>{job.name}</strong>
                            <code className="cron-job-code">
                              {job.schedule}
                            </code>
                            {job.running && (
                              <span className="cron-status-pill running">
                                Running
                              </span>
                            )}
                            {!job.running && job.last_run && (
                              <span
                                className={`cron-status-pill ${job.last_run.status}`}
                              >
                                Last: {formatRunStatus(job.last_run.status)}
                                {job.last_run.exit_code != null
                                  ? ` (exit ${job.last_run.exit_code})`
                                  : ""}
                              </span>
                            )}
                          </div>
                          <div className="cron-job-meta">
                            <span>
                              {job.schedule_description || job.schedule} (
                              {job.timezone})
                            </span>
                            <span>
                              Next run:{" "}
                              {!job.enabled
                                ? "Paused"
                                : data.paused_by_maintenance
                                  ? "Paused for maintenance"
                                  : job.next_run_human || "Calculating"}
                            </span>
                            <span>Timeout: {job.timeout_seconds}s</span>
                          </div>
                          <div>
                            <code className="cron-job-code">{job.command}</code>
                          </div>
                        </div>

                        <div className="cron-job-actions">
                          <button
                            type="button"
                            className="primary"
                            disabled={
                              !canRun ||
                              busy ||
                              job.running ||
                              !data.has_active_image
                            }
                            onClick={() => runNow(job)}
                          >
                            <Icon name="play" />
                            Run now
                          </button>
                          <button
                            type="button"
                            role="switch"
                            aria-label={`Toggle ${job.name}`}
                            aria-checked={job.enabled}
                            disabled={!canManage || busy}
                            onClick={() => toggleJob(job)}
                          >
                            {job.enabled ? "Enabled" : "Disabled"}
                          </button>
                          <button
                            type="button"
                            disabled={!canManage || busy}
                            onClick={() => openEditForm(job)}
                          >
                            Edit
                          </button>
                          <button
                            type="button"
                            className="icon-button"
                            aria-label={`Delete ${job.name}`}
                            disabled={!canManage || busy}
                            onClick={() => deleteJob(job)}
                          >
                            <Icon name="trash" />
                          </button>
                        </div>
                      </div>
                    </article>
                  );
                })}
              </div>
            )}
          </section>

          <section className="panel cron-panel">
            <div className="cron-panel-head">
              <h2>Run history</h2>
              {jobs.length > 0 && (
                <select
                  className="cron-filter-select"
                  aria-label="Filter runs by job"
                  value={filterJobId}
                  onChange={(e) => setFilterJobId(e.target.value)}
                >
                  <option value="all">All jobs</option>
                  {jobs.map((job) => (
                    <option key={job.id} value={job.id}>
                      {job.name}
                    </option>
                  ))}
                </select>
              )}
            </div>

            {filteredRuns.length === 0 ? (
              <Empty title="No runs yet">
                <p>
                  Trigger a job with Run now or wait for its next scheduled run
                  to inspect exit codes, duration, and live output.
                </p>
              </Empty>
            ) : (
              <div className="cron-runs-table" role="list">
                {filteredRuns.map((run) => {
                  const job = jobsById.get(run.job_id);
                  const active = selectedRun?.id === run.id;
                  return (
                    <button
                      key={run.id}
                      type="button"
                      className="cron-run-row"
                      aria-current={active ? "true" : undefined}
                      onClick={() => setSelectedRunId(run.id)}
                    >
                      <div className="cron-run-primary">
                        <strong>{job?.name || run.job_id}</strong>
                        <span>{run.command || job?.command || "-"}</span>
                      </div>
                      <span className={`cron-status-pill ${run.status}`}>
                        {formatRunStatus(run.status)}
                      </span>
                      <span className="cron-run-cell">{run.trigger}</span>
                      <span className="cron-run-cell">
                        {run.exit_code != null ? `exit ${run.exit_code}` : "-"}
                      </span>
                      <span className="cron-run-cell">
                        {formatDuration(run.duration_ms)} ·{" "}
                        {formatTimestamp(run.started_at)}
                      </span>
                    </button>
                  );
                })}
              </div>
            )}
          </section>

          {selectedRun && (
            <LogPanel
              log={runLog.data?.log}
              status={selectedRun.status}
              title={`${selectedRunJob?.name || selectedRun.job_id} · ${selectedRun.trigger} run`}
              emptyMessage={
                selectedRun.status === "running"
                  ? "Waiting for task output…"
                  : "No stdout/stderr output was captured for this run."
              }
              error={runLog.error}
              loading={runLog.isFetching && !runLog.data}
            />
          )}
        </>
      )}
    </section>
  );
}
