package store

import "encoding/json"

type DeploymentStageTiming struct {
	Stage      string `json:"stage"`
	DurationMS *int64 `json:"duration_ms"`
	LogOffset  *int   `json:"log_offset,omitempty"`
}

func (tx *Tx) DeploymentTimingBaseline(current Deployment, profile string, limit int) ([][]DeploymentStageTiming, error) {
	cacheFlag := "0"
	if current.Snapshot.NoCache {
		cacheFlag = "1"
	}
	rows, err := tx.Query(`SELECT json_extract(r.body,'$.deployment_timings')
		FROM environment_deployments d JOIN records r ON r.id=d.id AND r.kind='releases'
		WHERE d.project_id=? AND d.environment_id=? AND d.generation<?
		AND d.state IN ('running','superseded')
		AND (d.finished_at IS NOT NULL OR (d.trigger='canary' AND json_extract(r.body,'$.finished') IS NOT NULL))
		AND d.target_config_version=? AND COALESCE(json_extract(d.snapshot,'$.source_ref'),'')=?
		AND COALESCE(json_extract(d.snapshot,'$.no_cache'),'0')=?
		AND json_extract(r.body,'$.deployment_timing_profile')=?
		ORDER BY d.generation DESC LIMIT ?`,
		current.ProjectID, current.EnvironmentID, current.Generation, current.TargetConfigVersion,
		current.Snapshot.SourceRef, cacheFlag, profile, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) ([]DeploymentStageTiming, error) {
		var raw string
		if err := row.Scan(&raw); err != nil {
			return nil, err
		}
		var timings []DeploymentStageTiming
		err := json.Unmarshal([]byte(raw), &timings)
		return timings, err
	})
}
