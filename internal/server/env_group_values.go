package server

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

// This is not a valid variable name. It also flags releases for the existing
// runtime log protection without exposing the encrypted snapshot in records.
const envGroupSnapshotMarker = ":env-groups"

type groupInput struct {
	name, groupID, groupName, scope string
	ciphertext                      []byte
}

type envGroupSnapshot struct {
	Build   map[string]string
	Runtime map[string]string
}

func groupSeal(box cipher.AEAD, aad string, plain []byte) []byte {
	nonce := make([]byte, box.NonceSize())
	_, _ = rand.Read(nonce)
	return box.Seal(nonce, nonce, plain, []byte(aad))
}

func groupOpen(box cipher.AEAD, aad string, sealed []byte) ([]byte, error) {
	if len(sealed) < box.NonceSize() {
		return nil, errors.New("invalid encrypted environment value")
	}
	return box.Open(nil, sealed[:box.NonceSize()], sealed[box.NonceSize():], []byte(aad))
}

func (v groupInput) aad(environment string) string {
	if v.groupID != "" {
		return "env-group:" + v.groupID + ":" + v.name
	}
	return "env-copy:" + environment + ":" + v.scope + ":" + v.name
}

func groupInputs(tx *store.Tx, environment string) ([]groupInput, error) {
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

func readGroupInputs(rows *sql.Rows) ([]groupInput, error) {
	defer rows.Close()
	var out []groupInput
	for rows.Next() {
		var v groupInput
		if err := rows.Scan(&v.name, &v.groupID, &v.groupName, &v.scope, &v.ciphertext); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Later groups win. A copied value wins over linked groups, but not over
// an explicit value in the same scope or an environment runtime secret.
func resolveGroupInputs(inputs []groupInput, build, runtime, secrets map[string]string) map[string]map[string]groupInput {
	out := map[string]map[string]groupInput{"build": {}, "runtime": {}}
	for _, v := range inputs {
		for _, scope := range []string{"build", "runtime"} {
			if v.scope == "" || v.scope == scope {
				out[scope][v.name] = v
			}
		}
	}
	for name := range build {
		delete(out["build"], name)
	}
	for name := range runtime {
		delete(out["runtime"], name)
	}
	for name := range secrets {
		delete(out["runtime"], name)
	}
	return out
}

func (a *Server) sealGroupSnapshot(tx *store.Tx, env store.Environment, job *Record) ([]byte, error) {
	inputs, err := groupInputs(tx, env.ID)
	if err != nil || len(inputs) == 0 {
		return nil, err
	}
	effective := resolveGroupInputs(inputs, job.BuildEnv, job.Env, job.EnvironmentSecrets)
	if len(effective["build"])+len(effective["runtime"]) == 0 {
		return nil, nil
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return nil, err
	}
	values := envGroupSnapshot{Build: map[string]string{}, Runtime: map[string]string{}}
	digests := map[string]string{}
	for scope, items := range effective {
		for key, item := range items {
			value, err := groupOpen(box, item.aad(env.ID), item.ciphertext)
			if err != nil {
				return nil, err
			}
			if scope == "build" {
				values.Build[key] = string(value)
				digests[key] = fmt.Sprintf("%x", sha256.Sum256(item.ciphertext))
			} else {
				values.Runtime[key] = string(value)
			}
		}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	hash, err := json.Marshal(digests)
	if err != nil {
		return nil, err
	}
	job.EnvironmentSecrets[envGroupSnapshotMarker] = fmt.Sprintf("%x", sha256.Sum256(hash))
	return groupSeal(box, "env-deployment:"+env.WorkspaceID, raw), nil
}

func (a *Server) deploymentGroupValues(job Record) (envGroupSnapshot, error) {
	id := job.ID
	if job.ReleaseID != "" {
		id = job.ReleaseID
	} else if _, ok := job.EnvironmentSecrets[envGroupSnapshotMarker]; !ok {
		return envGroupSnapshot{}, nil
	}
	var sealed []byte
	var workspace string
	err := a.store.DB.QueryRow(`SELECT v.workspace_id,v.ciphertext FROM deployment_env_group_values v
		WHERE v.deployment_id=?`, id).Scan(&workspace, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		if _, expected := job.EnvironmentSecrets[envGroupSnapshotMarker]; !expected {
			return envGroupSnapshot{}, nil
		}
	}
	if err != nil {
		return envGroupSnapshot{}, errors.New("environment group snapshot is unavailable")
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return envGroupSnapshot{}, errors.New("environment group key is unavailable")
	}
	raw, err := groupOpen(box, "env-deployment:"+workspace, sealed)
	var values envGroupSnapshot
	if err != nil || json.Unmarshal(raw, &values) != nil {
		return envGroupSnapshot{}, errors.New("environment group snapshot could not be decrypted")
	}
	return values, nil
}

func (v envGroupSnapshot) redactions() map[string]string {
	out := map[string]string{}
	for name, value := range v.Build {
		out["build:"+name] = value
	}
	for name, value := range v.Runtime {
		out["runtime:"+name] = value
	}
	return out
}

func mergeGroupBuild(values envGroupSnapshot, explicit map[string]string) map[string]string {
	if len(values.Build) == 0 {
		return explicit
	}
	merged := maps.Clone(values.Build)
	maps.Copy(merged, explicit)
	return merged
}

func withGroupRuntime(job Record, values envGroupSnapshot) Record {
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
