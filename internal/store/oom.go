package store

// OOMEvent is one container the kernel OOM killer stopped, as reported by
// Docker's container state.
type OOMEvent struct {
	ID               int64  `json:"id"`
	ProjectID        string `json:"project_id"`
	EnvironmentID    string `json:"environment_id,omitempty"`
	AppID            string `json:"app_id"`
	DeploymentID     string `json:"deployment_id,omitempty"`
	Container        string `json:"container"`
	ExitCode         int    `json:"exit_code"`
	MemoryLimitBytes int64  `json:"memory_limit_bytes"`
	FinishedAt       string `json:"finished_at"`
	DetectedAt       int64  `json:"detected_at"`
}

// RecordOOMEvent stores e once per container exit and reports whether it is new.
func (s *Store) RecordOOMEvent(e OOMEvent) (bool, error) {
	result, err := s.DB.Exec(`INSERT INTO container_oom_events
		(project_id,environment_id,app_id,deployment_id,container,exit_code,memory_limit_bytes,finished_at,detected_at)
		SELECT ?,NULLIF(?,''),?,NULLIF(?,''),?,?,?,?,? WHERE EXISTS (SELECT 1 FROM records WHERE id=? AND kind='projects') ON CONFLICT DO NOTHING`,
		e.ProjectID, e.EnvironmentID, e.AppID, e.DeploymentID, e.Container, e.ExitCode, e.MemoryLimitBytes, e.FinishedAt, e.DetectedAt, e.ProjectID)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// OOMEvents lists a project's most recent OOM kills, newest first.
func (s *Store) OOMEvents(projectID string, limit int) ([]OOMEvent, error) {
	rows, err := s.DB.Query(`SELECT id,project_id,coalesce(environment_id,''),app_id,coalesce(deployment_id,''),container,
		exit_code,memory_limit_bytes,finished_at,detected_at FROM container_oom_events WHERE project_id=? ORDER BY id DESC LIMIT ?`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []OOMEvent{}
	for rows.Next() {
		var e OOMEvent
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.EnvironmentID, &e.AppID, &e.DeploymentID, &e.Container,
			&e.ExitCode, &e.MemoryLimitBytes, &e.FinishedAt, &e.DetectedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
