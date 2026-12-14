package server

import (
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/store"
)

const (
	runtimeFailureLogHeader = "Runtime logs:"
	verifiedStaticDistLog   = "Static build output verified: /app/dist/index.html"
)

var (
	astroDistLine             = regexp.MustCompile(`\[build\]\s+directory:\s+(?:\S*/)?dist/?$`)
	astroStaticLine           = regexp.MustCompile(`\[build\]\s+output:\s+"static"$`)
	distIndexLine             = regexp.MustCompile(`(?:^|\s)(?:\./|/app/)?dist/index\.html(?:\s|$)`)
	missingBuildPath          = regexp.MustCompile(`(?i)(?:^|[\s"'=:])/app/build/?(?:/\.|["'/:\s]|$)`)
	errFixChanged             = errors.New("the pipeline or proposed fix changed; review the current settings before applying")
	errDeploymentFixForbidden = errors.New("deployment correction not permitted")
)

type pipelineChange struct {
	Field    string `json:"field"`
	Current  any    `json:"current"`
	Proposed any    `json:"proposed"`
}

type deploymentDiagnosis struct {
	Explanation string           `json:"explanation"`
	Evidence    []string         `json:"evidence"`
	Confidence  string           `json:"confidence"`
	Changes     []pipelineChange `json:"changes,omitempty"`
	CanApply    bool             `json:"can_apply"`
}

func diagnoseDeployment(release, built, project Record) deploymentDiagnosis {
	lines := strings.Split(release.Log, "\n")
	result := deploymentDiagnosis{
		Explanation: "This deployment failed, but the logs do not point to a specific pipeline correction.",
		Evidence:    []string{},
		Confidence:  "inconclusive",
	}
	var astro, astroStatic, missingPath, staticIndex, missingStart string
	inRuntimeLogs := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		switch {
		case line == runtimeFailureLogHeader:
			inRuntimeLogs = true
		case strings.HasPrefix(line, "Container failed:"):
			inRuntimeLogs = false
		case !inRuntimeLogs && astroDistLine.MatchString(line):
			astro = line
		case !inRuntimeLogs && astroStaticLine.MatchString(line):
			astroStatic = line
		case !inRuntimeLogs && distIndexLine.MatchString(line):
			staticIndex = line
		case missingPath == "" && !inRuntimeLogs && missingBuildPath.MatchString(line) &&
			(strings.Contains(lower, "not found") || strings.Contains(lower, "no such file") || strings.Contains(lower, "could not find")):
			missingPath = line
		case inRuntimeLogs && strings.HasPrefix(lower, "npm ") && strings.Contains(lower, `missing script: "start"`):
			missingStart = line
		}
	}
	if built.Pipeline != nil && release.Pipeline != nil && built.BuildType == release.BuildType &&
		filepath.Clean(built.RootDir) == filepath.Clean(release.RootDir) {
		failed := built.Pipeline.Deploy
		configured := release.Pipeline.Deploy
		var changes []pipelineChange
		var correctionHint string
		switch {
		case release.BuildType == "sveltekit" && astro != "" && missingPath != "" && failed.Artifact == "build":
			result.Explanation = "Astro built to dist, but the pinned SvelteKit pipeline looked for /app/build."
			correctionHint = "Change the artifact path to dist without switching templates."
			result.Evidence = []string{astro, missingPath}
			if astroStatic != "" {
				result.Evidence = append([]string{astroStatic}, result.Evidence...)
			}
			if configured.Artifact == failed.Artifact && configured.Static == failed.Static &&
				(failed.Static || astroStatic != "" && configured.Command == failed.Command) {
				changes = staticDistChanges(failed)
				if !failed.Static {
					correctionHint = "Serve dist as static files without switching templates or running the SvelteKit start command."
				}
			}
		case staticIndex != "" && missingStart != "" && failed.Command == "npm start" && !failed.Static:
			result.Explanation = "The build produced dist/index.html, but npm start failed because package.json has no start script."
			correctionHint = "This pipeline can serve dist directly instead."
			result.Evidence = []string{staticIndex, missingStart}
			if configured.Command == failed.Command && !configured.Static && configured.Artifact == failed.Artifact {
				changes = staticDistChanges(failed)
			}
		}
		if result.Confidence == "inconclusive" && len(result.Evidence) != 0 {
			result.Confidence = "high"
			switch {
			case len(changes) > 0 && project.Pipeline != nil && correctionSettingsChanged(project.Pipeline, built.Pipeline, changes):
				result.Explanation += " The pipeline settings changed since this failure. Your current settings were left as is."
			case canCorrectPipeline(release, project, changes):
				result.Changes = changes
				result.Explanation += " " + correctionHint
			default:
				result.Explanation += " No inline fix is available for the current pipeline settings."
			}
		}
	}
	if len(result.Evidence) == 0 {
		for i := len(lines) - 1; i >= 0 && len(result.Evidence) < 3; i-- {
			line := strings.TrimSpace(lines[i])
			lower := strings.ToLower(line)
			if strings.Contains(lower, "error") || strings.Contains(lower, "failed") ||
				strings.Contains(lower, "timed out") || strings.Contains(lower, "missing script") {
				result.Evidence = append(result.Evidence, line)
			}
		}
		if len(result.Evidence) == 0 {
			for i := len(lines) - 1; i >= 0 && len(result.Evidence) < 3; i-- {
				if line := strings.TrimSpace(lines[i]); line != "" {
					result.Evidence = append(result.Evidence, line)
				}
			}
		}
		slices.Reverse(result.Evidence)
	}
	return result
}

func staticDistChanges(failed pipeline.Deploy) []pipelineChange {
	var changes []pipelineChange
	if failed.Artifact != "dist" {
		changes = append(changes, pipelineChange{"deploy.artifact", failed.Artifact, "dist"})
	}
	if !failed.Static {
		changes = append(changes, pipelineChange{"deploy.static", false, true})
		if failed.Command != "" {
			changes = append(changes, pipelineChange{"deploy.command", failed.Command, ""})
		}
	}
	return changes
}

func canCorrectPipeline(release, project Record, changes []pipelineChange) bool {
	if len(changes) == 0 || project.Pipeline == nil || project.BuildType == "" || project.BuildType == "auto" ||
		project.BuildType != release.BuildType || filepath.Clean(project.RootDir) != filepath.Clean(release.RootDir) ||
		project.GitURL != release.GitURL || project.Branch != release.Branch || project.SourceArchiveID != release.SourceArchiveID {
		return false
	}
	current := project.Pipeline
	if servesStaticFiles(changes) {
		// The static extractor expects dist to remain under the build working directory.
		return current.Build.Dockerfile == "" && !externalEngine(current)
	}
	return true
}

func servesStaticFiles(changes []pipelineChange) bool {
	return slices.ContainsFunc(changes, func(change pipelineChange) bool { return change.Field == "deploy.static" })
}

func correctionSettingsChanged(current, failed *pipeline.Pipeline, changes []pipelineChange) bool {
	return current.Build.Engine != failed.Build.Engine || current.Build.Dockerfile != failed.Build.Dockerfile ||
		current.Deploy.Image != failed.Deploy.Image || current.Deploy.Static != failed.Deploy.Static ||
		current.Deploy.Artifact != failed.Deploy.Artifact ||
		servesStaticFiles(changes) && current.Deploy.Command != failed.Deploy.Command
}

func correctedPipeline(release, built, project Record, preview []pipelineChange) (*pipeline.Pipeline, error) {
	changes := diagnoseDeployment(release, built, project).Changes
	if len(changes) == 0 || !slices.EqualFunc(changes, preview, func(expected, provided pipelineChange) bool {
		return expected.Field == provided.Field && expected.Current == provided.Current && expected.Proposed == provided.Proposed
	}) {
		return nil, errFixChanged
	}
	p := *project.Pipeline
	for _, change := range changes {
		switch change.Field {
		case "deploy.artifact":
			p.Deploy.Artifact = change.Proposed.(string)
		case "deploy.static":
			p.Deploy.Static = change.Proposed.(bool)
		case "deploy.command":
			p.Deploy.Command = change.Proposed.(string)
		}
	}
	if err := p.Validate(); err != nil {
		return nil, errFixChanged
	}
	return &p, nil
}

type diagnosisRecords interface {
	Get(string) (Record, error)
}

func diagnosisBuild(records diagnosisRecords, release Record) (Record, error) {
	if release.PreviewID != "" || release.RedeployOf != "" || len(release.ContainerReleases) != 1 {
		return Record{}, nil
	}
	built, err := records.Get(release.ContainerReleases[0])
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, nil
	}
	if err != nil {
		return Record{}, err
	}
	if built.Kind != "deployments" || built.ReleaseID != release.ID || built.ProjectID != release.ProjectID || built.Status != "failed" {
		return Record{}, nil
	}
	return built, nil
}

func (a *Server) deploymentDiagnosisAPI(w http.ResponseWriter, r *http.Request, x *access, uid string, release Record) {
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
	if release.Status != "failed" {
		fail(w, 409, "only failed deployments can be diagnosed")
		return
	}
	canEdit := x.canProduction(project, "project.settings") &&
		x.recordEnvironmentAllows(release, project.ID, "project.settings")
	switch r.Method {
	case http.MethodGet:
		built, err := diagnosisBuild(a.store, release)
		if err != nil {
			fail(w, 500, "could not read deployment")
			return
		}
		diagnosis := diagnoseDeployment(release, built, project)
		diagnosis.CanApply = canEdit && len(diagnosis.Changes) != 0
		reply(w, 200, diagnosis)
	case http.MethodPost:
		if !canEdit {
			forbidden(w)
			return
		}
		var input struct {
			Changes []pipelineChange `json:"changes"`
		}
		if decodeMutationBody(w, r, &input) != nil || len(input.Changes) == 0 {
			fail(w, 400, "provide the previewed pipeline changes")
			return
		}
		a.transferMu.Lock()
		defer a.transferMu.Unlock()
		x = a.accessFor(requestSession(r.Context()))
		project, err = a.store.Get(project.ID)
		if err != nil || !x.can(project, "project.view") || !x.can(project, "logs.view") || !x.can(project, "project.settings") {
			forbidden(w)
			return
		}
		var scope activityScope
		err = a.store.Tx(func(tx *store.Tx) error {
			current, err := tx.Get(project.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return errFixChanged
			}
			if err != nil {
				return err
			}
			if current.Kind != "projects" || current.Owner != project.Owner || projectWorkspace(current) != projectWorkspace(project) ||
				!x.environmentAllows(tx, current, "", "project.settings") ||
				!x.environmentAllows(tx, current, recordEnvironmentID(release), "logs.view") ||
				!x.environmentAllows(tx, current, recordEnvironmentID(release), "project.settings") {
				return errDeploymentFixForbidden
			}
			failed, err := tx.Get(release.ID)
			if errors.Is(err, sql.ErrNoRows) || err == nil &&
				(failed.Kind != "releases" || failed.Status != "failed" || failed.ProjectID != current.ID ||
					recordEnvironmentID(failed) != recordEnvironmentID(release)) {
				return errFixChanged
			}
			if err != nil {
				return err
			}
			built, err := diagnosisBuild(tx, failed)
			if err != nil {
				return err
			}
			current.Pipeline, err = correctedPipeline(failed, built, current, input.Changes)
			if err != nil {
				return err
			}
			if err := tx.Save(current); err != nil {
				return err
			}
			scope = activityScope{kind: scopeProject, id: current.ID, workspace: current.Parent}
			return writeAudit(tx, requestSession(r.Context()), uid, "project.update", current.Name, "system", scope,
				map[string]string{"id": current.ID, "deployment_id": failed.ID})
		})
		switch {
		case errors.Is(err, errDeploymentFixForbidden):
			forbidden(w)
		case errors.Is(err, errFixChanged):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "could not save pipeline correction")
		default:
			a.publishActivity(uid, scope)
			reply(w, 200, map[string]bool{"applied": true})
		}
	default:
		fail(w, 405, "method not allowed")
	}
}
