package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

type hooksConfig struct {
	Version int64            `json:"version"`
	Hooks   []store.HookSpec `json:"hooks"`
}

var hookImageRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9./:_-]*@sha256:[a-f0-9]{64}$`)

func (c *hooksConfig) validate() error {
	if c.Version < 1 || c.Hooks == nil || len(c.Hooks) > 16 {
		return errors.New("provide a version and an array of up to 16 hooks")
	}
	orders := map[string]bool{}
	budget := 0
	for i := range c.Hooks {
		h := &c.Hooks[i]
		if h.Phase != "pre_deploy" && h.Phase != "release" && h.Phase != "post_deploy" ||
			h.Ordinal < 0 || h.Ordinal > 999 || strings.TrimSpace(h.Name) == "" || len(h.Name) > 80 ||
			len(h.Argv) == 0 || len(h.Argv) > 32 || h.Argv[0] == "" || h.TimeoutSeconds < 1 || h.TimeoutSeconds > 300 ||
			h.RollbackCheck && (len(h.Connections) != 0 || len(h.Secrets) != 0 || h.Phase == "release") ||
			h.Image != "" && (len(h.Image) > 255 || !hookImageRef.MatchString(h.Image) || h.Output != "") ||
			len(h.Output) > 256 || strings.ContainsAny(h.Output, "\r\n\x00") {
			return fmt.Errorf("invalid hook at position %d: check phase, order, argv, digest image and timeout; rollback checks cannot be release hooks or receive secrets or connections", i+1)
		}
		budget += h.TimeoutSeconds
		if budget > 600 {
			return errors.New("combined hook timeouts cannot exceed 600 seconds")
		}
		for _, arg := range h.Argv {
			if len(arg) > 4096 || strings.ContainsRune(arg, 0) {
				return errors.New("invalid hook command argument")
			}
		}
		for _, values := range [][]string{h.Secrets, h.Connections} {
			if len(values) > 16 {
				return errors.New("each hook allowlist can contain up to 16 names")
			}
			seen := map[string]bool{}
			for _, name := range values {
				if len(name) > 100 || !environmentInputName.MatchString(strings.ReplaceAll(name, "-", "_")) || seen[name] {
					return errors.New("invalid or duplicate hook allowlist name")
				}
				seen[name] = true
			}
		}
		order := fmt.Sprintf("%s:%d", h.Phase, h.Ordinal)
		if orders[order] {
			return errors.New("a phase cannot contain duplicate hook order numbers")
		}
		orders[order] = true
		if h.Limits.MemoryMB == 0 {
			h.Limits.MemoryMB = 128
		}
		if h.Limits.CPUs == 0 {
			h.Limits.CPUs = 0.5
		}
		if h.Limits.MemoryMB < 16 || h.Limits.MemoryMB > 1024 || h.Limits.CPUs < 0.05 || h.Limits.CPUs > 2 || math.IsNaN(h.Limits.CPUs) {
			return errors.New("hook resource limits must be 16–1024 MiB and 0.05–2 CPUs")
		}
		h.ID = randomID()
	}
	return nil
}

func (a *Server) environmentHooksAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, id string) {
	const perm = "deployment_hooks.manage"
	put := r.Method == http.MethodPut
	if r.Method != http.MethodGet && !put {
		fail(w, 405, "method not allowed")
		return
	}
	if put && r.Context().Value(mcpCallKey{}) != nil {
		forbidden(w)
		return
	}
	if !x.can(project, perm) {
		forbidden(w)
		return
	}
	var cfg hooksConfig
	if put {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF {
			fail(w, 400, "invalid hook configuration")
			return
		}
		if err := cfg.validate(); err != nil {
			reply(w, 400, map[string]string{"code": "invalid_hooks", "error": err.Error()})
			return
		}
	}
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, id)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" || !x.environmentAllows(tx, project, id, "project.view") {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, id, perm) {
			return errEnvironmentDenied
		}
		if put {
			if cfg.Version != env.Version {
				return store.ErrConflict
			}
			if err := tx.ReplaceHookSpecs(id, cfg.Hooks); err != nil {
				return err
			}
			if err := tx.UpdateEnvironment(env); err != nil {
				return err
			}
			if err := writeAudit(tx, requestSession(r.Context()), x.uid, "environment.hooks.update", id, "system", scope,
				map[string]int{"hook_count": len(cfg.Hooks)}); err != nil {
				return err
			}
			env.Version++
		}
		cfg.Version = env.Version
		cfg.Hooks, err = tx.HookSpecs(id)
		if cfg.Hooks == nil {
			cfg.Hooks = []store.HookSpec{}
		}
		return err
	})
	if environmentWriteResult(w, err, nil) {
		if put {
			a.publishActivity(x.uid, scope)
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
		}
		reply(w, 200, cfg)
	}
}

func hookReadRuns(tx *store.Tx, deployment string) ([]store.HookRun, error) {
	runs, err := tx.HookRuns(deployment, false)
	if runs == nil {
		runs = []store.HookRun{}
	}
	for i := range runs {
		runs[i].Spec.Argv, runs[i].Spec.Secrets, runs[i].Spec.Connections = nil, nil, nil
	}
	return runs, err
}

func (a *Server) environmentHookRunsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	list := len(path) == 4 && r.Method == http.MethodGet
	logs := len(path) == 6 && path[5] == "logs" && r.Method == http.MethodGet
	override := len(path) == 6 && r.Method == http.MethodPost && (path[5] == "retry" || path[5] == "resolve")
	if !list && !logs && !override {
		fail(w, 404, "not found")
		return
	}
	if override && r.Context().Value(mcpCallKey{}) != nil {
		forbidden(w)
		return
	}
	if logs && !x.can(project, "logs.view") || override && (!x.can(project, "deploy") || !x.can(project, "deployment_hooks.retry")) {
		forbidden(w)
		return
	}
	var opts struct {
		Confirm  bool   `json:"confirm"`
		Decision string `json:"decision"`
	}
	if override && (decode(w, r, &opts) != nil || !opts.Confirm ||
		path[5] == "resolve" && opts.Decision != "abandon" && opts.Decision != "attest_completed") {
		reply(w, 400, map[string]string{"code": "invalid_hook_decision", "error": "explicitly confirm retry or choose abandon or attest_completed"})
		return
	}
	var result any
	var job Record
	var resume bool
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, path[0])
		if err != nil {
			return err
		}
		if !x.environmentAllows(tx, project, env.ID, "project.view") {
			return sql.ErrNoRows
		}
		d, err := tx.GetDeployment(env.ID, path[2])
		if err != nil {
			return err
		}
		if list {
			result, err = hookReadRuns(tx, d.ID)
			return err
		}
		if logs {
			if !x.environmentAllows(tx, project, env.ID, "logs.view") {
				return errEnvironmentDenied
			}
			log, err := tx.HookLogs(d.ID, path[4])
			result = map[string]string{"log": log}
			return err
		}
		if !x.environmentAllows(tx, project, env.ID, "deploy") || !x.environmentAllows(tx, project, env.ID, "deployment_hooks.retry") {
			return errEnvironmentDenied
		}
		run, err := tx.HookRun(d.ID, path[4])
		if err != nil {
			return err
		}
		post := run.Spec.Phase == "post_deploy"
		isUnknown := run.State == "unknown"
		retry := path[5] == "retry"
		if env.State != "enabled" || d.ArtifactID == nil || run.Decision != "" || isUnknown && !run.Fenced ||
			retry && (!run.Spec.RetrySafe || run.Attempt >= 10 || !slices.Contains([]string{"failed", "timed_out"}, run.State)) ||
			!retry && !isUnknown || post && d.State != "running" ||
			!post && (isUnknown && d.State != "unknown" || !isUnknown && (d.State != "failed" || d.ErrorCode == nil || *d.ErrorCode != "hook_failed")) {
			return store.ErrConflict
		}
		var conflict bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_deployments WHERE environment_id=? AND generation>? AND state NOT IN ('failed','cancelled'))
			OR EXISTS(SELECT 1 FROM execution_locks WHERE resource_kind='environment' AND resource_id=? AND (?=0 OR operation_id!=?))`,
			env.ID, d.Generation, env.ID, isUnknown, d.ID).Scan(&conflict); err != nil || conflict {
			if err != nil {
				return err
			}
			return store.ErrConflict
		}
		job, err = tx.Get(d.ID)
		if err != nil {
			return err
		}
		state, decision, nextID := run.State, opts.Decision, run.ID
		if retry {
			decision, nextID = "retry", randomID()
			if err := tx.InsertHookRun(d.ID, nextID, run.LogicalKey, run.Attempt+1, run.Spec); err != nil {
				return err
			}
		} else {
			state = "succeeded"
			if decision == "abandon" {
				state = "abandoned"
			}
		}
		if err := tx.DecideHookRun(run.ID, run.State, state, decision); err != nil {
			return err
		}
		if isUnknown {
			if _, err := tx.Exec("DELETE FROM execution_locks WHERE operation_id=?", d.ID); err != nil {
				return err
			}
		}
		resume = decision != "abandon"
		if !post {
			next, code := "queued", ""
			if !resume {
				next, code = "failed", "hook_abandoned"
			}
			if err := deployment.TransitionIntent(tx, d.ID, []string{d.State}, next, code); err != nil {
				return err
			}
		}
		result = map[string]string{"id": nextID, "deployment_id": d.ID}
		return writeAudit(tx, requestSession(r.Context()), x.uid, "deployment_hook."+decision, run.ID, "system", scope,
			map[string]string{"deployment_id": d.ID, "attempt_id": nextID, "phase": run.Spec.Phase})
	})
	if !environmentWriteResult(w, err, nil) {
		return
	}
	status := 200
	if override {
		a.hookChanged(job)
		a.publishActivity(x.uid, scope)
		if resume {
			if err := a.queueProject(job); err != nil {
				if job.Status != "running" {
					_ = a.failProjectIntent(job, "queue_full")
				}
				fail(w, 409, "deployment queue is full")
				return
			}
			w.Header().Set("Location", fmt.Sprintf("/api/projects/%s/environments/%s/deployments/%s/hook-runs", project.ID, path[0], path[2]))
			status = 202
		}
	}
	reply(w, status, result)
}
