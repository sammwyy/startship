package environments

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

// This is not a valid variable name. It also flags releases for the existing
// runtime log protection without exposing the encrypted snapshot in records.
const GroupSnapshotMarker = ":env-groups"

type GroupInput struct {
	Name, GroupID, GroupName, Scope string
	Ciphertext                      []byte
}

type GroupSnapshot struct {
	Build   map[string]string
	Runtime map[string]string
}

func SealValue(box cipher.AEAD, aad string, plain []byte) []byte {
	nonce := make([]byte, box.NonceSize())
	_, _ = rand.Read(nonce)
	return box.Seal(nonce, nonce, plain, []byte(aad))
}

func OpenValue(box cipher.AEAD, aad string, sealed []byte) ([]byte, error) {
	if len(sealed) < box.NonceSize() {
		return nil, errors.New("invalid encrypted environment value")
	}
	return box.Open(nil, sealed[:box.NonceSize()], sealed[box.NonceSize():], []byte(aad))
}

func (v GroupInput) AAD(environment string) string {
	if v.GroupID != "" {
		return "env-group:" + v.GroupID + ":" + v.Name
	}
	return "env-copy:" + environment + ":" + v.Scope + ":" + v.Name
}

func SecretAAD(environment, name, id string) string {
	return environment + ":" + name + ":" + id
}

// Later groups win. A copied value wins over linked groups, but not over
// an explicit value in the same scope or an environment runtime secret.
func resolveGroupInputs(inputs []GroupInput, build, runtime, secrets map[string]string) map[string]map[string]GroupInput {
	out := map[string]map[string]GroupInput{"build": {}, "runtime": {}}
	for _, v := range inputs {
		for _, scope := range []string{"build", "runtime"} {
			if v.Scope == "" || v.Scope == scope {
				out[scope][v.Name] = v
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

func (v GroupSnapshot) Redactions() map[string]string {
	out := map[string]string{}
	for name, value := range v.Build {
		out["build:"+name] = value
	}
	for name, value := range v.Runtime {
		out["runtime:"+name] = value
	}
	return out
}

func SealGroupSnapshot(inputs []GroupInput, environment, workspace string, build, runtime, secrets map[string]string, cipherForSnapshot func() (cipher.AEAD, error)) ([]byte, error) {
	effective := resolveGroupInputs(inputs, build, runtime, secrets)
	if len(effective["build"])+len(effective["runtime"]) == 0 {
		return nil, nil
	}
	box, err := cipherForSnapshot()
	if err != nil {
		return nil, err
	}
	values := GroupSnapshot{Build: map[string]string{}, Runtime: map[string]string{}}
	digests := map[string]string{}
	for scope, items := range effective {
		for key, item := range items {
			value, err := OpenValue(box, item.AAD(environment), item.Ciphertext)
			if err != nil {
				return nil, err
			}
			if scope == "build" {
				values.Build[key] = string(value)
				digests[key] = fmt.Sprintf("%x", sha256.Sum256(item.Ciphertext))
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
	secrets[GroupSnapshotMarker] = fmt.Sprintf("%x", sha256.Sum256(hash))
	return SealValue(box, "env-deployment:"+workspace, raw), nil
}

func OpenGroupSnapshot(box cipher.AEAD, workspace string, sealed []byte) (GroupSnapshot, error) {
	raw, err := OpenValue(box, "env-deployment:"+workspace, sealed)
	var values GroupSnapshot
	if err != nil || json.Unmarshal(raw, &values) != nil {
		return GroupSnapshot{}, errors.New("environment group snapshot could not be decrypted")
	}
	return values, nil
}

type GroupVariableView struct {
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	GroupID    string `json:"group_id,omitempty"`
	Group      string `json:"group,omitempty"`
	Overridden bool   `json:"overridden"`
}

func ReadGroupVariables(inputs []GroupInput, explicit map[string]map[string]string, secrets map[string]string) []GroupVariableView {
	out := []GroupVariableView{}
	effective := resolveGroupInputs(inputs, explicit["build"], explicit["runtime"], secrets)
	for _, v := range inputs {
		for _, scope := range []string{"build", "runtime"} {
			if v.Scope != "" && v.Scope != scope {
				continue
			}
			winner, ok := effective[scope][v.Name]
			out = append(out, GroupVariableView{v.Name, scope, v.GroupID, v.GroupName, !ok || winner.GroupID != v.GroupID})
		}
	}
	return out
}
