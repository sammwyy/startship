package server

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/sammwyy/startship/internal/store"
)

type rollbackEnvironmentInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Production bool   `json:"production"`
	State      string `json:"state"`
	Strategy   string `json:"strategy"`
}

type rollbackOutputSummary struct {
	LogicalKey string `json:"logical_key"`
	Kind       string `json:"kind"`
	BuildType  string `json:"build_type,omitempty"`
	Port       int    `json:"port,omitempty"`
}

type rollbackReleaseSummary struct {
	ID             string                  `json:"id"`
	State          string                  `json:"state"`
	CreatedAt      int64                   `json:"created_at"`
	FinishedAt     *int64                  `json:"finished_at,omitempty"`
	SourceRevision string                  `json:"source_revision,omitempty"`
	SourceRef      string                  `json:"source_ref,omitempty"`
	Strategy       string                  `json:"strategy,omitempty"`
	BuildType      string                  `json:"build_type,omitempty"`
	RootDir        string                  `json:"root_dir,omitempty"`
	Port           int                     `json:"port,omitempty"`
	Trigger        string                  `json:"trigger,omitempty"`
	ParentID       *string                 `json:"parent_id,omitempty"`
	OutputCount    int                     `json:"output_count"`
	Outputs        []rollbackOutputSummary `json:"outputs"`
	Limits         store.EnvironmentLimits `json:"limits"`
}

type rollbackKeyDiff struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

type rollbackChangesSummary struct {
	ReusesArtifact          bool             `json:"reuses_artifact"`
	LimitsChanged           bool             `json:"limits_changed"`
	ConfigAuthorized        bool             `json:"config_authorized"`
	EnvDiff                 *rollbackKeyDiff `json:"env_diff,omitempty"`
	SecretDiff              *rollbackKeyDiff `json:"secret_diff,omitempty"`
	BuildEnvChangedCount    int              `json:"build_env_changed_count,omitempty"`
	EnvGroupSnapshotChanged bool             `json:"env_group_snapshot_changed,omitempty"`
	BindingsDiff            *rollbackKeyDiff `json:"bindings_diff,omitempty"`
	MissingBindings         []string         `json:"missing_bindings,omitempty"`
}

type rollbackVolumeInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
	SizeBytes int64  `json:"size_bytes"`
}

type rollbackServiceInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Alias  string `json:"alias"`
	Scope  string `json:"scope"`
}

type rollbackHookInfo struct {
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

type rollbackStaysCurrent struct {
	Volumes                []rollbackVolumeInfo  `json:"volumes"`
	ComposeVolumesRetained bool                  `json:"compose_volumes_retained"`
	Services               []rollbackServiceInfo `json:"services"`
	RouteCount             int                   `json:"route_count"`
	HooksAuthorized        bool                  `json:"hooks_authorized"`
	RollbackHooks          []rollbackHookInfo    `json:"rollback_hooks,omitempty"`
	SkippedHookCount       int                   `json:"skipped_hook_count,omitempty"`
}

type rollbackPreviewResponse struct {
	Environment  rollbackEnvironmentInfo `json:"environment"`
	Live         *rollbackReleaseSummary `json:"live"`
	Target       rollbackReleaseSummary  `json:"target"`
	LatestFailed *rollbackReleaseSummary `json:"latest_failed,omitempty"`
	SameAsLive   bool                    `json:"same_as_live"`
	CanRollback  bool                    `json:"can_rollback"`
	Blockers     []string                `json:"blockers"`
	Changes      rollbackChangesSummary  `json:"changes"`
	StaysCurrent rollbackStaysCurrent    `json:"stays_current"`
}

func (a *Server) environmentRollbackPreviewAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, envID, deploymentID string) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "deploy") {
		forbidden(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	var (
		res             rollbackPreviewResponse
		env             store.Environment
		target          store.Deployment
		live            *store.Deployment
		targetRecord    Record
		liveRecord      Record
		hasTargetRecord bool
		hasLiveRecord   bool
		configAuth      bool
		hooksAuth       bool
	)

	err := a.store.Tx(func(tx *store.Tx) error {
		current, err := tx.Get(project.ID)
		if err != nil {
			return err
		}
		if current.Kind != "projects" || current.Parent != project.Parent || current.Owner != project.Owner {
			return sql.ErrNoRows
		}
		env, err = tx.GetEnvironment(project.ID, envID)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "project.view") {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "deploy") {
			return errEnvironmentDenied
		}

		target, err = tx.GetDeployment(env.ID, deploymentID)
		if err != nil {
			return err
		}
		if rec, err := tx.Get(target.ID); err == nil && rec.ProjectID == project.ID {
			targetRecord, hasTargetRecord = rec, true
		}

		if active, err := tx.ActiveDeployment(env.ID); err == nil {
			live = &active
			if rec, err := tx.Get(active.ID); err == nil && rec.ProjectID == project.ID {
				liveRecord, hasLiveRecord = rec, true
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		strategyKind := "standard"
		if st, err := readStrategy(tx, project.ID); err == nil && st.Kind != "" {
			strategyKind = st.Kind
		}
		if target.Snapshot.Strategy != "" {
			strategyKind = target.Snapshot.Strategy
		}

		targetSummary, err := readRollbackSummary(tx, project.ID, target)
		if err != nil {
			return err
		}

		var liveSummary *rollbackReleaseSummary
		if live != nil {
			s, err := readRollbackSummary(tx, project.ID, *live)
			if err != nil {
				return err
			}
			liveSummary = &s
		}

		var latestFailed *rollbackReleaseSummary
		if recent, err := tx.ListDeployments(env.ID, 1, nil); err == nil && len(recent) == 1 {
			if recent[0].State == "failed" && (live == nil || recent[0].ID != live.ID) {
				s, err := readRollbackSummary(tx, project.ID, recent[0])
				if err != nil {
					return err
				}
				latestFailed = &s
			}
		}

		blockers := []string{}
		if env.State != "enabled" {
			blockers = append(blockers, "Environment is disabled.")
		}
		if _, err := readCanary(tx, env.ID); err == nil {
			blockers = append(blockers, "A canary rollout is currently in progress.")
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		var busy bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_deployments
			WHERE environment_id=? AND state IN ('queued','building','testing','pre_deploy','release','starting','activating','unknown'))`, env.ID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			blockers = append(blockers, "Another deployment is currently in progress in this environment.")
		}

		var uncertainHook bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM deployment_hook_runs h JOIN environment_deployments d ON d.id=h.deployment_id
			WHERE d.environment_id=? AND h.state='unknown' AND h.decision='')`, env.ID).Scan(&uncertainHook); err != nil {
			return err
		}
		if uncertainHook {
			blockers = append(blockers, "Resolve the indeterminate deployment hook run before rolling back.")
		}

		artifactReady := false
		if target.ArtifactID != nil && (target.State == "running" || target.State == "superseded") {
			artifact, err := tx.GetArtifact(project.ID, *target.ArtifactID)
			if err == nil && artifact.State == "available" {
				var onAgent bool
				if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workload_placements p JOIN nodes n ON n.id=p.node_id
					WHERE p.target_kind='deployment' AND p.target_id=? AND n.kind='agent')`, target.ID).Scan(&onAgent); err != nil {
					return err
				}
				if !onAgent {
					artifactReady = true
				}
			}
		}
		if artifactReady && hasTargetRecord {
			if _, ok := targetRecord.EnvironmentSecrets[envGroupSnapshotMarker]; ok {
				var hasGroupSnapshot bool
				if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM deployment_env_group_values
					WHERE deployment_id=? AND workspace_id=?)`, target.ID, env.WorkspaceID).Scan(&hasGroupSnapshot); err != nil {
					return err
				}
				if !hasGroupSnapshot {
					artifactReady = false
				}
			}
		}
		if !artifactReady {
			blockers = append(blockers, "The selected release artifact is no longer available for rollback.")
		}

		configAuth = x.can(project, "project.environment") && x.environmentAllows(tx, project, env.ID, "project.environment")
		hooksAuth = x.can(project, "deployment_hooks.manage") && x.environmentAllows(tx, project, env.ID, "deployment_hooks.manage")

		changes := rollbackChangesSummary{
			ReusesArtifact:   true,
			LimitsChanged:    live != nil && live.Snapshot.Limits != target.Snapshot.Limits,
			ConfigAuthorized: configAuth,
		}

		if hasTargetRecord && len(targetRecord.EnvironmentBindings) > 0 {
			missing := []string{}
			for _, b := range targetRecord.EnvironmentBindings {
				var exists bool
				if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_service_bindings b JOIN services s
					ON s.id=b.service_id AND s.workspace_id=b.workspace_id
					WHERE b.id=? AND b.environment_id=? AND s.id=? AND b.alias=? AND COALESCE(json_extract(s.body,'$.node_id'),'')='')`,
					b.ID, env.ID, b.ServiceID, b.Alias).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					missing = append(missing, b.Alias)
				}
			}
			if len(missing) > 0 {
				if configAuth {
					slices.Sort(missing)
					changes.MissingBindings = missing
				}
				blockers = append(blockers, "One or more service bindings required by the selected release are no longer available.")
			}
		}

		if configAuth && live != nil {
			changes.EnvDiff = diffHashMaps(live.Snapshot.EnvHashes, target.Snapshot.EnvHashes, "")
			changes.BuildEnvChangedCount = countHashMapDiffs(live.Snapshot.BuildEnvHashes, target.Snapshot.BuildEnvHashes, envGroupSnapshotMarker)
			changes.EnvGroupSnapshotChanged = live.Snapshot.BuildEnvHashes[envGroupSnapshotMarker] != target.Snapshot.BuildEnvHashes[envGroupSnapshotMarker]
			if hasLiveRecord && hasTargetRecord {
				changes.SecretDiff = diffHashMaps(liveRecord.EnvironmentSecrets, targetRecord.EnvironmentSecrets, envGroupSnapshotMarker)
				changes.BindingsDiff = diffBindings(liveRecord.EnvironmentBindings, targetRecord.EnvironmentBindings)
			}
		}

		stays := rollbackStaysCurrent{
			Volumes:                []rollbackVolumeInfo{},
			ComposeVolumesRetained: strategyKind == "compose",
			Services:               []rollbackServiceInfo{},
			HooksAuthorized:        hooksAuth,
		}

		if hooksAuth {
			specs, err := tx.HookSpecs(env.ID)
			if err != nil {
				return err
			}
			for _, spec := range specs {
				if spec.RollbackCheck {
					stays.RollbackHooks = append(stays.RollbackHooks, rollbackHookInfo{
						Name:  spec.Name,
						Phase: spec.Phase,
					})
				} else {
					stays.SkippedHookCount++
				}
			}
		}

		routes, err := tx.List("routes", "")
		if err != nil {
			return err
		}
		for _, route := range routes {
			if route.ProjectID != project.ID || route.PreviewID != "" {
				continue
			}
			if env.Production {
				if route.EnvironmentID == "" || route.EnvironmentID == env.ID {
					stays.RouteCount++
				}
			} else if route.EnvironmentID == env.ID {
				stays.RouteCount++
			}
		}

		res = rollbackPreviewResponse{
			Environment: rollbackEnvironmentInfo{
				ID:         env.ID,
				Name:       env.Name,
				Production: env.Production,
				State:      env.State,
				Strategy:   strategyKind,
			},
			Live:         liveSummary,
			Target:       targetSummary,
			LatestFailed: latestFailed,
			SameAsLive:   live != nil && live.ID == target.ID,
			CanRollback:  len(blockers) == 0,
			Blockers:     blockers,
			Changes:      changes,
			StaysCurrent: stays,
		}
		return nil
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "environment or deployment not found")
		return
	case errors.Is(err, errEnvironmentDenied):
		forbidden(w)
		return
	case err != nil:
		fail(w, 500, "could not build rollback preview")
		return
	}

	// Populate workspace-scoped persistent storage and connected services when authorized.
	ws, wsErr := a.store.Get(project.Parent)
	if wsErr == nil && ws.Kind == "workspaces" && x.visible(ws) {
		servicesByID := map[string]Service{}
		for _, s := range listResources[Service](a, "services", ws.ID) {
			servicesByID[s.ID] = s
		}
		seenService := map[string]bool{}

		if env.Production && res.Environment.Strategy != "compose" {
			for _, v := range listResources[Volume](a, "volumes", ws.ID) {
				if v.ProjectID == project.ID {
					res.StaysCurrent.Volumes = append(res.StaysCurrent.Volumes, rollbackVolumeInfo{
						ID:        v.ID,
						Name:      v.Name,
						MountPath: v.MountPath,
						SizeBytes: v.SizeBytes,
					})
				}
			}
			slices.SortFunc(res.StaysCurrent.Volumes, func(a, b rollbackVolumeInfo) int {
				if a.MountPath != b.MountPath {
					if a.MountPath < b.MountPath {
						return -1
					}
					return 1
				}
				if a.Name < b.Name {
					return -1
				}
				if a.Name > b.Name {
					return 1
				}
				return 0
			})

			for _, c := range a.connections(ws.ID) {
				if c.From != (Endpoint{Kind: "project", ID: project.ID}) || c.To.Kind != "service" {
					continue
				}
				if svc, ok := servicesByID[c.To.ID]; ok {
					key := "project:" + svc.ID + ":" + c.Alias
					if !seenService[key] {
						seenService[key] = true
						res.StaysCurrent.Services = append(res.StaysCurrent.Services, rollbackServiceInfo{
							ID:     svc.ID,
							Name:   svc.Name,
							Engine: svc.Engine,
							Alias:  c.Alias,
							Scope:  "project",
						})
					}
				}
			}
		}

		if configAuth && hasTargetRecord {
			for _, b := range targetRecord.EnvironmentBindings {
				if svc, ok := servicesByID[b.ServiceID]; ok {
					key := "env:" + svc.ID + ":" + b.Alias
					if !seenService[key] {
						seenService[key] = true
						res.StaysCurrent.Services = append(res.StaysCurrent.Services, rollbackServiceInfo{
							ID:     svc.ID,
							Name:   svc.Name,
							Engine: svc.Engine,
							Alias:  b.Alias,
							Scope:  "environment",
						})
					}
				}
			}
		}
		slices.SortFunc(res.StaysCurrent.Services, func(a, b rollbackServiceInfo) int {
			if a.Name != b.Name {
				if a.Name < b.Name {
					return -1
				}
				return 1
			}
			if a.Alias < b.Alias {
				return -1
			}
			if a.Alias > b.Alias {
				return 1
			}
			return 0
		})
	}

	reply(w, 200, res)
}

func readRollbackSummary(tx *store.Tx, projectID string, d store.Deployment) (rollbackReleaseSummary, error) {
	outputs := []rollbackOutputSummary{}
	sourceRev := d.Snapshot.SourceRevision
	if d.ArtifactID != nil {
		if artifact, err := tx.GetArtifact(projectID, *d.ArtifactID); err == nil {
			if sourceRev == "" {
				sourceRev = artifact.SourceRevision
			}
			for _, o := range artifact.Manifest.Outputs {
				outputs = append(outputs, rollbackOutputSummary{
					LogicalKey: o.LogicalKey,
					Kind:       o.Kind,
					BuildType:  o.BuildType,
					Port:       o.Port,
				})
			}
		}
	}
	if len(outputs) == 0 {
		if rows, err := tx.DeploymentOutputs(d.ID); err == nil {
			for _, o := range rows {
				outputs = append(outputs, rollbackOutputSummary{
					LogicalKey: o.LogicalKey,
					Kind:       o.Kind,
				})
			}
		}
	}
	return rollbackReleaseSummary{
		ID:             d.ID,
		State:          d.State,
		CreatedAt:      d.CreatedAt,
		FinishedAt:     d.FinishedAt,
		SourceRevision: sourceRev,
		SourceRef:      d.Snapshot.SourceRef,
		Strategy:       d.Snapshot.Strategy,
		BuildType:      d.Snapshot.BuildType,
		RootDir:        d.Snapshot.RootDir,
		Port:           d.Snapshot.Port,
		Trigger:        d.Trigger,
		ParentID:       d.ParentID,
		OutputCount:    len(outputs),
		Outputs:        outputs,
		Limits:         d.Snapshot.Limits,
	}, nil
}

func diffHashMaps(live, target map[string]string, ignoreKey string) *rollbackKeyDiff {
	diff := &rollbackKeyDiff{
		Added:   []string{},
		Removed: []string{},
		Changed: []string{},
	}
	for k, tv := range target {
		if k == ignoreKey {
			continue
		}
		if lv, ok := live[k]; !ok {
			diff.Added = append(diff.Added, k)
		} else if lv != tv {
			diff.Changed = append(diff.Changed, k)
		}
	}
	for k := range live {
		if k == ignoreKey {
			continue
		}
		if _, ok := target[k]; !ok {
			diff.Removed = append(diff.Removed, k)
		}
	}
	slices.Sort(diff.Added)
	slices.Sort(diff.Removed)
	slices.Sort(diff.Changed)
	return diff
}

func countHashMapDiffs(live, target map[string]string, ignoreKey string) int {
	d := diffHashMaps(live, target, ignoreKey)
	return len(d.Added) + len(d.Removed) + len(d.Changed)
}

func diffBindings(live, target []store.EnvironmentBinding) *rollbackKeyDiff {
	liveMap := make(map[string]string, len(live))
	for _, b := range live {
		liveMap[b.Alias] = b.ServiceID + ":" + b.ID
	}
	targetMap := make(map[string]string, len(target))
	for _, b := range target {
		targetMap[b.Alias] = b.ServiceID + ":" + b.ID
	}
	return diffHashMaps(liveMap, targetMap, "")
}
