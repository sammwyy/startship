package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

func measuredStages(durations ...int64) []store.DeploymentStageTiming {
	stages := [...]string{stageSource, stageBuild, stageStartup}
	var timings []store.DeploymentStageTiming
	for i := range durations {
		timings = append(timings, store.DeploymentStageTiming{Stage: stages[i], DurationMS: &durations[i]})
	}
	return timings
}

func TestCompareDeploymentTimings(t *testing.T) {
	baseline := [][]store.DeploymentStageTiming{
		measuredStages(450, 7000, 3000), measuredStages(500, 7500, 3500),
		measuredStages(550, 8000, 4000), measuredStages(600, 8500, 4500),
	}
	release := Record{DeploymentTimings: measuredStages(800, 27500, 4500)}
	heading := deploymentStageHeading(stageBuild)
	prefix := "Français\n"
	release.LogStart = 410
	release.Log = prefix + heading + "\nBuild output\n"
	offset := release.LogStart + len(prefix)
	release.DeploymentTimings[1].LogOffset = &offset
	got := compareDeploymentTimings(release, baseline)
	if got.Status != "slower" || got.SampleSize != 4 || got.Slowest == nil {
		t.Fatalf("comparison = %+v", got)
	}
	detail := *got.Slowest
	if detail.Stage != "Build & test" || detail.ActualMS != 27500 || detail.MedianMS != 7750 ||
		detail.ExtraMS != 19750 || detail.LogLine == nil || *detail.LogLine != 1 || detail.LogHeading != heading {
		t.Fatalf("slowest stage = %+v", detail)
	}

	release.Log = "Retained tail\n"
	release.LogStart = offset + len(heading)
	got = compareDeploymentTimings(release, baseline)
	if got.Slowest == nil || got.Slowest.LogLine != nil {
		t.Fatalf("trimmed logs should not have an anchor: %+v", got)
	}
	release.DeploymentTimings = measuredStages(0, 8500, 1000)
	if got := compareDeploymentTimings(release, baseline); got.Status != "not_slower" || got.Slowest != nil {
		t.Fatalf("a longer stage alone should not imply a slower deployment: %+v", got)
	}
	baseline[2], baseline[3] = measuredStages(1, 2), []store.DeploymentStageTiming{{}, {}, {}}
	if got := compareDeploymentTimings(release, baseline); got.Status != "insufficient_baseline" || got.Slowest != nil {
		t.Fatalf("incomplete samples should not count: %+v", got)
	}
	release.DeploymentTimings[1].DurationMS = nil
	if got := compareDeploymentTimings(release, baseline); got.Status != "missing_timings" || got.Slowest != nil {
		t.Fatalf("missing is not the same as a measured zero: %+v", got)
	}
}

func TestDeploymentSlowdownAPI(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	envs := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())
	other := decodeBody[environmentRead](t, accountRequest(t, f.h, "POST", base, `{"name":"Staging"}`, f.alice, 200).Body.Bytes())
	env := envs[0].ID
	now := time.Now().UTC()
	const selected = "slow"
	job := Record{ID: selected}
	const mode = "standard/build"
	profile := deploymentTimingProfile(job, mode)
	type run struct {
		id, environment, state, branch string
		version                        int64
		noCache                        bool
		build                          int64
	}
	runs := []run{
		{"old", env, "superseded", "main", 1, false, 0},
		{"one", env, "superseded", "main", 1, false, 6000},
		{"two", env, "superseded", "main", 1, false, 7000},
		{"three", env, "running", "main", 1, false, 8000},
		{"wrong-env", other.ID, "superseded", "main", 1, false, 90000},
		{"wrong-config", env, "superseded", "main", 2, false, 90000},
		{"wrong-branch", env, "superseded", "other", 1, false, 90000},
		{"wrong-cache", env, "superseded", "main", 1, true, 90000},
		{"wrong-path", env, "superseded", "main", 1, false, 90000},
		{"failed", env, "failed", "main", 1, false, 90000},
		{selected, env, "running", "main", 1, false, 27000},
		{"later", env, "superseded", "main", 1, false, 90000},
	}
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		for _, run := range runs {
			trigger := "manual"
			state := run.state
			var finishedAt any = now.Unix()
			switch run.id {
			case "three":
				trigger, finishedAt = "canary", nil
			case selected:
				state = "starting"
			}
			_, err := tx.InsertDeployment(store.Deployment{ID: run.id, EnvironmentID: run.environment, ProjectID: f.project.ID,
				TargetConfigVersion: run.version, Trigger: trigger, Snapshot: store.DeploymentSnapshot{SourceRef: run.branch, NoCache: run.noCache}})
			if err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE environment_deployments SET state=?, finished_at=? WHERE id=?", state, finishedAt, run.id); err != nil {
				return err
			}
			release := Record{ID: run.id, Kind: "releases", Owner: f.project.Owner, Parent: f.project.ID, ProjectID: f.project.ID,
				EnvironmentID: run.environment, Status: run.state, Created: now, Finished: &now}
			if run.build > 0 && run.id != selected {
				release.DeploymentTimings = measuredStages(500, run.build, 2000)
				release.DeploymentTimingProfile = profile
				if run.id == "wrong-path" {
					release.DeploymentTimingProfile = deploymentTimingProfile(job, "standard/redeploy")
				}
			}
			if err := tx.Save(release); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Use the same recorder and log persistence as the executor.
	log := f.a.newDeploymentLog(selected, "", "")
	timer := &deploymentStageTimer{server: f.a, releaseID: selected, log: log}
	timer.start(stageSource)
	timer.started = time.Now().Add(-500 * time.Millisecond)
	timer.start(stageBuild)
	fmt.Fprintln(log, "Build log output")
	timer.started = time.Now().Add(-27 * time.Second)
	timer.start(stageStartup)
	timer.started = time.Now().Add(-2 * time.Second)
	if err := timer.activating(job, mode); err != nil {
		t.Fatal(err)
	}

	path := "releases/" + selected + "/slowdown"
	old := accountRequest(t, f.h, "GET", "releases/old/slowdown", "", f.alice, 200)
	if got := decodeBody[deploymentSlowdown](t, old.Body.Bytes()); got.Status != "missing_timings" {
		t.Fatalf("old deployment comparison = %s", old.Body)
	}
	response := accountRequest(t, f.h, "GET", path, "", f.alice, 200)
	got := decodeBody[deploymentSlowdown](t, response.Body.Bytes())
	if got.Status != "slower" || got.SampleSize != 3 || got.Slowest == nil || got.Slowest.MedianMS != 7000 ||
		got.Slowest.ExtraMS < 20000 || got.Slowest.LogLine == nil {
		t.Fatalf("comparison = %s", response.Body)
	}
	accountRequest(t, f.h, "POST", path, "{}", f.alice, 405)
	accountRequest(t, f.h, "GET", path, "", f.bob, 404)
	f.assign(t, f.alice, f.bobID, "contributor", scopeProject, f.project.ID, 201)
	policyPath := base + "/" + env + "/access"
	policy := decodeBody[environmentAccessPolicy](t, accountRequest(t, f.h, "GET", policyPath, "", f.root, 200).Body.Bytes())
	rule := fmt.Sprintf(`{"version":%d,"denies":[{"subject_type":"user","subject_id":%q,"permission":"logs.view"}]}`, policy.Version, f.bobID)
	accountRequest(t, f.h, "PUT", policyPath, rule, f.root, 200)
	accountRequest(t, f.h, "GET", path, "", f.bob, 403)
	raw := accountRequest(t, f.h, "GET", "releases/"+selected, "", f.alice, 200).Body.String()
	if strings.Contains(raw, "deployment_timing") {
		t.Fatalf("raw timing metadata leaked to the release response: %s", raw)
	}
}
