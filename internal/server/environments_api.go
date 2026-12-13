package server

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

type environmentRead struct {
	ID          string                  `json:"id"`
	ProjectID   string                  `json:"project_id"`
	WorkspaceID string                  `json:"workspace_id"`
	Name        string                  `json:"name"`
	Kind        string                  `json:"kind"`
	Production  bool                    `json:"production"`
	AutoDeploy  bool                    `json:"auto_deploy"`
	RefKind     string                  `json:"ref_kind"`
	SourceRef   *string                 `json:"source_ref"`
	Version     int64                   `json:"version"`
	State       string                  `json:"state"`
	CreatedAt   int64                   `json:"created_at"`
	ExpiresAt   *int64                  `json:"expires_at"`
	Limits      store.EnvironmentLimits `json:"limits"`
	TrafficView bool                    `json:"traffic_view"`
	Maintenance maintenanceRead         `json:"maintenance"`
}

func readEnvironment(e store.Environment, trafficView, manage bool) environmentRead {
	var limits store.EnvironmentLimits
	_ = json.Unmarshal([]byte(e.Limits), &limits)
	return environmentRead{e.ID, e.ProjectID, e.WorkspaceID, e.Name, e.Kind, e.Production, e.AutoDeploy,
		e.RefKind, e.SourceRef, e.Version, e.State, e.CreatedAt, e.ExpiresAt, limits, trafficView, readMaintenance(e, manage)}
}

type outputRead struct {
	ID          string                 `json:"id"`
	LogicalKey  string                 `json:"logical_key"`
	Replica     int                    `json:"replica"`
	Kind        string                 `json:"kind"`
	RuntimeID   *string                `json:"runtime_id"`
	ImageDigest *string                `json:"image_digest"`
	Health      string                 `json:"health"`
	Endpoints   []store.OutputEndpoint `json:"endpoints"`
}

type deploymentRead struct {
	ID            string       `json:"id"`
	EnvironmentID string       `json:"environment_id"`
	ArtifactID    *string      `json:"artifact_id"`
	ParentID      *string      `json:"parent_id"`
	State         string       `json:"state"`
	Trigger       string       `json:"trigger"`
	ErrorCode     *string      `json:"error_code"`
	Generation    int64        `json:"generation"`
	Active        bool         `json:"active"`
	CreatedAt     int64        `json:"created_at"`
	FinishedAt    *int64       `json:"finished_at"`
	Outputs       []outputRead `json:"outputs"`
}

type snapshotRead struct {
	SourceRevision string   `json:"source_revision"`
	SourceRef      string   `json:"source_ref"`
	Strategy       string   `json:"strategy"`
	RootDir        string   `json:"root_dir"`
	BuildType      string   `json:"build_type"`
	Port           int      `json:"port"`
	NoCache        bool     `json:"no_cache"`
	EnvNames       []string `json:"env_names"`
}

type deploymentDetailRead struct {
	deploymentRead
	Snapshot         snapshotRead            `json:"snapshot"`
	ArtifactManifest *store.ArtifactManifest `json:"artifact_manifest"`
}

type deploymentPage struct {
	Deployments []deploymentRead `json:"deployments"`
	NextCursor  string           `json:"next_cursor,omitempty"`
}

func readDeployment(tx *store.Tx, d store.Deployment, activeID string) (deploymentRead, error) {
	outputs, err := tx.DeploymentOutputs(d.ID)
	if err != nil {
		return deploymentRead{}, err
	}
	views := make([]outputRead, 0, len(outputs))
	for _, o := range outputs {
		views = append(views, outputRead{o.ID, o.LogicalKey, o.Replica, o.Kind, o.RuntimeID, o.ImageDigest, o.Health, o.Endpoints})
	}
	return deploymentRead{d.ID, d.EnvironmentID, d.ArtifactID, d.ParentID, d.State, d.Trigger, d.ErrorCode,
		d.Generation, d.ID == activeID, d.CreatedAt, d.FinishedAt, views}, nil
}

func deploymentPagination(r *http.Request) (int, *store.DeploymentCursor, error) {
	query := r.URL.Query()
	limit := 25
	if query.Has("limit") {
		var err error
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return 0, nil, errors.New("limit must be an integer from 1 to 100")
		}
	}
	if cursor := query.Get("cursor"); cursor != "" {
		if len(cursor) <= 256 {
			raw, err := base64.RawURLEncoding.DecodeString(cursor)
			if err == nil {
				stamp, id, ok := strings.Cut(string(raw), ":")
				createdAt, err := strconv.ParseInt(stamp, 10, 64)
				if ok && id != "" && err == nil {
					return limit, &store.DeploymentCursor{CreatedAt: createdAt, ID: id}, nil
				}
			}
		}
		return 0, nil, errors.New("invalid deployment cursor")
	}
	return limit, nil, nil
}

func (a *Server) projectEnvironmentsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	if !x.can(project, "project.view") {
		forbidden(w)
		return
	}
	if len(path) >= 2 && path[1] == "env-groups" {
		a.environmentEnvGroupsAPI(w, r, x, project, path)
		return
	}
	if len(path) >= 2 && path[1] == "diff" {
		a.environmentDiffAPI(w, r, x, project, path)
		return
	}
	if len(path) == 2 && path[1] == "access" {
		a.environmentAccessAPI(w, r, x, project, path[0])
		return
	}
	if len(path) == 2 && path[1] == "inputs" {
		a.environmentInputsAPI(w, r, x, project, path[0])
		return
	}
	if len(path) >= 2 && path[1] == "secrets" {
		a.environmentSecretsAPI(w, r, x, project, path)
		return
	}
	if len(path) >= 2 && path[1] == "service-bindings" {
		a.environmentBindingsAPI(w, r, x, project, path)
		return
	}
	if len(path) == 2 && path[1] == "promotions" {
		a.environmentPromotionsAPI(w, r, x, project, path[0])
		return
	}
	if len(path) >= 2 && path[1] == "config-sync" {
		a.environmentConfigSyncAPI(w, r, x, project, path)
		return
	}
	if len(path) >= 2 && len(path) <= 4 && path[1] == "requests" {
		a.environmentRequestsAPI(w, r, x, project, path)
		return
	}
	if len(path) == 2 && path[1] == "limits" {
		a.environmentLimitsAPI(w, r, x, project, path[0])
		return
	}
	if len(path) == 2 && path[1] == "maintenance" {
		a.environmentMaintenanceAPI(w, r, x, project, path[0])
		return
	}
	if len(path) >= 2 && path[1] == "canary" {
		a.canaryAPI(w, r, x, project, path)
		return
	}
	if len(path) >= 2 && path[1] == "routing-rules" {
		a.environmentRoutingRulesAPI(w, r, x, project, path)
		return
	}
	if len(path) == 2 && path[1] == "protection" {
		a.protectionAPI(w, r, x, project, path[0], false)
		return
	}
	if len(path) == 2 && path[1] == "hooks" {
		a.environmentHooksAPI(w, r, x, project, path[0])
		return
	}
	if len(path) >= 4 && path[1] == "deployments" && path[3] == "hook-runs" {
		a.environmentHookRunsAPI(w, r, x, project, path)
		return
	}
	if r.Method != http.MethodGet {
		a.mutateEnvironmentAPI(w, r, x, project, path)
		return
	}
	if len(path) > 4 || len(path) >= 2 && path[1] != "deployments" || len(path) == 4 && path[3] != "outputs" {
		fail(w, 404, "not found")
		return
	}
	var result any
	var badRequest error
	traffic := x.can(project, "traffic.view")
	manage := x.can(project, "environments.manage")
	err := a.store.Tx(func(tx *store.Tx) error {
		current, err := tx.Get(project.ID)
		if err != nil {
			return err
		}
		if current.Kind != "projects" || current.Parent != project.Parent || current.Owner != project.Owner {
			return sql.ErrNoRows
		}
		if len(path) == 0 {
			envs, err := tx.EnvironmentsForProject(project.ID)
			if err != nil {
				return err
			}
			views := make([]environmentRead, 0, len(envs))
			for _, e := range envs {
				if x.environmentAllows(tx, project, e.ID, "project.view") {
					views = append(views, readEnvironment(e, traffic && x.environmentAllows(tx, project, e.ID, "traffic.view"), manage && x.environmentAllows(tx, project, e.ID, "environments.manage")))
				}
			}
			result = views
			return nil
		}
		env, err := tx.GetEnvironment(project.ID, path[0])
		if err != nil {
			return err
		}
		if !x.environmentAllows(tx, project, env.ID, "project.view") {
			return sql.ErrNoRows
		}
		if env.State == "archived" && len(path) == 1 {
			return sql.ErrNoRows
		}
		if len(path) == 1 {
			result = readEnvironment(env, traffic && x.environmentAllows(tx, project, env.ID, "traffic.view"), manage && x.environmentAllows(tx, project, env.ID, "environments.manage"))
			return nil
		}
		active, err := tx.ActiveDeployment(env.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if len(path) >= 3 {
			d, err := tx.GetDeployment(env.ID, path[2])
			if err != nil {
				return err
			}
			view, err := readDeployment(tx, d, active.ID)
			if err != nil {
				return err
			}
			if len(path) == 4 {
				result = view.Outputs
				return nil
			}
			s := d.Snapshot
			detail := deploymentDetailRead{deploymentRead: view,
				Snapshot: snapshotRead{s.SourceRevision, s.SourceRef, s.Strategy, s.RootDir, s.BuildType, s.Port, s.NoCache, slices.Sorted(maps.Keys(s.EnvHashes))}}
			if d.ArtifactID != nil {
				artifact, err := tx.GetArtifact(project.ID, *d.ArtifactID)
				if err != nil {
					return err
				}
				detail.ArtifactManifest = &artifact.Manifest
			}
			result = detail
			return nil
		}
		limit, cursor, err := deploymentPagination(r)
		if err != nil {
			badRequest = err
			return err
		}
		deployments, err := tx.ListDeployments(env.ID, limit, cursor)
		if err != nil {
			return err
		}
		page := deploymentPage{Deployments: make([]deploymentRead, 0, len(deployments))}
		for _, d := range deployments {
			view, err := readDeployment(tx, d, active.ID)
			if err != nil {
				return err
			}
			page.Deployments = append(page.Deployments, view)
		}
		if len(deployments) == limit {
			last := deployments[limit-1]
			next, err := tx.ListDeployments(env.ID, 1, &store.DeploymentCursor{CreatedAt: last.CreatedAt, ID: last.ID})
			if err != nil {
				return err
			}
			if len(next) > 0 {
				page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.CreatedAt, 10) + ":" + last.ID))
			}
		}
		result = page
		return nil
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not found")
	case badRequest != nil:
		fail(w, 400, badRequest.Error())
	case err != nil:
		fail(w, 500, "could not read project environments or deployments")
	default:
		reply(w, 200, result)
	}
}
