package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

const (
	slowdownBaselineSize = 5
	slowdownBaselineMin  = 3
)

const (
	stageSource   = "Source preparation"
	stageBuild    = "Build & test"
	stageArtifact = "Load retained artifact"
	stagePrepare  = "Prepare reused outputs"
	stageStartup  = "Startup & readiness"
	stageStatic   = "Static activation checks"
	stageCompose  = "Pull & build Compose images"
	stageApply    = "Apply Compose & wait"
	stageAgent    = "Agent execution"
)

func deploymentStageHeading(stage string) string {
	return "--- " + stage + " ---"
}

type deploymentStageTimer struct {
	server    *Server
	releaseID string
	log       *deployment.LogWriter
	started   time.Time
	timings   []store.DeploymentStageTiming
}

func (a *Server) deploymentTimer(job Record, log *deployment.LogWriter) *deploymentStageTimer {
	return &deploymentStageTimer{server: a, releaseID: job.ID, log: log}
}

func timingOutputProfile(path string, outputs []store.ArtifactOutput) string {
	parts := make([]string, 0, len(outputs))
	for _, output := range outputs {
		part, _ := json.Marshal([3]string{output.LogicalKey, output.Kind, output.BuildType})
		parts = append(parts, string(part))
	}
	slices.Sort(parts)
	return path + "\n" + strings.Join(parts, "\n")
}

func (t *deploymentStageTimer) start(stage string) {
	t.stop()
	timing := store.DeploymentStageTiming{Stage: stage}
	var offset int
	if err := t.server.appendDeploymentLogAt(t.releaseID, "", "\n"+deploymentStageHeading(stage)+"\n", &offset); err == nil {
		offset++
		timing.LogOffset = &offset
	}
	t.timings = append(t.timings, timing)
	t.started = time.Now()
}

func (t *deploymentStageTimer) stop() {
	if !t.started.IsZero() {
		duration := time.Since(t.started).Milliseconds()
		t.timings[len(t.timings)-1].DurationMS = &duration
		t.started = time.Time{}
	}
	_ = t.log.Flush()
}

func deploymentTimingProfile(job Record, path string) string {
	profile := sha256.Sum256([]byte(path + "\n" + buildCompatibility(job)))
	return fmt.Sprintf("%x", profile)
}

func (t *deploymentStageTimer) activating(job Record, path string) error {
	t.stop()
	return t.server.store.Tx(func(tx *store.Tx) error {
		return t.saveActivation(tx, job, path)
	})
}

func (t *deploymentStageTimer) saveActivation(tx *store.Tx, job Record, path string) error {
	profile := deploymentTimingProfile(job, path)
	if err := tx.SetDeploymentState(job.ID, []string{"starting"}, "activating", ""); err != nil {
		return err
	}
	release, err := tx.Get(job.ID)
	if err != nil {
		return err
	}
	release.Status = "activating"
	release.DeploymentTimings = t.timings
	release.DeploymentTimingProfile = profile
	return tx.Save(release)
}

type deploymentSlowdown struct {
	Status     string         `json:"status"`
	SampleSize int            `json:"sample_size,omitempty"`
	Slowest    *stageSlowdown `json:"slowest,omitempty"`
}

type stageSlowdown struct {
	Stage      string  `json:"stage"`
	ActualMS   float64 `json:"actual_ms"`
	MedianMS   float64 `json:"median_ms"`
	ExtraMS    float64 `json:"extra_ms"`
	LogLine    *int    `json:"log_line,omitempty"`
	LogHeading string  `json:"log_heading,omitempty"`
}

func completeStageTimings(timings []store.DeploymentStageTiming) bool {
	if len(timings) == 0 {
		return false
	}
	for _, stage := range timings {
		if stage.Stage == "" || stage.DurationMS == nil || *stage.DurationMS < 0 {
			return false
		}
	}
	return true
}

func stageMedian(samples []float64) float64 {
	slices.Sort(samples)
	mid := len(samples) / 2
	if len(samples)%2 == 0 {
		return (samples[mid-1] + samples[mid]) / 2
	}
	return samples[mid]
}

func compareDeploymentTimings(release Record, baseline [][]store.DeploymentStageTiming) deploymentSlowdown {
	if !completeStageTimings(release.DeploymentTimings) {
		return deploymentSlowdown{Status: "missing_timings"}
	}
	selected := release.DeploymentTimings
	stageSamples := make([][]float64, len(selected))
	var totals []float64
	for _, timings := range baseline {
		if len(timings) != len(selected) || !completeStageTimings(timings) ||
			!slices.EqualFunc(timings, selected, func(a, b store.DeploymentStageTiming) bool { return a.Stage == b.Stage }) {
			continue
		}
		var total float64
		for i, stage := range timings {
			duration := float64(*stage.DurationMS)
			stageSamples[i] = append(stageSamples[i], duration)
			total += duration
		}
		totals = append(totals, total)
	}
	if len(totals) < slowdownBaselineMin {
		return deploymentSlowdown{Status: "insufficient_baseline"}
	}
	result := deploymentSlowdown{Status: "not_slower", SampleSize: len(totals)}
	var actualTotal float64
	slowest := 0
	var detail stageSlowdown
	for i, stage := range selected {
		actual := float64(*stage.DurationMS)
		actualTotal += actual
		median := stageMedian(stageSamples[i])
		if extra := actual - median; extra > detail.ExtraMS {
			slowest = i
			detail.ActualMS, detail.MedianMS, detail.ExtraMS = actual, median, extra
		}
	}
	if actualTotal <= stageMedian(totals) {
		return result
	}
	if detail.ExtraMS == 0 {
		result.Status = "no_slow_stage"
		return result
	}
	detail.Stage = selected[slowest].Stage
	if anchor := selected[slowest].LogOffset; anchor != nil {
		offset := *anchor - release.LogStart
		heading := deploymentStageHeading(detail.Stage)
		if offset >= 0 && offset < len(release.Log) && strings.HasPrefix(release.Log[offset:], heading+"\n") {
			line := strings.Count(release.Log[:offset], "\n")
			detail.LogLine, detail.LogHeading = &line, heading
		}
	}
	result.Status, result.Slowest = "slower", &detail
	return result
}

func (a *Server) deploymentSlowdownAPI(w http.ResponseWriter, r *http.Request, x *access, release Record) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	project, err := a.store.Get(release.ProjectID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && project.Kind != "projects" {
		fail(w, 404, "project not found")
		return
	}
	if err != nil {
		fail(w, 500, "could not read project")
		return
	}
	if !x.can(project, "logs.view") || !x.recordEnvironmentAllows(release, project.ID, "logs.view") {
		forbidden(w)
		return
	}
	var baseline [][]store.DeploymentStageTiming
	if release.Finished != nil && release.DeploymentTimingProfile != "" && completeStageTimings(release.DeploymentTimings) {
		err = a.store.Tx(func(tx *store.Tx) error {
			intent, err := tx.ProjectDeployment(project.ID, release.ID)
			if err != nil {
				return err
			}
			baseline, err = tx.DeploymentTimingBaseline(intent, release.DeploymentTimingProfile, slowdownBaselineSize)
			return err
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			fail(w, 500, "could not read deployment timings")
			return
		}
	} else {
		release.DeploymentTimings = nil
	}
	reply(w, 200, compareDeploymentTimings(release, baseline))
}
