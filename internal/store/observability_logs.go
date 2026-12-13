package store

import (
	"database/sql"
	"errors"
	"time"
)

type LogTarget struct {
	ID          string `json:"id"`
	Workspace   string `json:"-"`
	Environment string `json:"environment_id"`
	Deployment  string `json:"deployment_id"`
	Source      string `json:"source"`
	LogicalKey  string `json:"output"`
	RuntimeID   string `json:"-"`
	CreatedAt   int64  `json:"created_at"`
}

type LogEntry struct {
	Sequence  int64  `json:"sequence"`
	At        int64  `json:"at_ms"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

type TailEntry struct {
	StreamID   string `json:"stream_id"`
	Deployment string `json:"deployment_id"`
	Output     string `json:"output"`
	LogEntry
}

func (tx *Tx) LogTail(workspace, env, deployment string, now time.Time) ([]TailEntry, error) {
	p, err := tx.EffectiveObservabilityPolicy(workspace)
	if err != nil {
		return nil, err
	}
	if p.LogDays == 0 || p.LogBytes == 0 {
		return []TailEntry{}, nil
	}
	rows, err := tx.Query(`SELECT c.stream_id,s.deployment_id,COALESCE(NULLIF(s.logical_key,'.'),NULLIF(json_extract(o.body,'$.name'),''),'Container'),c.sequence,c.last_at_ms,c.payload,c.truncated
		FROM log_chunks c JOIN log_streams s ON s.id=c.stream_id
		LEFT JOIN records o ON o.id=s.id AND o.kind='deployments'
		WHERE s.workspace_id=? AND s.environment_id=? AND (?='' OR s.deployment_id=?) AND c.last_at_ms>=?
		ORDER BY c.last_at_ms DESC,c.stream_id DESC LIMIT 8`, workspace, env, deployment, deployment,
		now.Add(-time.Duration(p.LogDays)*24*time.Hour).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (TailEntry, error) {
		var e TailEntry
		err := row.Scan(&e.StreamID, &e.Deployment, &e.Output, &e.Sequence, &e.At, &e.Text, &e.Truncated)
		return e, err
	})
}

func (tx *Tx) RuntimeLogTargets(after string, limit int) ([]LogTarget, error) {
	rows, err := tx.Query(`SELECT o.id,e.workspace_id,e.id,d.id,'runtime',o.logical_key,o.runtime_id,d.created_at
		FROM deployment_outputs o JOIN active_environment_deployments a ON a.deployment_id=o.deployment_id
		JOIN environment_deployments d ON d.id=a.deployment_id JOIN environments e ON e.id=a.environment_id
		LEFT JOIN observability_policies w ON w.scope_kind='workspace' AND w.scope_id=e.workspace_id
		LEFT JOIN observability_policies p ON p.scope_kind='platform' AND p.scope_id=''
		WHERE o.id>? AND o.kind='container' AND o.runtime_id IS NOT NULL AND e.state IN ('enabled','disabled')
		AND json_extract(w.settings,'$.log_days')::numeric>0 AND json_extract(w.settings,'$.log_bytes')::numeric>0
		AND COALESCE(json_extract(p.settings,'$.log_days')::numeric,7)>0 AND COALESCE(json_extract(p.settings,'$.log_bytes')::numeric,16777216)>0
		ORDER BY o.id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (LogTarget, error) {
		var t LogTarget
		err := row.Scan(&t.ID, &t.Workspace, &t.Environment, &t.Deployment, &t.Source, &t.LogicalKey, &t.RuntimeID, &t.CreatedAt)
		return t, err
	})
}

func (tx *Tx) WriteRuntimeLogs(t LogTarget, first, last int64, text string, truncated bool) (bool, error) {
	p, err := tx.EffectiveObservabilityPolicy(t.Workspace)
	if err != nil || p.LogDays == 0 || p.LogBytes == 0 || len(text) == 0 {
		return false, err
	}
	if len(text) > p.LogBytes {
		text = text[len(text)-p.LogBytes:]
		truncated = true
	}
	if _, err := tx.Exec(`INSERT INTO log_streams(id,workspace_id,environment_id,deployment_id,source,logical_key,created_at)
		SELECT o.id,e.workspace_id,e.id,a.deployment_id,'runtime',o.logical_key,?
		FROM deployment_outputs o JOIN active_environment_deployments a ON a.deployment_id=o.deployment_id
		JOIN environments e ON e.id=a.environment_id
		WHERE o.id=? AND o.runtime_id=? AND o.kind='container' AND e.id=? AND e.workspace_id=? AND a.deployment_id=?
		ON CONFLICT DO NOTHING`,
		t.CreatedAt, t.ID, t.RuntimeID, t.Environment, t.Workspace, t.Deployment); err != nil {
		return false, err
	}
	result, err := tx.Exec(`INSERT INTO log_chunks(stream_id,sequence,first_at_ms,last_at_ms,byte_count,payload,truncated)
		SELECT s.id,?,?,?,?,?,? FROM log_streams s JOIN environments e ON e.id=s.environment_id AND e.workspace_id=s.workspace_id
		JOIN active_environment_deployments a ON a.environment_id=e.id AND a.deployment_id=s.deployment_id
		WHERE s.id=? AND s.environment_id=? AND s.workspace_id=? AND s.deployment_id=?
		ON CONFLICT DO NOTHING`,
		last, first, last, len(text), []byte(text), truncated, t.ID, t.Environment, t.Workspace, t.Deployment)
	if err != nil {
		return false, err
	}
	wrote, err := result.RowsAffected()
	if err != nil || wrote == 0 {
		return false, err
	}
	return true, tx.pruneWorkspaceLogBytes(t.Workspace, p.LogBytes)
}

func (tx *Tx) pruneWorkspaceLogBytes(workspace string, cap int) error {
	// Stop summing as soon as we reach the cap; never accumulate an unbounded
	// set of chunk IDs to delete in a single writer transaction.
	var bytes int
	if err := tx.QueryRow(`SELECT COALESCE(SUM(c.byte_count),0) FROM log_chunks c
		JOIN log_streams s ON s.id=c.stream_id WHERE s.workspace_id=?`, workspace).Scan(&bytes); err != nil || bytes <= cap {
		return err
	}
	_, err := tx.Exec(`DELETE FROM log_chunks WHERE (stream_id,sequence) IN (
		SELECT stream_id,sequence FROM (SELECT c.stream_id,c.sequence,
			SUM(c.byte_count) OVER(ORDER BY c.last_at_ms DESC,c.stream_id,c.sequence DESC) AS running_bytes
			FROM log_chunks c JOIN log_streams s ON s.id=c.stream_id WHERE s.workspace_id=?)
		WHERE running_bytes>? LIMIT 2048)`, workspace, cap)
	return err
}

func (tx *Tx) PruneRuntimeLogs(now time.Time) error {
	if _, err := tx.Exec(`DELETE FROM log_chunks WHERE (stream_id,sequence) IN (
		SELECT c.stream_id,c.sequence FROM log_chunks c JOIN log_streams s ON s.id=c.stream_id
		LEFT JOIN observability_policies w ON w.scope_kind='workspace' AND w.scope_id=s.workspace_id
		LEFT JOIN observability_policies p ON p.scope_kind='platform' AND p.scope_id=''
		WHERE c.last_at_ms<?-LEAST(COALESCE(json_extract(w.settings,'$.log_days')::numeric,0),COALESCE(json_extract(p.settings,'$.log_days')::numeric,7))*86400000
		OR NOT EXISTS(SELECT 1 FROM environments e WHERE e.id=s.environment_id AND e.workspace_id=s.workspace_id)
		ORDER BY c.last_at_ms LIMIT 2048)`, now.UnixMilli()); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM log_streams WHERE id IN (SELECT s.id FROM log_streams s
		WHERE NOT EXISTS(SELECT 1 FROM log_chunks c WHERE c.stream_id=s.id) LIMIT 2048)`)
	return err
}

func (tx *Tx) LogStreams(workspace, env, deployment, after string, now time.Time, limit int) ([]LogTarget, error) {
	p, err := tx.EffectiveObservabilityPolicy(workspace)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT * FROM (
		SELECT s.id,s.environment_id,s.deployment_id,s.source,COALESCE(NULLIF(s.logical_key,'.'),NULLIF(json_extract(o.body,'$.name'),''),'Container'),s.created_at
		FROM log_streams s LEFT JOIN records o ON o.id=s.id AND o.kind='deployments'
		WHERE s.workspace_id=? AND s.environment_id=? AND s.id>? AND (?='' OR s.deployment_id=?)
		AND ?>0 AND ?>0
		AND EXISTS (SELECT 1 FROM log_chunks c WHERE c.stream_id=s.id AND c.last_at_ms>=?)
		UNION ALL
		SELECT 'build:'||d.id,d.environment_id,d.id,'build','Build output',d.created_at
		FROM environment_deployments d JOIN records r ON r.id=d.id AND r.kind='releases'
		WHERE d.environment_id=? AND 'build:'||d.id>? AND (?='' OR d.id=?) AND length(json_extract(r.body,'$.log'))>0
		) ORDER BY 1 LIMIT ?`, workspace, env, after, deployment, deployment, p.LogDays, p.LogBytes,
		now.Add(-time.Duration(p.LogDays)*24*time.Hour).UnixMilli(), env, after, deployment, deployment, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (LogTarget, error) {
		var t LogTarget
		err := row.Scan(&t.ID, &t.Environment, &t.Deployment, &t.Source, &t.LogicalKey, &t.CreatedAt)
		return t, err
	})
}

func (tx *Tx) RetainedBuildLog(env, deployment string) ([]LogEntry, error) {
	const limit = 16 << 10
	var entry LogEntry
	var text []byte
	err := tx.QueryRow(`SELECT COALESCE(d.finished_at,d.created_at)*1000,
		substring(convert_to(json_extract(r.body,'$.log'),'UTF8') FROM 1 FOR ?),
		octet_length(json_extract(r.body,'$.log'))>?
		FROM environment_deployments d JOIN records r ON r.id=d.id AND r.kind='releases'
		WHERE d.environment_id=? AND d.id=? AND length(json_extract(r.body,'$.log'))>0`,
		limit, limit, env, deployment).Scan(&entry.At, &text, &entry.Truncated)
	if err != nil {
		return nil, err
	}
	entry.Sequence, entry.Text = 1, string(text)
	return []LogEntry{entry}, nil
}

func (tx *Tx) LogEntries(workspace, env, stream string, after int64, now time.Time, limit int) ([]LogEntry, error) {
	p, err := tx.EffectiveObservabilityPolicy(workspace)
	if err != nil {
		return nil, err
	}
	var found int
	if err := tx.QueryRow("SELECT 1 FROM log_streams WHERE id=? AND workspace_id=? AND environment_id=?", stream, workspace, env).Scan(&found); err != nil {
		return nil, err
	}
	out := []LogEntry{}
	if p.LogDays == 0 || p.LogBytes == 0 {
		return out, nil
	}
	rows, err := tx.Query(`SELECT sequence,last_at_ms,payload,truncated FROM log_chunks
		WHERE stream_id=? AND sequence>? AND last_at_ms>=? ORDER BY sequence LIMIT ?`,
		stream, after, now.Add(-time.Duration(p.LogDays)*24*time.Hour).UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry LogEntry
		if err := rows.Scan(&entry.Sequence, &entry.At, &entry.Text, &entry.Truncated); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (tx *Tx) LastLogCollection(t LogTarget) (int64, error) {
	var last sql.NullInt64
	err := tx.QueryRow(`SELECT MAX(c.last_at_ms) FROM log_chunks c JOIN log_streams s ON s.id=c.stream_id
		WHERE s.id=? AND s.workspace_id=? AND s.environment_id=?`, t.ID, t.Workspace, t.Environment).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return last.Int64, err
}
