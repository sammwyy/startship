package server

import (
	"crypto/cipher"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
)

const envGroupSnapshotMarker = environments.GroupSnapshotMarker

func groupInputs(tx *store.Tx, environment string) ([]environments.GroupInput, error) {
	rows, err := tx.Query(`SELECT v.name,g.id,g.name,'',v.ciphertext
		FROM environment_env_groups l JOIN workspace_env_groups g ON g.id=l.group_id
		JOIN workspace_env_group_values v ON v.group_id=g.id WHERE l.environment_id=?
		ORDER BY l.position,v.name`, environment)
	if err != nil {
		return nil, err
	}
	out, err := readGroupInputs(rows)
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(`SELECT name,'','',scope,ciphertext FROM environment_copied_env_values
		WHERE environment_id=? ORDER BY scope,name`, environment)
	if err != nil {
		return nil, err
	}
	copies, err := readGroupInputs(rows)
	return append(out, copies...), err
}

func readGroupInputs(rows *sql.Rows) ([]environments.GroupInput, error) {
	defer rows.Close()
	var out []environments.GroupInput
	for rows.Next() {
		var v environments.GroupInput
		if err := rows.Scan(&v.Name, &v.GroupID, &v.GroupName, &v.Scope, &v.Ciphertext); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (a *Server) sealGroupSnapshot(tx *store.Tx, env store.Environment, job *Record) ([]byte, error) {
	inputs, err := groupInputs(tx, env.ID)
	if err != nil || len(inputs) == 0 {
		return nil, err
	}
	return environments.SealGroupSnapshot(inputs, env.ID, env.WorkspaceID, job.BuildEnv, job.Env, job.EnvironmentSecrets, func() (cipher.AEAD, error) {
		return a.environmentCipher(false)
	})
}

func (a *Server) deploymentGroupValues(job Record) (environments.GroupSnapshot, error) {
	id := job.ID
	if job.ReleaseID != "" {
		id = job.ReleaseID
	} else if _, ok := job.EnvironmentSecrets[envGroupSnapshotMarker]; !ok {
		return environments.GroupSnapshot{}, nil
	}
	var sealed []byte
	var workspace string
	err := a.store.DB.QueryRow(`SELECT v.workspace_id,v.ciphertext FROM deployment_env_group_values v
		WHERE v.deployment_id=?`, id).Scan(&workspace, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		if _, expected := job.EnvironmentSecrets[envGroupSnapshotMarker]; !expected {
			return environments.GroupSnapshot{}, nil
		}
	}
	if err != nil {
		return environments.GroupSnapshot{}, errors.New("environment group snapshot is unavailable")
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return environments.GroupSnapshot{}, errors.New("environment group key is unavailable")
	}
	return environments.OpenGroupSnapshot(box, workspace, sealed)
}

func mergeGroupBuild(values environments.GroupSnapshot, explicit map[string]string) map[string]string {
	if len(values.Build) == 0 {
		return explicit
	}
	merged := maps.Clone(values.Build)
	maps.Copy(merged, explicit)
	return merged
}

func withGroupRuntime(job Record, values environments.GroupSnapshot) Record {
	if len(values.Runtime) > 0 {
		env := maps.Clone(values.Runtime)
		maps.Copy(env, job.Env)
		job.Env = env
	}
	return job
}

func declareBuildInputs(dockerfile string, inputs map[string]string) string {
	first, rest, ok := strings.Cut(dockerfile, "\n")
	if !ok || len(inputs) == 0 {
		return dockerfile
	}
	return first + "\nARG " + strings.Join(slices.Sorted(maps.Keys(inputs)), "\nARG ") + "\n" + rest
}
