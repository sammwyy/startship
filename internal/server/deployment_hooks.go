package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

func hookScope(job Record) activityScope {
	return activityScope{kind: scopeProject, id: job.ProjectID}
}

func (a *Server) hookChanged(job Record) {
	a.live.publish(liveEvent{changeKey: "deployment_hooks:" + job.EnvironmentTarget, record: job})
}

func (a *Server) runBlockingHooks(ctx context.Context, job Record, intent store.Deployment, outputs []store.ArtifactOutput) error {
	for _, phase := range []string{"pre_deploy", "release"} {
		if err := a.runHookPhase(ctx, job, intent, outputs, phase); err != nil {
			return err
		}
	}
	return a.store.Tx(func(tx *store.Tx) error {
		return deployment.TransitionIntent(tx, job.ID, []string{"building", "testing", "pre_deploy", "release"}, "starting", "")
	})
}

func (a *Server) runPostHooks(ctx context.Context, job Record, intent store.Deployment, outputs []store.ArtifactOutput, out io.Writer) {
	if err := a.runHookPhase(ctx, job, intent, outputs, "post_deploy"); err != nil {
		fmt.Fprintln(out, "Post-deploy hook failed or needs review. This release remains active. Check hook runs; storage was not rolled back.")
		if job.PreviewID == "" && job.EnvironmentID == "" {
			if p, err := a.store.Get(job.ProjectID); err == nil {
				go a.dispatchNotification(p, deployFailed, time.Now().UTC())
			}
		}
	}
}

func (a *Server) runHookPhase(ctx context.Context, job Record, intent store.Deployment, outputs []store.ArtifactOutput, phase string) error {
	var runs []store.HookRun
	scope := hookScope(job)
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(job.ProjectID, intent.EnvironmentID)
		if err != nil {
			return err
		}
		scope.workspace = env.WorkspaceID
		runs, err = tx.HookRuns(job.ID, true)
		if err != nil || phase == "post_deploy" || !slices.ContainsFunc(runs, func(run store.HookRun) bool { return run.Spec.Phase == phase }) {
			return err
		}
		return deployment.TransitionIntent(tx, job.ID, []string{"building", "testing", "pre_deploy"}, phase, "")
	})
	if err != nil {
		return err
	}
	return (deployment.HookPhase{
		Start: func(run store.HookRun) error {
			err := a.store.Tx(func(tx *store.Tx) error {
				if err := tx.StartHookRun(run.ID); err != nil {
					return err
				}
				return writeAudit(tx, sessionIdentity{}, "", "deployment_hook.started", run.ID, "system", scope,
					map[string]any{"deployment_id": job.ID, "phase": phase, "attempt": run.Attempt})
			})
			if err == nil {
				a.hookChanged(job)
			}
			return err
		},
		Execute: func(run store.HookRun) deployment.HookResult {
			return a.executeHook(ctx, job, intent, run, outputs)
		},
		Finish: func(run store.HookRun, result deployment.HookResult) error {
			err := a.store.Tx(func(tx *store.Tx) error {
				if err := tx.FinishHookRun(run.ID, result.State, result.Code, result.Logs, result.Exit, result.Fenced); err != nil {
					return err
				}
				if result.State == "unknown" && phase != "post_deploy" {
					if err := deployment.TransitionIntent(tx, job.ID, []string{phase}, "unknown", result.Code); err != nil {
						return err
					}
				}
				if phase == "post_deploy" && result.State != "succeeded" {
					if err := tx.SetDeploymentState(job.ID, []string{"running"}, "running", "post_hook_"+result.State); err != nil {
						return err
					}
				}
				return writeAudit(tx, sessionIdentity{}, "", "deployment_hook."+result.State, run.ID, "system", scope,
					map[string]any{"deployment_id": job.ID, "phase": phase, "attempt": run.Attempt, "error_code": result.Code})
			})
			if err == nil {
				a.hookChanged(job)
				a.publishActivity("", scope)
			}
			return err
		},
	}).Run(phase, runs)
}

func (a *Server) loadDeploymentArtifact(intent store.Deployment) (store.BuildArtifact, error) {
	var artifact store.BuildArtifact
	err := a.store.Tx(func(tx *store.Tx) error {
		if intent.ArtifactID == nil {
			return errArtifactMissing
		}
		var err error
		artifact, err = tx.GetArtifact(intent.ProjectID, *intent.ArtifactID)
		return err
	})
	return artifact, err
}

const hookLogBytes = 64 * 1024

type hookOutput struct {
	buffer    bytes.Buffer
	truncated bool
}

func (o *hookOutput) Write(p []byte) (int, error) {
	remaining := hookLogBytes - o.buffer.Len()
	if len(p) > remaining {
		o.truncated = true
	}
	_, _ = o.buffer.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

func hookContainerName(id string) string { return "startship-hook-" + id }

func removeHookContainer(id string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	name := hookContainerName(id)
	if exec.CommandContext(ctx, "docker", "rm", "-fv", name).Run() == nil {
		return true
	}
	raw, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "name=^/"+name+"$", "-q").Output()
	return err == nil && len(bytes.TrimSpace(raw)) == 0
}

func (a *Server) fenceInterruptedHooks() (map[string]bool, error) {
	rows, err := a.store.DB.Query("SELECT id FROM deployment_hook_runs WHERE state='running' OR state='unknown' AND fenced=0")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	fenced := make(map[string]bool, len(ids))
	for _, id := range ids {
		fenced[id] = removeHookContainer(id)
	}
	return fenced, nil
}

func restoreInterruptedHooks(tx *store.Tx, fenced map[string]bool) error {
	for id, clean := range fenced {
		var deploymentID, state, phase, target, project, workspace string
		err := tx.QueryRow(`SELECT d.id,h.state,json_extract(h.spec,'$.phase'),d.environment_id,d.project_id,e.workspace_id
			FROM deployment_hook_runs h JOIN environment_deployments d ON d.id=h.deployment_id
			JOIN environments e ON e.id=d.environment_id WHERE h.id=?`, id).Scan(&deploymentID, &state, &phase, &target, &project, &workspace)
		if err != nil {
			return err
		}
		if state == "unknown" {
			if _, err := tx.Exec("UPDATE deployment_hook_runs SET fenced=? WHERE id=?", clean, id); err != nil {
				return err
			}
			continue
		}
		if err := tx.FinishHookRun(id, "unknown", "hook_worker_interrupted", "", nil, clean); err != nil {
			return err
		}
		if phase != "post_deploy" {
			if err := deployment.TransitionIntent(tx, deploymentID, []string{phase}, "unknown", "hook_worker_interrupted"); err != nil {
				return err
			}
		} else if err := tx.SetDeploymentState(deploymentID, []string{"running"}, "running", "post_hook_unknown"); err != nil {
			return err
		}
		if err := writeAudit(tx, sessionIdentity{}, "", "deployment_hook.unknown", id, "system",
			activityScope{kind: scopeProject, id: project, workspace: workspace},
			map[string]string{"deployment_id": deploymentID, "environment_id": target, "phase": phase, "error_code": "hook_worker_interrupted"}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Server) executeHook(parent context.Context, job Record, intent store.Deployment, run store.HookRun, outputs []store.ArtifactOutput) (res deployment.HookResult) {
	spec := run.Spec
	image := spec.Image
	if image == "" {
		var candidates []store.ArtifactOutput
		for _, output := range outputs {
			if output.Kind == "container" && (spec.Output == "" || spec.Output == output.LogicalKey) {
				candidates = append(candidates, output)
			}
		}
		if len(candidates) != 1 || candidates[0].ImageID == "" {
			return deployment.HookResult{State: "failed", Code: "hook_image_required"}
		}
		image = candidates[0].ImageID
	}
	hookJob := job
	hookJob.EnvironmentSecrets = map[string]string{}
	hookJob.EnvironmentBindings = nil
	for _, name := range spec.Secrets {
		version := job.EnvironmentSecrets[name]
		if version == "" {
			return deployment.HookResult{State: "failed", Code: "hook_secret_unavailable"}
		}
		hookJob.EnvironmentSecrets[name] = version
	}
	services := map[string]bool{}
	for _, alias := range spec.Connections {
		var found bool
		for _, binding := range job.EnvironmentBindings {
			if binding.Alias == alias {
				found = true
				hookJob.EnvironmentBindings = append(hookJob.EnvironmentBindings, binding)
				services[binding.ServiceID] = true
				break
			}
		}
		if !found {
			return deployment.HookResult{State: "failed", Code: "hook_connection_unavailable"}
		}
	}
	serviceIDs := slices.Sorted(maps.Keys(services))
	if err := a.store.Tx(func(tx *store.Tx) error {
		for _, id := range serviceIDs {
			if _, err := tx.Exec(`INSERT INTO execution_locks VALUES('service',?,?,?,?,?)`, id, intent.ID, intent.Generation,
				time.Now().Unix(), time.Now().Add(30*time.Minute).Unix()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return deployment.HookResult{State: "failed", Code: "hook_service_busy"}
	}
	defer func() {
		if res.State != "unknown" && len(serviceIDs) > 0 {
			_, _ = a.store.DB.Exec("DELETE FROM execution_locks WHERE resource_kind='service' AND operation_id=?", intent.ID)
		}
	}()
	values, joins, err := a.environmentRuntime(hookJob)
	if err != nil {
		return deployment.HookResult{State: "failed", Code: "hook_inputs_unavailable"}
	}
	for name, value := range job.Env {
		if _, exists := values[name]; !exists {
			values[name] = value
		}
	}
	values["STARTSHIP_HOOK_KEY"] = run.LogicalKey
	ctx, cancel := context.WithTimeout(parent, time.Duration(spec.TimeoutSeconds)*time.Second)
	defer cancel()
	if spec.Image != "" && exec.CommandContext(ctx, "docker", "pull", spec.Image).Run() != nil {
		return deployment.HookResult{State: "failed", Code: "hook_image_unavailable"}
	}
	args := []string{"create", "--name", hookContainerName(run.ID), "--label", "startship.hook=" + run.ID,
		"--label", "startship.deployment=" + job.ID, "--pull", "never", "--user", "65534:65534",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--pids-limit", "128",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777", "--memory", fmt.Sprintf("%dm", spec.Limits.MemoryMB),
		"--cpus", strconv.FormatFloat(spec.Limits.CPUs, 'f', -1, 64), "--log-driver", "none", "--network", "none"}
	if len(joins) > 0 {
		args[len(args)-1] = joins[0].Network
	}
	var env strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !environmentInputName.MatchString(name) || strings.ContainsAny(values[name], "\r\n\x00") {
			return deployment.HookResult{State: "failed", Code: "hook_input_format"}
		}
		fmt.Fprintf(&env, "%s=%s\n", name, values[name])
	}
	args = append(args, "--env-file", "/dev/stdin", "--entrypoint", spec.Argv[0], image)
	args = append(args, spec.Argv[1:]...)
	defer func() {
		res.Fenced = removeHookContainer(run.ID)
		if !res.Fenced {
			res.State, res.Code = "unknown", "hook_cleanup_unverified"
		}
	}()
	create := exec.CommandContext(ctx, "docker", args...)
	create.Stdin = strings.NewReader(env.String())
	if err := create.Run(); err != nil {
		return deployment.HookResult{State: "failed", Code: "hook_container_unavailable"}
	}
	for _, join := range joins[min(1, len(joins)):] {
		if exec.CommandContext(ctx, "docker", "network", "connect", join.Network, hookContainerName(run.ID)).Run() != nil {
			return deployment.HookResult{State: "failed", Code: "hook_network_unavailable"}
		}
	}
	var output hookOutput
	cmd := exec.CommandContext(ctx, "docker", "start", "-a", hookContainerName(run.ID))
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	logs := "[Hook output exceeded 64 KiB and was omitted]\n"
	if !output.truncated {
		raw := output.buffer.String()
		secrets := slices.Collect(maps.Values(values))
		slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
		for _, secret := range secrets {
			if secret != "" {
				raw = strings.ReplaceAll(raw, secret, "[REDACTED]")
			}
		}
		logs = strings.ToValidUTF8(raw, "�")
		if len(logs) > hookLogBytes {
			logs = "[Hook output exceeded 64 KiB after redaction and was omitted]\n"
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return deployment.HookResult{State: "timed_out", Code: "hook_timeout", Logs: logs}
	}
	if ctx.Err() != nil {
		return deployment.HookResult{State: "unknown", Code: "hook_cancelled", Logs: logs}
	}
	raw, inspectErr := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", hookContainerName(run.ID)).Output()
	fields := strings.Fields(string(raw))
	if inspectErr != nil || len(fields) != 2 || fields[0] != "exited" {
		if len(fields) == 2 && fields[0] == "created" && err != nil {
			return deployment.HookResult{State: "failed", Code: "hook_start_failed", Logs: logs}
		}
		return deployment.HookResult{State: "unknown", Code: "hook_exit_unverified", Logs: logs}
	}
	exit, parseErr := strconv.Atoi(fields[1])
	if parseErr != nil {
		return deployment.HookResult{State: "unknown", Code: "hook_exit_unverified", Logs: logs}
	}
	if exit != 0 {
		return deployment.HookResult{State: "failed", Code: "hook_exit_nonzero", Exit: &exit, Logs: logs}
	}
	return deployment.HookResult{State: "succeeded", Exit: &exit, Logs: logs}
}
