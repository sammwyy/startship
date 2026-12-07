package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

type Protection struct {
	Mode         string
	Version      string
	PasswordHash string
	BypassHash   string
	PublicPaths  []string
}

func ReadProtection(q interface{ QueryRow(string, ...any) *sql.Row }, project, environment string) (Protection, error) {
	cfg := Protection{Mode: "off", PublicPaths: []string{}}
	var data string
	err := q.QueryRow("SELECT config FROM deployment_protection WHERE project_id=? AND COALESCE(environment_id,'')=?", project, environment).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &cfg)
	}
	return cfg, err
}

func (tx *Tx) SetProtection(project, environment string, cfg Protection) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO deployment_protection(project_id,environment_id,config) VALUES (?,NULLIF(?,''),?)
		ON CONFLICT(project_id,COALESCE(environment_id,'')) DO UPDATE SET config=excluded.config`, project, environment, string(data))
	return err
}
