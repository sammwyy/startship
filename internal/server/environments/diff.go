package environments

import (
	"crypto/cipher"
	"maps"
	"slices"
)

type Value struct {
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type DiffRow struct {
	Name   string `json:"name"`
	Scope  string `json:"scope"`
	Left   *Value `json:"left"`
	Right  *Value `json:"right"`
	Status string `json:"status"`
}

func maskDiffSide(v Value, ok, secret bool) *Value {
	if !ok {
		return nil
	}
	if secret {
		v.Value, v.Secret = "", true
	}
	return &v
}

func CompareValues(left, right map[string]map[string]Value) []DiffRow {
	out := []DiffRow{}
	for _, scope := range []string{"build", "runtime"} {
		keys := map[string]bool{}
		for k := range left[scope] {
			keys[k] = true
		}
		for k := range right[scope] {
			keys[k] = true
		}
		for _, name := range slices.Sorted(maps.Keys(keys)) {
			l, lok := left[scope][name]
			r, rok := right[scope][name]
			status := "different"
			switch {
			case !lok:
				status = "missing_left"
			case !rok:
				status = "missing_right"
			case l.Value == r.Value:
				continue
			}
			secret := l.Secret || r.Secret
			out = append(out, DiffRow{name, scope, maskDiffSide(l, lok, secret), maskDiffSide(r, rok, secret), status})
		}
	}
	return out
}

func EffectiveValues(explicit map[string]map[string]string, secrets map[string]string, inputs []GroupInput, environment string, box cipher.AEAD, readSecret func(string) ([]byte, error)) (map[string]map[string]Value, error) {
	out := map[string]map[string]Value{"build": {}, "runtime": {}}
	for scope, vars := range explicit {
		for name, value := range vars {
			out[scope][name] = Value{Value: value}
		}
	}
	for scope, vars := range resolveGroupInputs(inputs, explicit["build"], explicit["runtime"], secrets) {
		for name, v := range vars {
			plain, err := OpenValue(box, v.AAD(environment), v.Ciphertext)
			if err != nil {
				return nil, err
			}
			out[scope][name] = Value{Value: string(plain), Secret: true}
		}
	}
	for name, id := range secrets {
		sealed, err := readSecret(id)
		if err != nil {
			return nil, err
		}
		plain, err := OpenValue(box, SecretAAD(environment, name, id), sealed)
		if err != nil {
			return nil, err
		}
		out["runtime"][name] = Value{Value: string(plain), Secret: true}
	}
	return out, nil
}
