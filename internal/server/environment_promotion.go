package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

var (
	errPromotionBuild     = errors.New("the artifact is incompatible with the target build configuration; deploy a new build in the target")
	errDuplicatePromotion = errors.New("promotion already requested")
)

type promotionRequest struct {
	SourceEnvironment     string `json:"source_environment_id"`
	SourceDeployment      string `json:"source_deployment_id"`
	RebuildIfIncompatible bool   `json:"rebuild_if_incompatible"`
	access                *access
	project               Record
	production            bool
	key                   string
}

func (p promotionRequest) authorize(tx *store.Tx, target store.Environment) error {
	source, err := tx.GetEnvironment(p.project.ID, p.SourceEnvironment)
	if err != nil {
		return err
	}
	if source.Kind != "persistent" || target.Kind != "persistent" ||
		source.State == "archived" || target.State == "archived" ||
		!p.access.environmentAllows(tx, p.project, source.ID, "project.view") ||
		!p.access.environmentAllows(tx, p.project, target.ID, "project.view") {
		return sql.ErrNoRows
	}
	if !p.access.environmentAllows(tx, p.project, target.ID, "deploy") ||
		target.Production && (!p.production || !p.access.environmentAllows(tx, p.project, target.ID, "environment.promote")) {
		return errEnvironmentDenied
	}
	if _, err := tx.GetDeployment(source.ID, p.SourceDeployment); err != nil {
		return err
	}
	return nil
}

func buildCompatibility(job Record) string {
	s := projectSnapshot(job)
	body, _ := json.Marshal([]any{s.Strategy, s.RootDir, s.BuildType, s.Port, s.Pipeline, s.TestCommand, s.BuildEnvHashes, job.ComposeConfig})
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

func reuseParent(tx *store.Tx, intent store.Deployment, parent string) (store.Deployment, error) {
	if intent.ParentID == nil || *intent.ParentID != parent {
		return store.Deployment{}, sql.ErrNoRows
	}
	if intent.Trigger == "promotion" {
		return tx.ProjectDeployment(intent.ProjectID, parent)
	}
	return tx.GetDeployment(intent.EnvironmentID, parent)
}

func (a *Server) environmentPromotionsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, target string) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "deploy") {
		forbidden(w)
		return
	}
	var req promotionRequest
	if decode(w, r, &req) != nil || req.SourceEnvironment == "" || req.SourceDeployment == "" || req.SourceEnvironment == target {
		reply(w, 400, map[string]string{"code": "invalid_promotion", "error": "select a deployment from a different persistent environment"})
		return
	}
	req.project, req.access, req.production = project, x, x.can(project, "environment.promote")
	if key := r.Header.Get("Idempotency-Key"); key != "" {
		if len(key) > 128 || strings.TrimSpace(key) != key {
			reply(w, 400, map[string]string{"code": "invalid_idempotency_key", "error": "invalid Idempotency-Key"})
			return
		}
		req.key = fmt.Sprintf("promotion:%x", sha256.Sum256([]byte(x.uid+"\x00"+project.Parent+"\x00"+key)))
	}
	job, err := a.enqueueProjectWith(r.Context(), project, Record{EnvironmentID: target, RedeployOf: req.SourceDeployment},
		projectDispatch{actor: x.uid, trigger: "promotion", promotion: &req})
	switch {
	case errors.Is(err, errPromotionBuild):
		reply(w, 409, map[string]string{"code": "promotion_requires_build", "error": err.Error()})
	case errors.Is(err, errArtifactMissing):
		reply(w, 409, map[string]string{"code": "artifact_missing", "error": "the source deployment has no available artifact"})
	default:
		if environmentWriteResult(w, err, nil) {
			w.Header().Set("Location", fmt.Sprintf("/api/projects/%s/environments/%s/deployments/%s", project.ID, target, job.ID))
			reply(w, 202, publicRecord(job))
		}
	}
}

type configSyncRequest struct {
	SourceEnvironment string `json:"source_environment_id"`
	SourceVersion     int64  `json:"source_version"`
	TargetVersion     int64  `json:"target_version"`
}

type configSyncChange struct {
	Phase  string  `json:"phase"`
	Name   string  `json:"name"`
	Before *string `json:"before"`
	After  string  `json:"after"`
}

func (a *Server) environmentConfigSyncAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	preview := len(path) == 3 && path[2] == "preview"
	if !preview && len(path) != 2 {
		fail(w, 404, "not found")
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "project.environment") {
		forbidden(w)
		return
	}
	var req configSyncRequest
	if decode(w, r, &req) != nil || req.SourceEnvironment == "" || req.SourceEnvironment == path[0] ||
		!preview && (req.SourceVersion < 1 || req.TargetVersion < 1) {
		reply(w, 400, map[string]string{"code": "invalid_config_sync", "error": "select a different source environment and preview configuration before applying"})
		return
	}
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	changes := []configSyncChange{}
	err := a.store.Tx(func(tx *store.Tx) error {
		target, err := tx.GetEnvironment(project.ID, path[0])
		if err != nil {
			return err
		}
		source, err := tx.GetEnvironment(project.ID, req.SourceEnvironment)
		if err != nil {
			return err
		}
		for _, env := range []store.Environment{source, target} {
			if env.Kind != "persistent" || env.State == "archived" || !x.environmentAllows(tx, project, env.ID, "project.view") {
				return sql.ErrNoRows
			}
			if !x.environmentAllows(tx, project, env.ID, "project.environment") {
				return errEnvironmentDenied
			}
		}
		if !preview && (req.SourceVersion != source.Version || req.TargetVersion != target.Version) {
			return store.ErrConflict
		}
		req.SourceVersion, req.TargetVersion = source.Version, target.Version
		src, err := tx.EnvironmentInputs(source.ID)
		if err != nil {
			return err
		}
		dst, err := tx.EnvironmentInputs(target.ID)
		if err != nil {
			return err
		}
		for _, phase := range []string{"build", "runtime"} {
			for _, name := range slices.Sorted(maps.Keys(src[phase])) {
				value := src[phase][name]
				current, exists := dst[phase][name]
				if exists && current == value {
					continue
				}
				change := configSyncChange{Phase: phase, Name: name, After: value}
				if exists {
					change.Before = &current
				}
				changes = append(changes, change)
				dst[phase][name] = value
			}
		}
		if preview || len(changes) == 0 {
			return nil
		}
		if err := tx.UpdateEnvironment(target); err != nil {
			return err
		}
		if err := tx.ReplaceEnvironmentInputs(target.ID, dst); err != nil {
			return err
		}
		req.TargetVersion++
		return writeAudit(tx, requestSession(r.Context()), x.uid, "environment.config_sync", target.ID, "system", scope,
			map[string]any{"source_environment_id": source.ID, "changes": len(changes)})
	})
	if environmentWriteResult(w, err, nil) {
		if !preview && len(changes) != 0 {
			a.publishActivity(x.uid, scope)
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
		}
		reply(w, 200, struct {
			configSyncRequest
			Changes []configSyncChange `json:"changes"`
		}{req, changes})
	}
}
