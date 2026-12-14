package server

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/pipeline"
)

const astroFailureLog = `#10 1.184 10:19:30 [build] output: "static"
#10 1.185 10:19:30 [build] directory: /app/dist/
#10 1.731 [build] Complete!
#11 ERROR: failed to calculate checksum: "/app/build": not found
Project deployment failed: docker: exit status 1`

const docsFailureLog = `#10 0.455 Built 23 documentation pages; all internal links checked.
Runtime logs:
npm error Missing script: "start"
Container failed: container has no network IP
` + verifiedStaticDistLog

func TestDiagnoseDeployment(t *testing.T) {
	for _, tc := range []struct {
		name, template, log, confidence string
		deploy                          pipeline.Deploy
		evidence                        []string
		changes                         []pipelineChange
	}{
		{"astro", "sveltekit", astroFailureLog, "high", pipeline.Deploy{Artifact: "build", Command: "node build", Image: "node:22-alpine"},
			[]string{`#10 1.184 10:19:30 [build] output: "static"`, `#10 1.185 10:19:30 [build] directory: /app/dist/`, `#11 ERROR: failed to calculate checksum: "/app/build": not found`},
			[]pipelineChange{{"deploy.artifact", "build", "dist"}, {"deploy.static", false, true}, {"deploy.command", "node build", ""}}},
		{"astro already serves static", "sveltekit", astroFailureLog, "high", pipeline.Deploy{Artifact: "build", Static: true},
			[]string{`#10 1.184 10:19:30 [build] output: "static"`, `#10 1.185 10:19:30 [build] directory: /app/dist/`, `#11 ERROR: failed to calculate checksum: "/app/build": not found`},
			[]pipelineChange{{"deploy.artifact", "build", "dist"}}},
		{"astro server output", "sveltekit", strings.Replace(astroFailureLog, `output: "static"`, `output: "server"`, 1), "high", pipeline.Deploy{Artifact: "build", Command: "node build"},
			[]string{`#10 1.185 10:19:30 [build] directory: /app/dist/`, `#11 ERROR: failed to calculate checksum: "/app/build": not found`}, nil},
		{"docs", "node", docsFailureLog, "high", pipeline.Deploy{Command: "npm start"},
			[]string{verifiedStaticDistLog, `npm error Missing script: "start"`},
			[]pipelineChange{{"deploy.artifact", "", "dist"}, {"deploy.static", false, true}, {"deploy.command", "npm start", ""}}},
		{"inconclusive", "node", "Building project\nERROR: dependency registry timed out\nProject deployment failed: exit status 1",
			"inconclusive", pipeline.Deploy{Command: "npm start"},
			[]string{"ERROR: dependency registry timed out", "Project deployment failed: exit status 1"}, nil},
		{"missing script alone", "node", "Runtime logs:\nnpm ERR! Missing script: \"start\"", "inconclusive", pipeline.Deploy{Command: "npm start"},
			[]string{`npm ERR! Missing script: "start"`}, nil},
		{"npm error during build", "node", "dist/index.html 4 kB\nnpm ERR! Missing script: \"start\"", "inconclusive",
			pipeline.Deploy{Command: "npm start"}, []string{`npm ERR! Missing script: "start"`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &pipeline.Pipeline{Build: pipeline.Build{Image: "node:22-alpine"}, Deploy: tc.deploy}
			release := Record{Status: "failed", BuildType: tc.template, RootDir: ".", Log: tc.log, Pipeline: p}
			got := diagnoseDeployment(release, release, release)
			if got.Confidence != tc.confidence || got.Explanation == "" ||
				!reflect.DeepEqual(got.Evidence, tc.evidence) || !reflect.DeepEqual(got.Changes, tc.changes) {
				t.Fatalf("unexpected diagnosis: %+v", got)
			}
		})
	}
}

func TestDiagnoseDeploymentLeavesChangedArtifactPathAsIs(t *testing.T) {
	saved := pipeline.Pipeline{Deploy: pipeline.Deploy{Artifact: "build"}}
	release := Record{BuildType: "sveltekit", Log: astroFailureLog, Pipeline: &saved}
	current := saved
	current.Deploy.Artifact = "custom-output"
	got := diagnoseDeployment(release, release, Record{BuildType: "sveltekit", Pipeline: &current})
	if len(got.Changes) != 0 || got.Confidence != "high" ||
		got.Explanation != "Astro built to dist, but the pinned SvelteKit pipeline looked for /app/build. The pipeline settings changed since this failure. Your current settings were left as is." {
		t.Fatalf("unexpected diagnosis after changing the artifact path: %+v", got)
	}
}

func TestCorrectedPipelineRejectsChangedFields(t *testing.T) {
	saved := pipeline.Pipeline{Build: pipeline.Build{Image: "node:22-alpine"}, Deploy: pipeline.Deploy{Command: "npm start"}}
	release := Record{BuildType: "node", Log: docsFailureLog, Pipeline: &saved}
	current := saved
	current.Test.Commands = []string{"npm test"}
	project := Record{BuildType: "node", Pipeline: &current}
	preview := diagnoseDeployment(release, release, project).Changes
	current.Deploy.Command = "npm run custom"
	if _, err := correctedPipeline(release, release, project, preview); !errors.Is(err, errFixChanged) {
		t.Fatalf("changed start command: %v", err)
	}
	if current.Deploy.Command != "npm run custom" {
		t.Fatal("overwrote the custom start command")
	}
	current.Deploy.Command = "npm start"
	tampered := append([]pipelineChange(nil), preview...)
	tampered[0].Proposed = "other"
	if _, err := correctedPipeline(release, release, project, tampered); !errors.Is(err, errFixChanged) {
		t.Fatalf("tampered diff: %v", err)
	}
	updated, err := correctedPipeline(release, release, project, preview)
	expected := current
	expected.Deploy.Artifact, expected.Deploy.Static, expected.Deploy.Command = "dist", true, ""
	if err != nil || updated == nil || !reflect.DeepEqual(*updated, expected) {
		t.Fatalf("unexpected pipeline: %+v (%v)", updated, err)
	}
}

func TestDeploymentDiagnosisApply(t *testing.T) {
	a := testServer(t)
	uid, err := a.createUser("fix-owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	ws := a.store.List("workspaces", uid)[0].ID
	p := &pipeline.Pipeline{Build: pipeline.Build{Image: "node:22-alpine"}, Deploy: pipeline.Deploy{Command: "npm start"}}
	project := Record{ID: "project", Kind: "projects", Owner: uid, Parent: ws, Name: "Docs", BuildType: "node", Pipeline: p}
	release := Record{ID: "release", Kind: "releases", Owner: uid, ProjectID: project.ID, BuildType: "node",
		Status: "failed", Log: docsFailureLog, Pipeline: p, ContainerReleases: []string{"built"}}
	built := Record{ID: "built", Kind: "deployments", Owner: uid, ProjectID: project.ID, ReleaseID: release.ID,
		Status: "failed", BuildType: "node", Pipeline: p}
	for _, r := range []Record{project, release, built} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	seedProduction(t, a, project.ID)
	queue := make(chan string, 10)
	deploymentChannels(a)["project:"+project.ID] = queue
	h := a.api()
	login := httptest.NewRecorder()
	h.ServeHTTP(login, httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"fix-owner","password":"password123"}`)))
	if login.Code != 200 {
		t.Fatal(login.Body.String())
	}
	request := func(method, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/releases/release/diagnosis", strings.NewReader(body))
		r.AddCookie(login.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s, want %d", method, w.Code, w.Body.String(), status)
		}
		return w.Body.Bytes()
	}
	var preview deploymentDiagnosis
	if err := json.Unmarshal(request("GET", "", 200), &preview); err != nil || !preview.CanApply || len(preview.Changes) != 3 {
		t.Fatalf("preview: %+v (%v)", preview, err)
	}
	body, err := json.Marshal(map[string][]pipelineChange{"changes": preview.Changes})
	if err != nil {
		t.Fatal(err)
	}
	update := func(command string) {
		t.Helper()
		if err := a.store.Update(project.ID, func(r *Record) {
			r.Pipeline.Deploy.Command = command
			r.Pipeline.Test.Commands = []string{"npm test"}
		}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() Record {
		t.Helper()
		r, err := a.store.Get(project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	update("npm run custom")
	request("POST", string(body), 409)
	var refreshed deploymentDiagnosis
	if err := json.Unmarshal(request("GET", "", 200), &refreshed); err != nil || refreshed.CanApply || len(refreshed.Changes) != 0 ||
		!strings.HasSuffix(refreshed.Explanation, "The pipeline settings changed since this failure. Your current settings were left as is.") ||
		strings.Contains(refreshed.Explanation, "can serve dist") {
		t.Fatalf("diagnosis after refreshing a stale preview: %+v (%v)", refreshed, err)
	}
	if got := read().Pipeline.Deploy; got.Command != "npm run custom" || got.Static || got.Artifact != "" {
		t.Fatalf("stale correction overwrote custom settings: %+v", got)
	}
	update("npm start")
	request("POST", strings.Replace(string(body), `"proposed":"dist"`, `"proposed":"other"`, 1), 409)
	request("POST", string(body), 200)
	got := read()
	if got.BuildType != "node" || !got.Pipeline.Deploy.Static || got.Pipeline.Deploy.Artifact != "dist" ||
		got.Pipeline.Deploy.Command != "" || !reflect.DeepEqual(got.Pipeline.Test.Commands, []string{"npm test"}) {
		t.Fatalf("correction did not preserve the other settings: %+v", got.Pipeline)
	}
	if len(queue) != 0 || len(a.store.List("releases", uid)) != 1 || len(a.store.List("deployments", uid)) != 1 {
		t.Fatal("applying a correction created a deployment")
	}
}
