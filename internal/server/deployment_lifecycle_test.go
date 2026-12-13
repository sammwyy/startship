package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

func TestConfigSyncPreviewAndVersionFence(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	call := func(method, suffix, body string, status int) []byte {
		t.Helper()
		return accountRequest(t, f.h, method, base+suffix, body, f.alice, status).Body.Bytes()
	}
	prod := decodeBody[[]environmentRead](t, call("GET", "", "", 200))[0]
	stage := decodeBody[environmentRead](t, call("POST", "", `{"name":"Stage","auto_deploy":true}`, 200))
	call("PUT", "/"+stage.ID+"/inputs", `{"version":1,"build":{"BUILD":"common"},"runtime":{"LABEL":"stage"}}`, 200)
	call("PUT", "/"+stage.ID+"/secrets/PASSWORD", `{"value":"never-copy-this"}`, 200)
	call("PUT", "/"+prod.ID+"/inputs", `{"version":1,"runtime":{"LABEL":"prod","KEEP":"destination"}}`, 200)
	path := "/" + prod.ID + "/config-sync"
	body := fmt.Sprintf(`{"source_environment_id":%q}`, stage.ID)
	type diff struct {
		configSyncRequest
		Changes []configSyncChange `json:"changes"`
	}
	raw := call("POST", path+"/preview", body, 200)
	preview := decodeBody[diff](t, raw)
	if strings.Contains(string(raw), "PASSWORD") || strings.Contains(string(raw), "never-copy-this") ||
		len(preview.Changes) != 2 || preview.Changes[1].Before == nil || *preview.Changes[1].Before != "prod" {
		t.Fatalf("config diff: %s", raw)
	}
	if current := call("GET", "/"+prod.ID+"/inputs", "", 200); strings.Contains(string(current), "stage") {
		t.Fatalf("preview wrote variables: %s", current)
	}
	apply := fmt.Sprintf(`{"source_environment_id":%q,"source_version":%d,"target_version":%d}`, stage.ID, preview.SourceVersion, preview.TargetVersion)
	call("POST", path, apply, 200)
	call("POST", path, apply, 409)
	if current := call("GET", "/"+prod.ID+"/inputs", "", 200); !strings.Contains(string(current), "stage") || !strings.Contains(string(current), "destination") {
		t.Fatalf("config apply: %s", current)
	}
}

func TestHookSnapshotAndInterruptedRunRequireDecision(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	call := func(method, suffix, body string, status int) []byte {
		t.Helper()
		return accountRequest(t, f.h, method, base+suffix, body, f.alice, status).Body.Bytes()
	}
	env := decodeBody[[]environmentRead](t, call("GET", "", "", 200))[0]
	path := "/" + env.ID
	call("PUT", path+"/hooks", `{"version":1,"hooks":[{"name":"Check","phase":"release","ordinal":1,"argv":["/bin/true"],"timeout_seconds":30}]}`, 200)
	job := Record{ID: randomID(), ProjectID: f.project.ID, Owner: f.project.Owner, Kind: "releases", Parent: f.project.ID, Status: "queued"}
	if err := f.a.persistProjectIntent(context.Background(), &job, projectDispatch{}); err != nil {
		t.Fatal(err)
	}
	call("PUT", path+"/hooks", `{"version":2,"hooks":[]}`, 200)
	if _, err := f.a.startProjectIntent(job); err != nil {
		t.Fatal(err)
	}
	runsPath := path + "/deployments/" + job.ID + "/hook-runs"
	runs := decodeBody[[]store.HookRun](t, call("GET", runsPath, "", 200))
	if len(runs) != 1 || runs[0].Spec.Name != "Check" || len(runs[0].Spec.Argv) != 0 {
		t.Fatalf("hook snapshot leaked argv or was not frozen: %+v", runs)
	}
	run := runs[0]
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		if err := deployment.TransitionIntent(tx, job.ID, []string{"building"}, "release", ""); err != nil {
			return err
		}
		if err := tx.StartHookRun(run.ID); err != nil {
			return err
		}
		return restoreInterruptedHooks(tx, map[string]bool{run.ID: false})
	}); err != nil {
		t.Fatal(err)
	}
	if d, err := f.a.store.Get(job.ID); err != nil || d.Status != "unknown" {
		t.Fatalf("interrupted hook deployment: %+v %v", d, err)
	}
	call("POST", runsPath+"/"+run.ID+"/retry", `{"confirm":true}`, 409)
	call("POST", runsPath+"/"+run.ID+"/resolve", `{"confirm":true,"decision":"abandon"}`, 409)
	if err := f.a.persistProjectIntent(context.Background(), &Record{ProjectID: f.project.ID, ID: randomID()}, projectDispatch{}); err != store.ErrConflict {
		t.Fatalf("uncertain deployment should fence new work: %v", err)
	}
}
