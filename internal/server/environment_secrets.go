package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) environmentCipher(create bool) (cipher.AEAD, error) {
	path := filepath.Join(a.data, "environment-secrets.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && create {
		f, err := os.CreateTemp(a.data, "environment-key-*")
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		key = make([]byte, 32)
		_, _ = rand.Read(key)
		_, writeErr := f.Write(key)
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			return nil, err
		}
		if err := os.Link(f.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		key, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

type secretVersion struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

const latestEnvSecrets = `SELECT id,name,version FROM environment_secret_versions s
	WHERE environment_id=? AND revoked=0 AND version=(
	SELECT max(version) FROM environment_secret_versions WHERE environment_id=s.environment_id AND name=s.name)
	ORDER BY name`

func snapshotEnvironmentSecrets(tx *store.Tx, id string) (map[string]string, error) {
	rows, err := tx.Query(latestEnvSecrets, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var s secretVersion
		if err := rows.Scan(&id, &s.Name, &s.Version); err != nil {
			return nil, err
		}
		out[s.Name] = id
	}
	return out, rows.Err()
}

func environmentSecretAAD(env, name, id string) []byte { return []byte(env + ":" + name + ":" + id) }

func (a *Server) runtimeEnvironmentSecrets(job Record) (map[string]string, error) {
	values, err := a.ownEnvironmentSecrets(job)
	if err != nil {
		return nil, err
	}
	groups, err := a.deploymentGroupValues(job)
	if err != nil {
		return nil, err
	}
	for key, value := range groups.redactions() {
		values[key] = value
	}
	return values, nil
}

func (a *Server) ownEnvironmentSecrets(job Record) (map[string]string, error) {
	values := map[string]string{}
	if len(job.EnvironmentSecrets) == 0 {
		return values, nil
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return nil, fmt.Errorf("environment secret key is unavailable")
	}
	for name, id := range job.EnvironmentSecrets {
		if name == envGroupSnapshotMarker {
			continue
		}
		var sealed []byte
		err := a.store.DB.QueryRow(`SELECT ciphertext FROM environment_secret_versions
			WHERE environment_id=? AND id=? AND name=? AND revoked=0`, job.EnvironmentTarget, id, name).Scan(&sealed)
		if err != nil || len(sealed) < box.NonceSize() {
			return nil, fmt.Errorf("environment secret %s is unavailable or revoked", name)
		}
		value, err := box.Open(nil, sealed[:box.NonceSize()], sealed[box.NonceSize():], environmentSecretAAD(job.EnvironmentTarget, name, id))
		if err != nil {
			return nil, fmt.Errorf("environment secret %s could not be decrypted", name)
		}
		values[name] = string(value)
	}
	return values, nil
}

func (a *Server) environmentSecretsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	if !x.can(project, "environment.secrets.manage") {
		forbidden(w)
		return
	}
	list := len(path) == 2 && r.Method == http.MethodGet
	put := len(path) == 3 && r.Method == http.MethodPut
	remove := len(path) == 3 && r.Method == http.MethodDelete
	if !list && !put && !remove {
		fail(w, 405, "method not allowed")
		return
	}
	var id, name string
	var sealed []byte
	if !list {
		name = path[2]
		if !environmentInputName.MatchString(name) {
			fail(w, 400, "invalid secret name")
			return
		}
	}
	if put {
		var body struct{ Value string }
		if decode(w, r, &body) != nil || body.Value == "" || strings.ContainsRune(body.Value, 0) {
			fail(w, 400, "secret value is required")
			return
		}
		box, err := a.environmentCipher(true)
		if err != nil {
			fail(w, 500, "could not open environment secret key")
			return
		}
		id = randomID()
		nonce := make([]byte, box.NonceSize())
		_, _ = rand.Read(nonce)
		sealed = box.Seal(nonce, nonce, []byte(body.Value), environmentSecretAAD(path[0], name, id))
	}
	versions := []secretVersion{}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, path[0])
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "environment.secrets.manage") {
			return errEnvironmentDenied
		}
		if !list {
			verb := "environment.secret.revoke"
			if put {
				verb = "environment.secret.write"
				_, err = tx.Exec(`INSERT INTO environment_secret_versions(id,environment_id,name,version,ciphertext)
					VALUES(?,?,?,(SELECT coalesce(max(version),0)+1 FROM environment_secret_versions WHERE environment_id=? AND name=?),?)`,
					id, env.ID, name, env.ID, name, sealed)
			} else {
				_, err = tx.Exec("UPDATE environment_secret_versions SET revoked=1 WHERE environment_id=? AND name=?", env.ID, name)
			}
			if err != nil {
				return err
			}
			if err := tx.UpdateEnvironment(env); err != nil {
				return err
			}
			if err := writeAudit(tx, requestSession(r.Context()), x.uid, verb, env.ID, "system",
				activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, map[string]string{"name": name}); err != nil {
				return err
			}
		}
		rows, err := tx.Query(latestEnvSecrets, env.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var s secretVersion
			if err := rows.Scan(&id, &s.Name, &s.Version); err != nil {
				return err
			}
			versions = append(versions, s)
		}
		return rows.Err()
	})
	if environmentWriteResult(w, err, nil) {
		if !list {
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
		}
		reply(w, 200, versions)
	}
}
