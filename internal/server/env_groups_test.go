package server

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestEnvGroupsAPIAndEffectiveDeployment(t *testing.T) {
	f := newRBACFixture(t)
	base := "workspaces/" + f.workspace.ID + "/env-groups"
	call := func(method, path, body string, status int) []byte {
		return accountRequest(t, f.h, method, path, body, f.alice, status).Body.Bytes()
	}
	group1 := decodeBody[envGroupDetails](t, call("POST", base, `{"name":"SMTP"}`, 201))
	group2 := decodeBody[envGroupDetails](t, call("POST", base, `{"name":"Observability"}`, 201))
	call("POST", base, `{"name":"smtp"}`, 409)
	call("POST", base+"/"+group1.ID+"/import", `{"content":"KEY=first\nSAME=first\nONLY=masked-unique"}`, 200)
	call("POST", base+"/"+group2.ID+"/import", `{"content":"SAME=last\nKEY=last"}`, 200)
	if got := call("GET", base+"/"+group1.ID, "", 200); bytes.Contains(got, []byte("masked-unique")) {
		t.Fatalf("group detail exposed plaintext: %s", got)
	}
	if got := call("GET", base+"/"+group1.ID+"/variables/ONLY", "", 200); !bytes.Contains(got, []byte("masked-unique")) {
		t.Fatalf("explicit reveal did not return the selected secret: %s", got)
	}
	accountRequest(t, f.h, "GET", base+"/"+group1.ID+"/variables/ONLY", "", f.bob, 404)
	var stored []byte
	if err := f.a.store.DB.QueryRow("SELECT ciphertext FROM workspace_env_group_values WHERE group_id=? AND name='ONLY'", group1.ID).Scan(&stored); err != nil || bytes.Contains(stored, []byte("masked-unique")) {
		t.Fatalf("group value is not encrypted (%v)", err)
	}
	envs := "projects/" + f.project.ID + "/environments"
	prod := decodeBody[[]environmentRead](t, call("GET", envs, "", 200))[0]
	stage := decodeBody[environmentRead](t, call("POST", envs, `{"name":"Staging","ref_kind":"default"}`, 200))
	prodPath := envs + "/" + prod.ID
	call("PUT", prodPath+"/inputs", fmt.Sprintf(`{"version":%d,"build":{"KEY":"explicit-build"},"runtime":{"KEY":"explicit-runtime"}}`, prod.Version), 200)
	call("PUT", prodPath+"/env-groups/"+group1.ID, "", 200)
	view := decodeBody[environmentGroupView](t, call("PUT", prodPath+"/env-groups/"+group2.ID, "", 200))
	if len(view.Linked) != 2 || view.Linked[1].ID != group2.ID || len(view.Variables) != 10 || !view.Variables[0].Overridden {
		t.Fatalf("wrong group order or variable sources: %+v", view)
	}
	if got := decodeBody[envGroupDetails](t, call("GET", base+"/"+group1.ID, "", 200)); len(got.Affected) != 1 || got.Affected[0].EnvironmentID != prod.ID {
		t.Fatalf("wrong affected environments: %+v", got.Affected)
	}
	diffPath := prodPath + "/diff"
	rawDiff := call("GET", diffPath+"?target="+stage.ID, "", 200)
	rows := decodeBody[[]environmentDiffRow](t, rawDiff)
	if len(rows) != 6 || strings.Contains(string(rawDiff), "masked-unique") || rows[1].Left == nil || !rows[1].Left.Secret {
		t.Fatalf("unexpected masked diff: %s", rawDiff)
	}
	call("POST", diffPath+"/sync?target="+stage.ID, "", 200)
	if got := string(call("GET", diffPath+"?target="+stage.ID, "", 200)); strings.TrimSpace(got) != "[]" {
		t.Fatalf("sync should copy just missing values: %s", got)
	}
	job := Record{ID: randomID(), Kind: "releases", ProjectID: f.project.ID, Parent: f.project.ID}
	if err := f.a.persistProjectIntent(context.Background(), &job, projectDispatch{actor: f.aliceID}); err != nil {
		t.Fatal(err)
	}
	call("PUT", base+"/"+group2.ID+"/variables/SAME", `{"value":"after-queue"}`, 200)
	values, err := f.a.deploymentGroupValues(job)
	if err != nil {
		t.Fatal(err)
	}
	mergedBuild := mergeGroupBuild(values, job.BuildEnv)
	if want := (map[string]string{"KEY": "explicit-build", "SAME": "last", "ONLY": "masked-unique"}); !maps.Equal(mergedBuild, want) {
		t.Fatalf("effective build: %v; want %v", mergedBuild, want)
	}
	if want := (map[string]string{"KEY": "explicit-runtime", "SAME": "last", "ONLY": "masked-unique"}); !maps.Equal(withGroupRuntime(job, values).Env, want) {
		t.Fatalf("effective runtime: %v; want %v", withGroupRuntime(job, values).Env, want)
	}
	var record string
	if err := f.a.store.DB.QueryRow("SELECT body FROM records WHERE id=?", job.ID).Scan(&record); err != nil || strings.Contains(record, "masked-unique") {
		t.Fatalf("deployment record exposed a group secret (%v)", err)
	}
	call(http.MethodDelete, base+"/"+group1.ID, "", 200)
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		linked, err := envGroups(tx, f.workspace.ID, prod.ID)
		if err == nil && (len(linked) != 1 || linked[0].ID != group2.ID) {
			t.Fatalf("deleting a group did not unlink it: %v", linked)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
