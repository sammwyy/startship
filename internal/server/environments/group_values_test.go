package environments

import (
	"crypto/aes"
	"crypto/cipher"
	"testing"
)

func TestGroupSnapshotPrecedence(t *testing.T) {
	block, err := aes.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []GroupInput{
		{Name: "VAR", GroupID: "first"},
		{Name: "VAR", GroupID: "last"},
		{Name: "VAR", Scope: "runtime"},
		{Name: "EXPLICIT", GroupID: "last"},
	}
	for i, plain := range []string{"first", "last", "copied", "group"} {
		inputs[i].Ciphertext = SealValue(box, inputs[i].AAD("env"), []byte(plain))
	}
	secrets := map[string]string{"EXPLICIT": "version"}
	explicit := map[string]string{"EXPLICIT": "override"}
	sealed, err := SealGroupSnapshot(inputs, "env", "ws", explicit, nil, secrets, func() (cipher.AEAD, error) {
		return box, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := OpenGroupSnapshot(box, "ws", sealed)
	if err != nil || snapshot.Build["VAR"] != "last" || snapshot.Runtime["VAR"] != "copied" ||
		len(snapshot.Build) != 1 || len(snapshot.Runtime) != 1 || secrets[GroupSnapshotMarker] == "" {
		t.Fatalf("unexpected snapshot: %+v, %v", snapshot, err)
	}
}

func TestCompareValuesMasksBothSidesIfEitherIsSecret(t *testing.T) {
	left := map[string]map[string]Value{"runtime": {"VAR": {Value: "secret", Secret: true}}}
	right := map[string]map[string]Value{"runtime": {"VAR": {Value: "plain"}}}
	diff := CompareValues(left, right)
	if len(diff) != 1 || diff[0].Status != "different" ||
		*diff[0].Left != (Value{Secret: true}) || *diff[0].Right != (Value{Secret: true}) {
		t.Fatalf("unexpected diff: %+v", diff)
	}
}
