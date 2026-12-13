package store

import (
	"encoding/json"
)

type HookSpec struct {
	ID             string            `json:"id,omitempty"`
	Name           string            `json:"name"`
	Phase          string            `json:"phase"`
	Ordinal        int               `json:"ordinal"`
	Output         string            `json:"output,omitempty"`
	Image          string            `json:"image,omitempty"`
	Argv           []string          `json:"argv"`
	Secrets        []string          `json:"secrets,omitempty"`
	Connections    []string          `json:"connections,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	Limits         EnvironmentLimits `json:"limits"`
	RetrySafe      bool              `json:"retry_safe,omitempty"`
	RollbackCheck  bool              `json:"rollback_check,omitempty"`
}

type HookRun struct {
	ID         string   `json:"id"`
	LogicalKey string   `json:"logical_key"`
	Attempt    int      `json:"attempt"`
	State      string   `json:"state"`
	Spec       HookSpec `json:"spec"`
	ExitCode   *int     `json:"exit_code,omitempty"`
	ErrorCode  string   `json:"error_code,omitempty"`
	StartedAt  *int64   `json:"started_at,omitempty"`
	EndedAt    *int64   `json:"ended_at,omitempty"`
	Decision   string   `json:"decision,omitempty"`
	Fenced     bool     `json:"fenced,omitempty"`
}

const hookRunColumns = "id,logical_key,attempt,state,spec,exit_code,error_code,started_at,ended_at,decision,fenced"

func readHookRun(row scanner) (HookRun, error) {
	var r HookRun
	var spec string
	if err := row.Scan(&r.ID, &r.LogicalKey, &r.Attempt, &r.State, &spec, &r.ExitCode, &r.ErrorCode, &r.StartedAt, &r.EndedAt, &r.Decision, &r.Fenced); err != nil {
		return r, err
	}
	return r, json.Unmarshal([]byte(spec), &r.Spec)
}

func (tx *Tx) HookSpecs(environment string) ([]HookSpec, error) {
	rows, err := tx.Query(`SELECT spec FROM deployment_hook_specs WHERE environment_id=?
		ORDER BY CASE phase WHEN 'pre_deploy' THEN 1 WHEN 'release' THEN 2 ELSE 3 END,ordinal`, environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (HookSpec, error) {
		var spec HookSpec
		var data string
		if err := row.Scan(&data); err != nil {
			return spec, err
		}
		return spec, json.Unmarshal([]byte(data), &spec)
	})
}

func (tx *Tx) ReplaceHookSpecs(environment string, specs []HookSpec) error {
	if _, err := tx.Exec("DELETE FROM deployment_hook_specs WHERE environment_id=?", environment); err != nil {
		return err
	}
	for _, spec := range specs {
		data, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO deployment_hook_specs VALUES(?,?,?,?,?)", spec.ID, environment, spec.Phase, spec.Ordinal, string(data)); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) InsertHookRun(deployment, id, key string, attempt int, spec HookSpec) error {
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO deployment_hook_runs(id,deployment_id,logical_key,attempt,state,spec) VALUES(?,?,?,?,'queued',?)`,
		id, deployment, key, attempt, string(data))
	return asConflict(err)
}

func (tx *Tx) HookRuns(deployment string, latest bool) ([]HookRun, error) {
	query := "SELECT " + hookRunColumns + " FROM deployment_hook_runs r WHERE deployment_id=?"
	if latest {
		query += " AND attempt=(SELECT max(attempt) FROM deployment_hook_runs WHERE deployment_id=r.deployment_id AND logical_key=r.logical_key)"
	}
	rows, err := tx.Query(query+` ORDER BY CASE json_extract(spec,'$.phase') WHEN 'pre_deploy' THEN 1 WHEN 'release' THEN 2 ELSE 3 END,
		json_extract(spec,'$.ordinal')::numeric,attempt`, deployment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, readHookRun)
}

func (tx *Tx) HookRun(deployment, id string) (HookRun, error) {
	return readHookRun(tx.QueryRow("SELECT "+hookRunColumns+" FROM deployment_hook_runs WHERE deployment_id=? AND id=?", deployment, id))
}

func (tx *Tx) HookLogs(deployment, id string) (string, error) {
	var logs string
	err := tx.QueryRow("SELECT logs FROM deployment_hook_runs WHERE deployment_id=? AND id=?", deployment, id).Scan(&logs)
	return logs, err
}

func (tx *Tx) StartHookRun(id string) error {
	return requireChange(tx.Exec("UPDATE deployment_hook_runs SET state='running',started_at=unixepoch() WHERE id=? AND state='queued'", id))
}

func (tx *Tx) FinishHookRun(id, state, code, logs string, exit *int, fenced bool) error {
	return requireChange(tx.Exec("UPDATE deployment_hook_runs SET state=?,exit_code=?,error_code=?,logs=?,ended_at=unixepoch(),fenced=? WHERE id=? AND state='running'",
		state, exit, code, logs, fenced, id))
}

func (tx *Tx) DecideHookRun(id, from, state, decision string) error {
	return requireChange(tx.Exec(`UPDATE deployment_hook_runs SET state=?,decision=?,ended_at=coalesce(ended_at,unixepoch())
		WHERE id=? AND state=? AND decision=''`, state, decision, id, from))
}
