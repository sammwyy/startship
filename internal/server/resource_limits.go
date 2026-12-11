package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

const maxEnvironmentPids = 4194304

func validateEnvironmentLimits(l store.EnvironmentLimits) error {
	if l.MemoryMB < 0 || l.MemoryMB > 1048576 || l.MemoryMB > 0 && l.MemoryMB < 6 ||
		l.CPUs < 0 || l.CPUs > 1024 || math.IsNaN(l.CPUs) || math.IsInf(l.CPUs, 0) ||
		l.PidsLimit < 0 || l.PidsLimit > maxEnvironmentPids || l.PidsLimit > 0 && l.PidsLimit < 16 {
		return fmt.Errorf("invalid environment resource limits")
	}
	return nil
}

// platformLimits are the operator-wide guards a single-container environment
// falls back to when it sets no limit of its own. Compose environments have none.
func platformLimits() store.EnvironmentLimits {
	cpus, _ := strconv.ParseFloat(limitEnv("STARTSHIP_APP_CPUS", "1"), 64)
	pids, _ := strconv.Atoi(limitEnv("STARTSHIP_APP_PIDS", "512"))
	return store.EnvironmentLimits{MemoryMB: dockerMemoryMB(limitEnv("STARTSHIP_APP_MEMORY", "512m")), CPUs: cpus, PidsLimit: pids}
}

func dockerMemoryMB(value string) int {
	value = strings.ToLower(strings.TrimSpace(value))
	scale := map[byte]float64{'b': 1.0 / (1 << 20), 'k': 1.0 / 1024, 'm': 1, 'g': 1024}
	factor := 1.0 / (1 << 20)
	if n := len(value); n > 0 {
		if f, ok := scale[value[n-1]]; ok {
			factor, value = f, value[:n-1]
		}
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return int(math.Round(n * factor))
}

type environmentLimitsRead struct {
	EnvironmentID string                  `json:"environment_id"`
	Environment   string                  `json:"environment"`
	Limits        store.EnvironmentLimits `json:"limits"`
	Defaults      store.EnvironmentLimits `json:"defaults"`
	Version       int64                   `json:"version"`
}

type environmentLimitsPatch struct {
	MemoryMB  *int     `json:"memory_mb"`
	CPUs      *float64 `json:"cpus"`
	PidsLimit *int     `json:"pids_limit"`
	Version   *int64   `json:"version"`
}

func (a *Server) environmentLimitsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, id string) {
	if r.Method != http.MethodGet && r.Method != http.MethodPut && r.Method != http.MethodDelete {
		fail(w, 405, "method not allowed")
		return
	}
	write := r.Method != http.MethodGet
	if write && !x.can(project, "environments.manage") {
		forbidden(w)
		return
	}
	var patch environmentLimitsPatch
	if r.Method == http.MethodPut && decode(w, r, &patch) != nil {
		fail(w, 400, "invalid resource limits")
		return
	}
	var env store.Environment
	var limits store.EnvironmentLimits
	var bad error
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		env, err = tx.GetEnvironment(project.ID, id)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" || !x.environmentAllows(tx, project, env.ID, "project.view") {
			return sql.ErrNoRows
		}
		_ = json.Unmarshal([]byte(env.Limits), &limits)
		if !write {
			return nil
		}
		if !x.environmentAllows(tx, project, env.ID, "environments.manage") {
			return errEnvironmentDenied
		}
		if patch.Version != nil && *patch.Version != env.Version {
			return store.ErrConflict
		}
		if r.Method == http.MethodDelete {
			limits = store.EnvironmentLimits{}
		}
		if patch.MemoryMB != nil {
			limits.MemoryMB = *patch.MemoryMB
		}
		if patch.CPUs != nil {
			limits.CPUs = *patch.CPUs
		}
		if patch.PidsLimit != nil {
			limits.PidsLimit = *patch.PidsLimit
		}
		if bad = validateEnvironmentLimits(limits); bad != nil {
			return bad
		}
		body, _ := json.Marshal(limits)
		env.Limits = string(body)
		if err := tx.UpdateEnvironment(env); err != nil {
			return err
		}
		env.Version++
		verb := "environment.limits.update"
		if r.Method == http.MethodDelete {
			verb = "environment.limits.clear"
		}
		return writeAudit(tx, requestSession(r.Context()), x.uid, verb, env.ID, "system",
			activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, nil)
	})
	if !environmentWriteResult(w, err, bad) {
		return
	}
	if write {
		a.publishActivity(x.uid, activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent})
		a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
	}
	reply(w, 200, environmentLimitsRead{env.ID, env.Name, limits, a.defaultLimits(project.ID), env.Version})
}

// defaultLimits is what a deploy applies for a field the environment leaves unset.
func (a *Server) defaultLimits(projectID string) store.EnvironmentLimits {
	compose := false
	_ = a.store.Tx(func(tx *store.Tx) error {
		s, err := readStrategy(tx, projectID)
		compose = err == nil && s.Kind == "compose"
		return nil
	})
	if compose {
		return store.EnvironmentLimits{}
	}
	return platformLimits()
}
